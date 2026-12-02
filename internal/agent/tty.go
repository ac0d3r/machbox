package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

const (
	pathTTY = "/v1/tty"
	// upgradeTTY is the protocol POST /v1/tty switches the connection to:
	// frames (see WriteFrame) both ways.
	upgradeTTY = "machbox-tty"

	// MaxFrame caps a frame's payload. Both sides refuse a larger one: the
	// host must not trust the guest to send small frames.
	MaxFrame = 64 << 10

	// ttyHangupDelay is how long the session's processes get after SIGHUP
	// before SIGKILL, once the host goes away.
	ttyHangupDelay = 3 * time.Second

	// ttyInputQueue is how many bytes of input wait for the terminal, ahead
	// of the program reading them: more than a paste needs. Past it input is
	// dropped, as reading the host must never wait on a program that does
	// not read its input.
	ttyInputQueue = 4 << 20

	// maxGroups is how many groups setgroups(2) takes on macOS (NGROUPS).
	maxGroups = 16
)

// Frame types. Host to guest: FrameData (keyboard input), FrameResize.
// Guest to host: FrameData (terminal output), then one FrameExit as the
// last frame.
const (
	FrameData   byte = 0
	FrameResize byte = 1 // rows, cols: two big-endian uint16
	FrameExit   byte = 2 // exit status: big-endian int32; -1 if it did not run
)

// userNameRe is a macOS short user name.
var userNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,254}$`)

// ValidUserName reports whether name is a macOS short user name. A name the
// guest reports is checked with it on both sides before it is used.
func ValidUserName(name string) bool {
	return userNameRe.MatchString(name)
}

// TTYRequest asks the agent to run a command as a user on a new terminal.
type TTYRequest struct {
	// User runs the command, with their groups, HOME, SHELL and the rest of
	// a login's environment.
	User    string   `json:"user"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	WorkDir string   `json:"work_dir,omitempty"`
	// Env (KEY=VALUE) is added to the login environment; TERM, LANG and
	// LC_* come from the host's terminal this way.
	Env  []string `json:"env,omitempty"`
	Rows uint16   `json:"rows"`
	Cols uint16   `json:"cols"`
}

// WriteFrame writes one frame: its type, its payload's length as a
// big-endian uint32, and the payload.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("frame of %d bytes exceeds %d", len(payload), MaxFrame)
	}
	hdr := [5]byte{typ}
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload))) // #nosec G115 -- bounded by MaxFrame
	if _, err := w.Write(append(hdr[:], payload...)); err != nil {
		return err
	}
	return nil
}

// ReadFrame reads one frame written by WriteFrame into buf, which must hold
// MaxFrame bytes, and returns its type and payload (a slice of buf).
func ReadFrame(r io.Reader, buf []byte) (typ byte, payload []byte, err error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxFrame || int(n) > len(buf) {
		return 0, nil, fmt.Errorf("frame of %d bytes exceeds %d", n, MaxFrame)
	}
	if _, err := io.ReadFull(r, buf[:n]); err != nil {
		return 0, nil, err
	}
	return hdr[0], buf[:n], nil
}

// ResizePayload encodes a FrameResize payload.
func ResizePayload(rows, cols uint16) []byte {
	var p [4]byte
	binary.BigEndian.PutUint16(p[:2], rows)
	binary.BigEndian.PutUint16(p[2:], cols)
	return p[:]
}

// ExitStatus decodes a FrameExit payload.
func ExitStatus(p []byte) (int, error) {
	if len(p) != 4 {
		return 0, fmt.Errorf("exit frame of %d bytes, want 4", len(p))
	}
	return int(int32(binary.BigEndian.Uint32(p))), nil // #nosec G115 -- an int32 on the wire
}

// handleTTY runs a command as a user on a new pseudo-terminal: what an
// interactive session needs (the agent's own tasks have no terminal). The
// host asks with an HTTP upgrade carrying a TTYRequest; after the 101 the
// connection carries frames until the command exits (FrameExit) or the host
// goes away (the session's processes are hung up, then killed).
func (s *Server) handleTTY(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), upgradeTTY) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("want Upgrade: %s", upgradeTTY))
		return
	}
	var req TTYRequest
	if !readJSON(w, r, &req) {
		return
	}
	cmd, owner, err := ttyCommand(&req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	ptmx, err := startTTY(cmd, owner, req.Rows, req.Cols)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("start %s: %w", req.Command, err))
		return
	}
	// The command leads its own session and process group (Setsid). Until
	// it is reaped its id, the group's, cannot be reused: exited tells it
	// exited without reaping it.
	pgid := cmd.Process.Pid
	exited, err := procExited(pgid)
	if err != nil {
		_ = ptmx.Close()
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = cmd.Wait()
		writeError(w, http.StatusInternalServerError, fmt.Errorf("watch %s: %w", req.Command, err))
		return
	}
	// hangup ends the session the host left: closing the terminal hangs up
	// its processes, and ends a write to it that is blocked, which would
	// keep the leader from exiting; the group gets SIGHUP, then SIGKILL if
	// the leader is still there, while its group cannot be another's.
	hangup := func() {
		_ = ptmx.Close()
		_ = syscall.Kill(-pgid, syscall.SIGHUP)
		select {
		case <-exited:
		case <-time.After(ttyHangupDelay):
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			<-exited
		}
		_ = cmd.Wait()
	}

	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		hangup()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	_, err = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
		"Connection: Upgrade\r\nUpgrade: " + upgradeTTY + "\r\n\r\n")
	if err == nil {
		err = brw.Flush()
	}
	if err != nil {
		hangup()
		_ = conn.Close()
		return
	}

	var wmu sync.Mutex // frames from the output pump and the exit status
	send := func(typ byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return WriteFrame(conn, typ, p)
	}

	// Input goes to the terminal apart from reading the host: a write to the
	// terminal blocks while the program does not read, and reading the host
	// must go on to see it go away.
	input := newInputQueue(ttyInputQueue)
	go func() {
		for {
			p, ok := input.pop()
			if !ok {
				return
			}
			if _, err := ptmx.Write(p); err != nil {
				input.close() // drop the rest
				return
			}
		}
	}()

	// Host to guest: input and resizes, until the host goes away.
	hostGone := make(chan struct{})
	go func() {
		defer close(hostGone)
		defer input.close()
		buf := make([]byte, MaxFrame)
		for {
			typ, p, err := ReadFrame(brw.Reader, buf)
			if err != nil {
				return
			}
			switch typ {
			case FrameData:
				input.push(p) // false: the program is not reading
			case FrameResize:
				if len(p) == 4 {
					_ = setSize(ptmx, binary.BigEndian.Uint16(p[:2]), binary.BigEndian.Uint16(p[2:]))
				}
			}
		}
	}()

	// Guest to host: terminal output, until the terminal closes (EIO once
	// every process holding it has exited).
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 && send(FrameData, buf[:n]) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()

	stop := context.AfterFunc(r.Context(), func() { _ = conn.Close() }) // the agent is stopping
	defer stop()
	select {
	case <-exited:
		waitErr := cmd.Wait()
		// Output the command left behind still reaches the host, unless
		// a child it left keeps the terminal open.
		select {
		case <-outDone:
		case <-time.After(time.Second):
		}
		_ = send(FrameExit, exitPayload(exitCode(cmd, waitErr)))
		_ = ptmx.Close()
	case <-hostGone:
		hangup() // closes the terminal
	}
	_ = conn.Close()
}

// procExited returns a channel closed once the child pid exits. Unlike a
// wait it leaves the child to be reaped, so its id stays taken.
func procExited(pid int) (<-chan struct{}, error) {
	done := make(chan struct{})
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, err
	}
	var ev unix.Kevent_t
	unix.SetKevent(&ev, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	ev.Fflags = unix.NOTE_EXIT
	if _, err := unix.Kevent(kq, []unix.Kevent_t{ev}, nil, nil); err != nil {
		_ = unix.Close(kq)
		if errors.Is(err, unix.ESRCH) { // it exited already
			close(done)
			return done, nil
		}
		return nil, err
	}
	go func() {
		defer close(done)
		defer func() { _ = unix.Close(kq) }()
		events := make([]unix.Kevent_t, 1)
		for {
			n, err := unix.Kevent(kq, nil, events, nil)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil || n > 0 {
				return
			}
		}
	}()
	return done, nil
}

// inputQueue holds input on its way to the terminal, up to max bytes.
type inputQueue struct {
	mu     sync.Mutex
	ready  *sync.Cond
	chunks [][]byte
	size   int
	max    int
	closed bool
}

func newInputQueue(limit int) *inputQueue {
	q := &inputQueue{max: limit}
	q.ready = sync.NewCond(&q.mu)
	return q
}

// push queues a copy of p, unless it does not fit or the queue is closed.
func (q *inputQueue) push(p []byte) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.size+len(p) > q.max {
		return false
	}
	q.chunks = append(q.chunks, bytes.Clone(p))
	q.size += len(p)
	q.ready.Signal()
	return true
}

// pop waits for input; false once the queue is closed.
func (q *inputQueue) pop() ([]byte, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.chunks) == 0 && !q.closed {
		q.ready.Wait()
	}
	if q.closed {
		return nil, false
	}
	p := q.chunks[0]
	q.chunks[0] = nil
	q.chunks = q.chunks[1:]
	q.size -= len(p)
	return p, true
}

// close drops what is queued and ends pop.
func (q *inputQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed, q.chunks, q.size = true, nil, 0
	q.ready.Broadcast()
}

// ttyOwner is who a session's terminal belongs to.
type ttyOwner struct{ uid, gid int }

// ttyCommand builds the command of a TTYRequest: the user's own
// credentials and login environment, the request's Env on top, a new
// session with the terminal as its controlling one. It also returns who the
// terminal must belong to, as login gives it: the user, group tty.
func ttyCommand(req *TTYRequest) (*exec.Cmd, ttyOwner, error) {
	if !ValidUserName(req.User) {
		return nil, ttyOwner{}, fmt.Errorf("user %q is not a valid user name", req.User)
	}
	if req.Command == "" {
		return nil, ttyOwner{}, errors.New("no command")
	}
	u, err := user.Lookup(req.User)
	if err != nil {
		return nil, ttyOwner{}, err
	}
	uid, err1 := strconv.ParseUint(u.Uid, 10, 32)
	gid, err2 := strconv.ParseUint(u.Gid, 10, 32)
	if err := errors.Join(err1, err2); err != nil {
		return nil, ttyOwner{}, fmt.Errorf("user %s: %w", req.User, err)
	}
	ids, _ := u.GroupIds()
	groups := loginGroups(uint32(gid), ids) // #nosec G115 -- parsed as 32 bits
	shell := loginShell(req.User)
	owner := ttyOwner{uid: int(uid), gid: int(gid)}
	if g, err := user.LookupGroup("tty"); err == nil {
		if id, err := strconv.Atoi(g.Gid); err == nil {
			owner.gid = id
		}
	}

	cmd := exec.Command(req.Command, req.Args...) // #nosec G204 -- guest-agent executes commands from the trusted host.
	cmd.Dir = req.WorkDir
	cmd.Env = append([]string{
		"HOME=" + u.HomeDir,
		"USER=" + req.User,
		"LOGNAME=" + req.User,
		"SHELL=" + shell,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
	}, req.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true} // Ctty 0: stdin
	if uint32(uid) != uint32(os.Geteuid()) {                            // #nosec G115 -- parsed as 32 bits
		cmd.SysProcAttr.Credential = &syscall.Credential{
			Uid: uint32(uid), Gid: uint32(gid), Groups: groups, // #nosec G115 -- parsed as 32 bits
		}
	}
	if tmp := userTempDir(cmd.SysProcAttr.Credential); tmp != "" {
		cmd.Env = append([]string{"TMPDIR=" + tmp}, cmd.Env...) // the request's Env wins
	}
	return cmd, owner, nil
}

// userTempDir is the user's own temporary directory, as a login sets
// TMPDIR (/var/folders/.../T/), asked as the user (cred; nil: the agent's
// own); empty if it cannot be found.
func userTempDir(cred *syscall.Credential) string {
	cmd := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR")
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	out, err := cmd.Output()
	if dir := strings.TrimSpace(string(out)); err == nil && strings.HasPrefix(dir, "/") {
		return dir
	}
	return ""
}

// loginGroups is the group list of a user whose primary group is gid and
// who is in ids: the primary group first, no repeats, and no more than
// setgroups(2) takes, which an admin's list can exceed.
func loginGroups(gid uint32, ids []string) []uint32 {
	groups := []uint32{gid}
	for _, id := range ids {
		g, err := strconv.ParseUint(id, 10, 32)
		if err != nil || slices.Contains(groups, uint32(g)) {
			continue
		}
		if len(groups) == maxGroups {
			break
		}
		groups = append(groups, uint32(g))
	}
	return groups
}

// startTTY starts cmd on a new rows x cols terminal that belongs to owner,
// mode 0620, as login leaves it (pty grants it to the agent, root), and
// returns the terminal's master side.
func startTTY(cmd *exec.Cmd, owner ttyOwner, rows, cols uint16) (*os.File, error) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tty.Close() }() // the command has its own
	if ptmx, err = pollable(ptmx); err != nil {
		return nil, err
	}
	err = setSize(ptmx, rows, cols)
	if err == nil && os.Geteuid() == 0 { // otherwise it is already the caller's
		err = errors.Join(tty.Chown(owner.uid, owner.gid), tty.Chmod(0o620))
	}
	if err == nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
		err = cmd.Start()
	}
	if err != nil {
		_ = ptmx.Close()
		return nil, err
	}
	return ptmx, nil
}

// pollable returns f as a non-blocking file in Go's poller, so that closing
// it ends a read or write blocked on it. f is closed.
func pollable(f *os.File) (*os.File, error) {
	defer func() { _ = f.Close() }()
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(fd)
	if err := syscall.SetNonblock(fd, true); err != nil {
		_ = syscall.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

// setSize resizes the terminal f, which pollable made: pty.Setsize would
// make it blocking again.
func setSize(f *os.File, rows, cols uint16) error {
	sc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	if err := sc.Control(func(fd uintptr) {
		ierr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols}) // #nosec G115 -- a file descriptor
	}); err != nil {
		return err
	}
	return ierr
}

// loginShell is the user's shell from Directory Services, else zsh.
func loginShell(name string) string {
	// #nosec G204 -- name is a ValidUserName.
	out, err := exec.Command("/usr/bin/dscl", ".", "-read", "/Users/"+name, "UserShell").Output()
	if err == nil {
		if s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "UserShell:")); strings.HasPrefix(s, "/") {
			return s
		}
	}
	return "/bin/zsh"
}

func exitCode(cmd *exec.Cmd, err error) int {
	if cmd.ProcessState == nil {
		return -1
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	if err != nil && cmd.ProcessState.ExitCode() == 0 {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

func exitPayload(code int) []byte {
	var p [4]byte
	binary.BigEndian.PutUint32(p[:], uint32(int32(code))) // #nosec G115 -- exit statuses fit
	return p[:]
}

// ExecTTY starts req on a new terminal in the guest and returns the
// connection carrying its frames. The caller closes it, which hangs up the
// session; ctx only bounds starting it.
func (c *Client) ExecTTY(ctx context.Context, req *TTYRequest) (io.ReadWriteCloser, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+pathTTY, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Connection", "Upgrade")
	hreq.Header.Set("Upgrade", upgradeTTY)
	resp, err := c.hc.Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("open terminal: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		return nil, fmt.Errorf("open terminal: %w", responseError(resp))
	}
	stream, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		_ = resp.Body.Close()
		return nil, errors.New("open terminal: the response body is not writable")
	}
	return stream, nil
}
