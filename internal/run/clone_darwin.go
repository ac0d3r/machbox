package run

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// lockFlags make a file unremovable; a clone would keep them and the run
// directory could not be removed.
const lockFlags = unix.UF_IMMUTABLE | unix.UF_APPEND | unix.SF_IMMUTABLE | unix.SF_APPEND

// cloneAPFS clones the open file in to name, which must not exist, in dst,
// then strips what a copy would not carry: extended attributes (quarantine
// among them) and mode bits beyond perm. On error nothing is left at name
// and the caller copies.
func cloneAPFS(in *os.File, dst *os.Root, name string, perm os.FileMode) (err error) {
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
