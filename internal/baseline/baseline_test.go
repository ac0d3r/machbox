package baseline

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ac0d3r/machbox/internal/guest/macos"
)

func writeBaseline(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "src")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		macos.AuxiliaryStorageName, macos.HardwareModelName,
		macos.MachineIdentifierName, macos.DiskName,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := json.Marshal(map[string]any{"version": 1, "cpu_count": 2, "memory_size": 4 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, macos.BundleConfigName), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// recordedBaseline makes the only baseline of a temporary store, named "one".
func recordedBaseline(t *testing.T) (dir string) {
	t.Helper()
	dir = writeBaseline(t)
	old := root
	root = func() string { return filepath.Dir(dir) }
	t.Cleanup(func() { root = old })
	if err := createRecord(&Baseline{UUID: filepath.Base(dir), Name: "one", Features: []string{"agent"}}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDuplicateIsIndependent(t *testing.T) {
	src := recordedBaseline(t)
	dup, err := Duplicate("one", "two")
	if err != nil {
		t.Fatal(err)
	}
	if b, err := Resolve("two"); err != nil || b.UUID != dup.UUID || b.UUID == filepath.Base(src) || len(b.Features) != 1 {
		t.Errorf("recorded duplicate = %+v, %v", b, err)
	}

	got, err := macos.LoadBundle(dirOf(dup.UUID))
	if err != nil {
		t.Fatal(err)
	}
	if got.CPUCount != 2 || got.MemorySize != 4<<30 {
		t.Errorf("hardware = %d cpu, %d bytes", got.CPUCount, got.MemorySize)
	}
	id, err := os.ReadFile(got.MachineIdentifierPath)
	if err != nil || string(id) != macos.MachineIdentifierName {
		t.Errorf("machine identifier = %q, %v", id, err)
	}

	if err := os.WriteFile(got.DiskPath, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	disk, err := os.ReadFile(filepath.Join(src, macos.DiskName))
	if err != nil || string(disk) != macos.DiskName {
		t.Errorf("source disk = %q, %v", disk, err)
	}
}

// A duplicate that fails leaves no directory behind.
func TestDuplicateFailureLeavesNothing(t *testing.T) {
	src := recordedBaseline(t)
	onlySource := func(when string) {
		t.Helper()
		entries, err := os.ReadDir(root())
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() && e.Name() != filepath.Base(src) {
				t.Errorf("%s: %s left behind", when, e.Name())
			}
		}
	}

	lock, err := lockExclusive(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Duplicate("one", "two"); !errors.Is(err, errInUse) {
		t.Errorf("source being set up: err = %v", err)
	}
	onlySource("locked source")
	_ = lock.Close()

	if err := os.Remove(filepath.Join(src, macos.DiskName)); err != nil {
		t.Fatal(err)
	}
	if _, err := Duplicate("one", "two"); err == nil {
		t.Error("duplicated a baseline without a disk")
	}
	onlySource("missing disk")
}

// An import that fails leaves no directory behind.
func TestImportFailureLeavesNothing(t *testing.T) {
	dir := useDir(t)
	if _, err := Import(t.Context(), ImportOptions{VbvmPath: filepath.Join(dir, "missing.vbvm"), Name: "x"}); err == nil {
		t.Fatal("imported a missing VM")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestBaselineLocks(t *testing.T) {
	dir := writeBaseline(t)
	r1, err := readLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := readLock(dir)
	if err != nil {
		t.Fatalf("second shared lock: %v", err)
	}
	if _, err := lockExclusive(dir); !errors.Is(err, errInUse) {
		t.Errorf("exclusive lock under shared ones: err = %v", err)
	}
	_ = r1.Close()
	_ = r2.Close()

	w, err := lockExclusive(dir)
	if err != nil {
		t.Fatalf("exclusive lock once released: %v", err)
	}
	if _, err := readLock(dir); !errors.Is(err, errInUse) {
		t.Errorf("shared lock under an exclusive one: err = %v", err)
	}
	_ = w.Close()
	if _, err := lockExclusive(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing baseline: err = %v", err)
	}
}

func TestSnapshotTakesSharedLock(t *testing.T) {
	src := writeBaseline(t)
	old := root
	root = func() string { return filepath.Dir(src) }
	t.Cleanup(func() { root = old })
	b := &Baseline{UUID: filepath.Base(src), Name: "one"}

	// Another run being created does not stand in the way; a setup does.
	r, err := readLock(src)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := b.Snapshot(dir); err != nil {
		t.Fatalf("under a shared lock: %v", err)
	}
	if _, err := macos.LoadBundle(dir); err != nil {
		t.Errorf("snapshot is not bootable: %v", err)
	}
	_ = r.Close()

	w, err := lockExclusive(src)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := b.Snapshot(t.TempDir()); !errors.Is(err, errInUse) || !strings.Contains(err.Error(), "baseline one") {
		t.Errorf("under an exclusive lock: err = %v", err)
	}
}
