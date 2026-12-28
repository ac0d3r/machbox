// Package terminal gives this process's terminal to a session in the guest.
package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// Guest opens terminals: agent.Client.
type Guest interface {
	ExecTTY(ctx context.Context, req *agent.TTYRequest) (io.ReadWriteCloser, error)
}

var (
	ErrDisconnected = errors.New("disconnected") // the person typed ~.
	ErrLost         = errors.New("terminal session lost")
)

const (
	// openTimeout bounds starting the guest's side of a session.
	openTimeout = time.Minute
	// inputQueue is how many keyboard reads wait to be sent to the guest.
	// More is dropped: reading the keyboard, and so ~., must never wait on
	// a guest that stops reading.
	inputQueue = 64
)

// Interactive reports whether stdin and stdout are both a terminal.
func Interactive() bool {
	return isTerminal(os.Stdin) && isTerminal(os.Stdout)
}

func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd())) // #nosec G115 -- a file descriptor
}

// Run runs req in the guest on this process's terminal (in), whose size and
// environment it adds, and returns the command's exit status. The error is
// ErrLost if the guest went away.
func Run(ctx context.Context, g Guest, in *os.File, out io.Writer, req agent.TTYRequest) (int, error) {
	fd := int(in.Fd()) // #nosec G115 -- a file descriptor
	cols, rows, err := term.GetSize(fd)
	if err != nil {
		return 0, fmt.Errorf("terminal size: %w", err)
	}
	req.Rows, req.Cols = clampSize(rows), clampSize(cols)
	req.Env = append(terminalEnv(), req.Env...)
	openCtx, cancel := context.WithTimeout(ctx, openTimeout)
	stream, err := g.ExecTTY(openCtx, &req)
	cancel()
	if err != nil {
		return 0, err
	}
	// Closing can wait on the guest to read the rest: not here.
	var once sync.Once
	closeStream := func() { once.Do(func() { go func() { _ = stream.Close() }() }) }
	defer closeStream()
	stop := context.AfterFunc(ctx, closeStream)
	defer stop()

	state, err := term.MakeRaw(fd)
	if err != nil {
		return 0, fmt.Errorf("raw terminal: %w", err)
	}
	defer func() { _ = term.Restore(fd, state) }()

	var wmu sync.Mutex
	send := func(typ byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return agent.WriteFrame(stream, typ, p)
	}

	// Resizes follow this terminal's.
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	winchDone := make(chan struct{})
	defer close(winchDone)
	go func() {
		for {
			select {
			case <-winchDone:
				return
			case <-winch:
				if c, r, err := term.GetSize(fd); err == nil {
					_ = send(agent.FrameResize, agent.ResizePayload(clampSize(r), clampSize(c)))
				}
			}
		}
	}()

	// Keyboard to guest, until ~. or the stream closes. Sending waits on the
	// guest, so it has its own goroutine.
	input := make(chan []byte, inputQueue)
	go func() {
		for p := range input {
			if send(agent.FrameData, p) != nil {
				for range input { // drop the rest
				}
				return
			}
		}
	}()
	// The keyboard is read only once select says a key is there, so the
	// reader stops when the session ends (stop) without taking a key meant
	// for whatever reads the terminal after machbox.
	stopR, stopW, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer func() { _ = stopR.Close() }()
	stopFd := int(stopR.Fd()) // #nosec G115 -- a file descriptor
	disconnect := make(chan struct{})
	keysDone := make(chan struct{})
	go func() {
		defer close(keysDone)
		defer close(input)
		var esc escaper
		buf := make([]byte, 4096)
		for {
			if key, err := waitKey(fd, stopFd); err != nil || !key {
				return
			}
			n, err := in.Read(buf)
			if n > 0 {
				p, quit := esc.filter(buf[:n])
				if len(p) > 0 {
					select {
					case input <- p: // filter returns a new slice
					default: // the guest is not reading
					}
				}
				if quit {
					close(disconnect)
					closeStream()
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	defer func() { _ = stopW.Close(); <-keysDone }() // before the terminal is restored

	// Guest to terminal, until its exit status or the stream ends.
	buf := make([]byte, agent.MaxFrame)
	for {
		typ, p, err := agent.ReadFrame(stream, buf)
		if err != nil {
			select {
			case <-disconnect:
				return 0, ErrDisconnected
			default:
			}
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return 0, fmt.Errorf("%w: %w", ErrLost, err)
		}
		switch typ {
		case agent.FrameData:
			if _, err := out.Write(p); err != nil {
				return 0, err
			}
		case agent.FrameExit:
			return agent.ExitStatus(p)
		}
	}
}

// waitKey waits until the terminal fd has input (true) or stop is readable
// or closed (false). It uses select: poll does not work on terminals in
// macOS.
func waitKey(fd, stop int) (bool, error) {
	for {
		var set unix.FdSet
		set.Set(fd)
		set.Set(stop)
		_, err := unix.Select(max(fd, stop)+1, &set, nil, nil, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, err
		}
		if set.IsSet(stop) {
			return false, nil
		}
		if set.IsSet(fd) {
			return true, nil
		}
	}
}

// terminalEnv is what the guest's terminal takes from this one, as ssh
// sends it: TERM, and the locale.
func terminalEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "TERM" || k == "COLORTERM" || k == "LANG" || strings.HasPrefix(k, "LC_") {
			env = append(env, kv)
		}
	}
	return env
}

func clampSize(n int) uint16 {
	return uint16(min(max(n, 1), 1<<15)) // #nosec G115 -- clamped
}

// escaper finds ssh's escape in the keyboard input: ~. at the start of a
// line disconnects, ~~ sends one ~. A line starts after Enter (CR in raw
// mode, or LF) and at the beginning of the session.
type escaper struct {
	midLine bool // false at the start of a line
	tilde   bool // a ~ at the start of a line is held back
}

// filter returns what to send for p, and whether to disconnect.
func (e *escaper) filter(p []byte) ([]byte, bool) {
	out := make([]byte, 0, len(p)+1)
	for _, c := range p {
		if e.tilde {
			e.tilde = false
			switch c {
			case '.':
				return out, true
			case '~':
				out = append(out, '~')
				e.midLine = true
				continue
			default:
				out = append(out, '~')
			}
		} else if !e.midLine && c == '~' {
			e.tilde = true
			continue
		}
		out = append(out, c)
		e.midLine = c != '\r' && c != '\n'
	}
	return out, false
}
