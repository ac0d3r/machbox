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
	info, err = os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 1<<20 {
		t.Errorf("the source is now %d bytes", info.Size())
	}
}

func TestImportQcow2(t *testing.T) {
	// Clusters: header, L1 table, refcount table, L2 table, data.
	const cluster = 1 << 16
	const copied = 1 << 63 // set in entries of clusters used once
	data := make([]byte, 5*cluster)
	be := binary.BigEndian
	copy(data, "QFI\xfb")
	be.PutUint32(data[4:], 2)          // version
	be.PutUint32(data[20:], 16)        // cluster bits
	be.PutUint64(data[24:], 1<<20)     // disk size
	be.PutUint32(data[36:], 1)         // L1 entries
	be.PutUint64(data[40:], cluster)   // L1 table
	be.PutUint64(data[48:], 2*cluster) // refcount table
	be.PutUint32(data[56:], 1)         // its clusters
	be.PutUint64(data[cluster:], 3*cluster|copied)
	be.PutUint64(data[3*cluster:], 4*cluster|copied)
	copy(data[4*cluster+512:], "EFI PART")

	base := t.TempDir()
	if err := (Guest{}).ImportBaseline(image(t, len(data), map[int]string{0: string(data)}), base); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(base, diskName))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !hasMagic(f, 512, "EFI PART") || hasMagic(f, 0, "QFI\xfb") {
		t.Error("the disk is not the image's raw content")
	}
	if info, err := f.Stat(); err != nil || info.Size() != diskSize {
		t.Errorf("disk: %v, %v", info, err)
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
