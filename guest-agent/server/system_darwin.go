package server

import (
	"errors"

	"golang.org/x/sys/unix"
)

// maxGroups is how many groups setgroups(2) takes (NGROUPS).
const maxGroups = 16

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
