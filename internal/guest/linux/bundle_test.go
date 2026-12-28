package linux

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func image(t *testing.T, size int, parts map[int]string) string {
	t.Helper()
	data := make([]byte, size)
	for off, s := range parts {
		copy(data[off:], s)
	}
	p := filepath.Join(t.TempDir(), "image")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestImportAndSnapshot(t *testing.T) {
	src := image(t, 1<<20, map[int]string{512: "EFI PART"})
	base, snap := t.TempDir(), t.TempDir()
	if err := (Guest{}).ImportBaseline(src, base); err != nil {
		t.Fatal(err)
	}
	if err := (Guest{}).Snapshot(base, snap); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(snap, diskName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != diskSize || info.Mode().Perm() != 0o600 {
		t.Errorf("disk: size %d, mode %v", info.Size(), info.Mode())
	}
	if info, err := os.Stat(src); err != nil || info.Size() != 1<<20 {
		t.Errorf("the source changed: %v, %v", info.Size(), err)
	}
}

func TestImportRefuses(t *testing.T) {
	backed := make([]byte, 104)
	copy(backed, "QFI\xfb")
	binary.BigEndian.PutUint32(backed[4:], 3)
	binary.BigEndian.PutUint64(backed[8:], 104)
	for name, tc := range map[string]struct{ src, want string }{
		"installer ISO": {image(t, 1<<20, map[int]string{512: "EFI PART", 0x8001: "CD001"}), "installer ISO"},
		"other file":    {image(t, 1<<20, nil), "not a bootable disk image"},
		"backing file":  {image(t, 1<<20, map[int]string{0: string(backed) + "/etc/passwd"}), "backing file"},
		"other volume":  {"/bin/ls", "same APFS volume"}, // on the system volume
		"empty file":    {image(t, 0, nil), "read image"},
	} {
		err := (Guest{}).ImportBaseline(tc.src, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
