package agent

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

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
