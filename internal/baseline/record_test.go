package baseline

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// useDir points the store at a temporary vms directory holding dirs.
func useDir(t *testing.T, dirs ...string) string {
	t.Helper()
	d := t.TempDir()
	old := root
	root = func() string { return d }
	t.Cleanup(func() { root = old })
	for _, name := range dirs {
		if err := os.MkdirAll(filepath.Join(d, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestRecords(t *testing.T) {
	dir := useDir(t, "a", "b", "importing")
	if err := createRecord(&Baseline{UUID: "a", Name: "one", Features: []string{"agent"}}); err != nil {
		t.Fatal(err)
	}
	if err := createRecord(&Baseline{UUID: "b", Name: "two"}); err != nil {
		t.Fatal(err)
	}
	if err := createRecord(&Baseline{UUID: "a", Name: "three"}); err == nil {
		t.Error("recording a baseline twice succeeded")
	}
	if err := createRecord(&Baseline{UUID: "missing", Name: "x"}); err == nil {
		t.Error("recording a baseline without a directory succeeded")
	}

	list, err := List()
	if err != nil || len(list) != 2 || list[0].UUID != "a" || list[1].UUID != "b" {
		t.Fatalf("list = %+v, %v; want a, b (a directory without a record is no baseline)", list, err)
	}
	b, err := getRecord("a")
	if err != nil || b.Name != "one" || !slices.Equal(b.Features, []string{"agent"}) || b.CreatedAt.IsZero() {
		t.Fatalf("get = %+v, %v", b, err)
	}
	if _, err := getRecord("importing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get without record: %v", err)
	}
	if found, err := findByName("two"); err != nil || len(found) != 1 || found[0].UUID != "b" {
		t.Errorf("find = %+v, %v", found, err)
	}

	if b, err := updateRecord("a", func(b *Baseline) { b.Name = "uno" }); err != nil || b.Name != "uno" {
		t.Fatalf("update = %+v, %v", b, err)
	}
	if _, err := updateRecord("missing", func(*Baseline) {}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update without record: %v", err)
	}

	if err := deleteRecord("b"); err != nil {
		t.Fatal(err)
	}
	if err := deleteRecord("b"); err != nil {
		t.Errorf("second delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "b")); err != nil {
		t.Errorf("delete removed the directory: %v", err)
	}
	if list, _ := List(); len(list) != 1 {
		t.Errorf("list after delete: %+v", list)
	}
}

func TestNamesStayUnique(t *testing.T) {
	useDir(t, "a", "b")
	if err := createRecord(&Baseline{UUID: "a", Name: "same"}); err != nil {
		t.Fatal(err)
	}
	if err := createRecord(&Baseline{UUID: "b", Name: "same"}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("duplicate create: %v, want ErrNameTaken", err)
	}
	if err := createRecord(&Baseline{UUID: "b", Name: "other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := updateRecord("b", func(b *Baseline) { b.Name = "same" }); !errors.Is(err, ErrNameTaken) {
		t.Errorf("duplicate rename: %v, want ErrNameTaken", err)
	}
	if b, _ := getRecord("b"); b.Name != "other" {
		t.Errorf("refused rename saved %q", b.Name)
	}
}

// Concurrent renames to one name: the lock lets exactly one through.
func TestConcurrentRenames(t *testing.T) {
	ids := []string{"a", "b", "c", "d"}
	useDir(t, ids...)
	for _, id := range ids {
		if err := createRecord(&Baseline{UUID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(ids))
	for _, id := range ids {
		wg.Go(func() {
			_, err := updateRecord(id, func(b *Baseline) { b.Name = "same" })
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrNameTaken) {
			t.Error(err)
		}
	}
	if ok != 1 {
		t.Errorf("%d renames succeeded, want 1", ok)
	}
}
