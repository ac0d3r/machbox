package linux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	vzhost "github.com/ac0d3r/machbox/internal/platform/vz"

	vz "github.com/Code-Hex/vz/v4"
	"github.com/lima-vm/go-qcow2reader/convert"
	"github.com/lima-vm/go-qcow2reader/image/qcow2"
)

// The files of a baseline.
const (
	diskName              = "Disk.img"
	efiVariablesName      = "EFIVariables"
	machineIdentifierName = "MachineIdentifier"
)

// diskSize is what a smaller image grows to: cloud images leave little free
// space, and the guest extends its root file system on the first boot. The
// file is sparse.
const diskSize = 64 << 30

// ImportBaseline makes a baseline from src, a raw or qcow2 disk image.
func (Guest) ImportBaseline(src, dir string) error {
	disk := filepath.Join(dir, diskName)
	if err := importDisk(src, disk); err != nil {
		return err
	}
	if err := checkDisk(disk); err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	info, err := os.Stat(disk)
	if err != nil {
		return err
	}
	if info.Size() < diskSize {
		if err := os.Truncate(disk, diskSize); err != nil {
			return fmt.Errorf("grow the disk: %w", err)
		}
	}

	if _, err := vz.NewEFIVariableStore(filepath.Join(dir, efiVariablesName), vz.WithCreatingEFIVariableStore()); err != nil {
		return fmt.Errorf("create EFI variable store: %w", err)
	}
	id, err := vz.NewGenericMachineIdentifier()
	if err != nil {
		return fmt.Errorf("create machine identifier: %w", err)
	}
	return os.WriteFile(filepath.Join(dir, machineIdentifierName), id.DataRepresentation(), 0o600)
}

// Snapshot implements platform.GuestOS.
func (Guest) Snapshot(baseline, dir string) error {
	for _, name := range []string{diskName, efiVariablesName, machineIdentifierName} {
		if err := vzhost.CloneFile(filepath.Join(baseline, name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// importDisk writes the image src to the new file dst as a raw disk.
func importDisk(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- the image the user named
	if err != nil {
		return err
	}
	defer in.Close()
	var head [16]byte
	if _, err := in.ReadAt(head[:], 0); err != nil {
		return fmt.Errorf("read image %s: %w", src, err)
	}
	if string(head[:4]) != qcow2.Magic {
		if err := vzhost.CloneFile(src, dst); err != nil {
			return err
		}
		return os.Chmod(dst, 0o600)
	}
	// The reader would open whatever host file the image names.
	if binary.BigEndian.Uint64(head[8:]) != 0 {
		return fmt.Errorf("image %s needs a backing file; use a complete one", src)
	}
	if err := convertQcow2(in, dst); err != nil {
		return fmt.Errorf("convert qcow2 image %s: %w", src, err)
	}
	return nil
}

func convertQcow2(in *os.File, dst string) error {
	info, err := in.Stat()
	if err != nil {
		return err
	}
	img, err := qcow2.Open(io.NewSectionReader(in, 0, info.Size()), nil)
	if err != nil {
		return err
	}
	defer func() { _ = img.Close() }()
	if err := img.Readable(); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- in the new baseline
	if err != nil {
		return err
	}
	defer out.Close()
	if err := out.Truncate(img.Size()); err != nil {
		return err
	}
	if err := convert.Convert(out, img, convert.Options{}); err != nil {
		return err
	}
	return out.Close()
}

// checkDisk refuses what cannot boot as a cloud image, which would only show
// as a guest that never answers.
func checkDisk(path string) error {
	f, err := os.Open(path) // #nosec G304 -- in the new baseline
	if err != nil {
		return err
	}
	defer f.Close()
	if hasMagic(f, 0x8001, "CD001") {
		return errors.New("this is an installer ISO; use the distribution's cloud image for arm64")
	}
	if !hasMagic(f, 512, "EFI PART") {
		return errors.New("not a bootable disk image; use the distribution's cloud image for arm64 (raw or qcow2)")
	}
	return nil
}

// hasMagic reports whether r holds magic at off.
func hasMagic(r io.ReaderAt, off int64, magic string) bool {
	buf := make([]byte, len(magic))
	_, err := r.ReadAt(buf, off)
	return err == nil && string(buf) == magic
}
