// Package vz is a Mac as the host: VMs on Apple's Virtualization.framework,
// APFS clones, quarantine. It knows no guest system; internal/guest does.
package vz

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/platform"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// Platform implements platform.Platform.
type Platform struct{}

var _ platform.Platform = Platform{}

// KeepAwake implements platform.Platform with caffeinate.
func (Platform) KeepAwake() func() {
	cmd := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid())) // #nosec G204 -- fixed command, our pid
	if err := cmd.Start(); err != nil {
		logrus.Warnf("keep the host awake: %v", err)
		return func() {}
	}
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

// MarkUntrusted quarantines path like a download, so macOS checks it before
// it is opened or run.
func (Platform) MarkUntrusted(path string) error {
	quarantine := fmt.Sprintf("0081;%08x;machbox;", time.Now().Unix())
	return unix.Setxattr(path, "com.apple.quarantine", []byte(quarantine), 0)
}

// lockFlags make a file unremovable; a clone would keep them and the run
// directory could not be removed.
const lockFlags = unix.UF_IMMUTABLE | unix.UF_APPEND | unix.SF_IMMUTABLE | unix.SF_APPEND

// CloneFile clones in to name in dst, then strips what a copy would not
// carry: extended attributes (quarantine among them) and mode bits beyond
// perm. On error nothing is left at name.
func (Platform) CloneFile(in *os.File, dst *os.Root, name string, perm os.FileMode) (err error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(in.Fd()), &st); err != nil {
		return err
	}
	if st.Flags&lockFlags != 0 {
		return errors.New("source has immutable or append-only flags")
	}

	dir, err := dst.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := unix.Fclonefileat(int(in.Fd()), int(dir.Fd()), filepath.Base(name), unix.CLONE_NOOWNERCOPY); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = dst.Remove(name)
		}
	}()

	out, err := dst.Open(name)
	if err != nil {
		return err
	}
	defer out.Close()
	fd := int(out.Fd())
	// The clone has the source's mode; xattrs need it writable.
	if err := unix.Fchmod(fd, 0o600); err != nil {
		return err
	}
	if err := stripXattrs(fd); err != nil {
		return err
	}
	return unix.Fchmod(fd, uint32(perm))
}

func stripXattrs(fd int) error {
	size, err := unix.Flistxattr(fd, nil)
	if err != nil || size == 0 {
		return err
	}
	buf := make([]byte, size)
	if size, err = unix.Flistxattr(fd, buf); err != nil {
		return err
	}
	for name := range strings.SplitSeq(strings.TrimRight(string(buf[:size]), "\x00"), "\x00") {
		if err := unix.Fremovexattr(fd, name); err != nil {
			return fmt.Errorf("remove xattr %s: %w", name, err)
		}
	}
	return nil
}
