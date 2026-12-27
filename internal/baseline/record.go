package baseline

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/assets"

	"golang.org/x/sys/unix"
)

const (
	recordName = "baseline.json"
	// lockName serializes record writes, so that names stay unique.
	lockName = ".records.lock"
)

var (
	// ErrNameTaken is returned when a baseline would get the name of another.
	ErrNameTaken = errors.New("a baseline with that name already exists")
	// ErrNotFound is returned for a UUID with no baseline record.
	ErrNotFound = errors.New("baseline not found")
)

// root returns the directory holding baselines; tests point it elsewhere.
var root = assets.VMsDir

// Baseline is the record of a baseline: baseline.json in its directory.
type Baseline struct {
	UUID string `json:"uuid"`
	// Name is unique: baselines are looked up by name.
	Name string `json:"name"`

	// GuestOS selects the code that boots the baseline (Guest); "" is
	// macOS. OSName is only what the guest calls itself.
	GuestOS   string `json:"guest_os,omitempty"`
	OSName    string `json:"os_name"`
	OSVersion string `json:"os_version"`
	OSBuild   string `json:"os_build"`

	AgentVersion string `json:"agent_version"`
	// Features are what the baseline had when setup last finished (see
	// agent.Features); only import and setup change a baseline.
	Features []string `json:"features"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// dirOf returns the directory of the baseline uuid.
func dirOf(uuid string) string { return filepath.Join(root(), uuid) }

func recordPath(uuid string) string { return filepath.Join(dirOf(uuid), recordName) }

// createRecord records a new baseline, whose directory must exist.
func createRecord(b *Baseline) error {
	return withLock(func() error {
		if _, err := os.Stat(recordPath(b.UUID)); err == nil {
			return fmt.Errorf("baseline %s is already recorded", b.UUID)
		}
		if err := nameFree(b.Name, b.UUID); err != nil {
			return err
		}
		now := time.Now()
		if b.CreatedAt.IsZero() {
			b.CreatedAt = now
		}
		b.UpdatedAt = now
		return write(b)
	})
}

// updateRecord changes the record of uuid with fn and saves it. The record is
// read again under the lock, so concurrent updates (a rename during a
// setup) are not lost.
func updateRecord(uuid string, fn func(*Baseline)) (*Baseline, error) {
	var b *Baseline
	err := withLock(func() (err error) {
		if b, err = getRecord(uuid); err != nil {
			return err
		}
		fn(b)
		if err := nameFree(b.Name, b.UUID); err != nil {
			return err
		}
		b.UpdatedAt = time.Now()
		return write(b)
	})
	if err != nil {
		return nil, err
	}
	return b, nil
}

// deleteRecord removes the record of uuid; its directory is the caller's. It
// takes the lock so that an update in progress cannot bring the record back.
func deleteRecord(uuid string) error {
	return withLock(func() error {
		if err := os.Remove(recordPath(uuid)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

func getRecord(uuid string) (*Baseline, error) {
	data, err := os.ReadFile(recordPath(uuid))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var b Baseline
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("read %s: %w", recordPath(uuid), err)
	}
	return &b, nil
}

func findByName(name string) ([]Baseline, error) {
	baselines, err := List()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(baselines, func(b Baseline) bool { return b.Name != name }), nil
}

// List returns every recorded baseline, oldest first.
func List() ([]Baseline, error) {
	entries, err := os.ReadDir(root())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var baselines []Baseline
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		b, err := getRecord(e.Name())
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		baselines = append(baselines, *b)
	}
	slices.SortFunc(baselines, func(a, b Baseline) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.UUID, b.UUID)
	})
	return baselines, nil
}

// nameFree fails with ErrNameTaken if a baseline other than uuid ("" for
// none) is named name. Create and update check it again under the lock.
func nameFree(name, uuid string) error {
	same, err := findByName(name)
	if err != nil {
		return err
	}
	for i := range same {
		if same[i].UUID != uuid {
			return fmt.Errorf("%w: %q", ErrNameTaken, name)
		}
	}
	return nil
}

// write saves b's record atomically: readers see the old or the new one.
func write(b *Baseline) error {
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	dst := recordPath(b.UUID)
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".baseline-*.json")
	if err != nil {
		return fmt.Errorf("save baseline record: %w", err)
	}
	defer os.Remove(tmp.Name()) // no-op after rename
	_, err = tmp.Write(append(data, '\n'))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), dst)
	}
	if err != nil {
		return fmt.Errorf("save baseline record: %w", err)
	}
	return nil
}

// withLock runs fn holding the records lock. Writes are quick, so it waits.
func withLock(fn func() error) error {
	if err := os.MkdirAll(root(), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(root(), lockName), os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return fmt.Errorf("lock baseline records: %w", err)
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock baseline records: %w", err)
	}
	return fn()
}
