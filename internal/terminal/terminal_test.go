package terminal

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"

	"github.com/creack/pty"
)

func TestEscaper(t *testing.T) {
	for _, tc := range []struct {
		in   []string // reads, in order
		out  string
		quit bool
	}{
		{in: []string{"~."}, out: "", quit: true},                 // at the start of the session
		{in: []string{"ls\r~."}, out: "ls\r", quit: true},         // after Enter
		{in: []string{"ls\r", "~", "."}, out: "ls\r", quit: true}, // across reads
		{in: []string{"a~."}, out: "a~."},                         // mid-line: as typed
		{in: []string{"~~."}, out: "~."},                          // ~~ sends one ~
		{in: []string{"~x"}, out: "~x"},                           // ~ then anything else
		{in: []string{"x\n~."}, out: "x\n", quit: true},           // LF starts a line too
	} {
		var e escaper
		var got []byte
		var quit bool
		for _, r := range tc.in {
			p, q := e.filter([]byte(r))
			got = append(got, p...)
			if q {
				quit = true
				break
			}
		}
		if string(got) != tc.out || quit != tc.quit {
			t.Errorf("%q: sent %q quit %v, want %q quit %v", tc.in, got, quit, tc.out, tc.quit)
		}
	}
}

// stuckStream is a guest that stopped reading: writes block, and reads
// wait, until it is closed; closing it then takes linger.
type stuckStream struct {
	closed chan struct{}
	once   sync.Once
	linger time.Duration
}

func (s *stuckStream) Read([]byte) (int, error)  { <-s.closed; return 0, io.EOF }
func (s *stuckStream) Write([]byte) (int, error) { <-s.closed; return 0, io.ErrClosedPipe }
func (s *stuckStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	time.Sleep(s.linger)
	return nil
}

type stuckGuest struct {
	stream *stuckStream
}

func (g stuckGuest) ExecTTY(context.Context, *agent.TTYRequest) (io.ReadWriteCloser, error) {
	return g.stream, nil
}

// keyboard is a terminal for Run to read (tty) and the test to type on
// (ptmx); what the terminal echoes is discarded.
func keyboard(t *testing.T) (ptmx, tty *os.File) {
	t.Helper()
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = ptmx.Close(); _ = tty.Close() })
	if err := pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, ptmx) }()
	return ptmx, tty
}

// ~. disconnects even while sending to the guest is blocked.
func TestDisconnectWhileGuestIsStuck(t *testing.T) {
	ptmx, tty := keyboard(t)

	g := stuckGuest{stream: &stuckStream{closed: make(chan struct{}), linger: 10 * time.Second}}
	done := make(chan error, 1)
	go func() {
		_, err := Run(context.Background(), g, tty, io.Discard, agent.TTYRequest{User: "u", Command: "/bin/sh"})
		done <- err
	}()
	go func() { // typing: keys pile up behind the first blocked send
		for range 200 {
			if _, err := ptmx.Write([]byte("typing\r")); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
		_, _ = ptmx.Write([]byte("~."))
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrDisconnected) {
			t.Errorf("Run = %v, want ErrDisconnected", err)
		}
	case <-time.After(5 * time.Second):
		_ = g.stream.Close()
		t.Fatal("~. did not disconnect")
	}
}

// When the session ends nothing keeps reading the terminal: the next key
// is left for what reads it after machbox, and Run's goroutines end.
func TestSessionEndLeavesTheTerminal(t *testing.T) {
	ptmx, tty := keyboard(t)
	before := runtime.NumGoroutine()

	// The guest ends the session at once: the stream reaches EOF.
	g := stuckGuest{stream: &stuckStream{closed: make(chan struct{})}}
	_ = g.stream.Close()
	if _, err := Run(context.Background(), g, tty, io.Discard, agent.TTYRequest{User: "u", Command: "/bin/sh"}); err == nil {
		t.Fatal("Run on a closed stream = nil error")
	}

	if _, err := ptmx.Write([]byte("k\n")); err != nil { // canonical again: a line
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		b := make([]byte, 8)
		n, _ := tty.Read(b)
		got <- string(b[:n])
	}()
	select {
	case k := <-got:
		if k != "k\n" {
			t.Errorf("read %q after the session, want k", k)
		}
	case <-time.After(3 * time.Second):
		t.Error("the key typed after the session was taken")
	}

	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+1 { // +1: the read above, if still blocked
		if time.Now().After(deadline) {
			t.Errorf("%d goroutines left behind", runtime.NumGoroutine()-before)
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
}
