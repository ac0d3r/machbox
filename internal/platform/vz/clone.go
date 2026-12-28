package vz

import (
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// CloneFile makes dst, which must not exist, an APFS clone of src. It never
// copies instead: a VM's disk would take minutes.
func CloneFile(src, dst string) error {
	err := unix.Clonefile(src, dst, 0)
	if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOTSUP) {
		return fmt.Errorf("%s cannot be cloned to %s: both must be on the same APFS volume; move it there first",
			src, filepath.Dir(dst))
	}
	if err != nil {
		return fmt.Errorf("APFS clone of %s to %s: %w", src, dst, err)
	}
	return nil
}
