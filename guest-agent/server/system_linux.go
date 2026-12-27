package server

import (
	"errors"

	"golang.org/x/sys/unix"
)

// maxGroups is how many groups setgroups(2) takes (NGROUPS_MAX).
const maxGroups = 65536

// procExited returns a channel closed once the child pid exits. Unlike a
// wait it leaves the child to be reaped, so its id stays taken.
func procExited(pid int) (<-chan struct{}, error) {
	done := make(chan struct{})
	fd, err := unix.PidfdOpen(pid, 0) // Linux 5.3
	if err != nil {
		return nil, err
	}
	go func() {
		defer close(done)
		defer func() { _ = unix.Close(fd) }()
		// Readable once the process has exited, reaped or not.
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}} // #nosec G115 -- a file descriptor
		for {
			if _, err := unix.Poll(fds, -1); !errors.Is(err, unix.EINTR) {
				return
			}
		}
	}()
	return done, nil
}
