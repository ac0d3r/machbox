// Package baseline manages baselines: VMs imported once, set up, and from
// then on only cloned. Each has a directory (~/.machbox/vms/<uuid>/) with
// its files and its record, baseline.json. A directory without a record is
// not a baseline: an import in progress, or one that was interrupted.
package baseline

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/guest/linux"
	"github.com/ac0d3r/machbox/internal/guest/macos"
	"github.com/ac0d3r/machbox/internal/platform"

	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// ImportOptions configures a baseline import.
type ImportOptions struct {
	// Path is a VirtualBuddy bundle (macOS) or a disk image, raw or qcow2
	// (Linux); never modified.
	Path string
	Name string // display name, unique among baselines
}

// Import copies a VM into the managed baseline directory, sets it up with the
// guest agent, and records the baseline. On failure the copy is removed and
// nothing is recorded.
func Import(ctx context.Context, opts ImportOptions) (b *Baseline, err error) {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return nil, errors.New("name is required")
	}
	if strings.TrimSpace(opts.Path) == "" {
		return nil, errors.New("path is required")
	}
	// Checked again when the baseline is recorded; this saves setting up
	// one that cannot be.
	if err := nameFree(name, ""); err != nil {
		return nil, err
	}

	src, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("resolve path: %w", err)
	}
	info, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	system := platform.GuestLinux
	if info.IsDir() { // a VirtualBuddy bundle; it runs only macOS
		system = platform.GuestMacOS
	}
	id, err := newUUID()
	if err != nil {
		return nil, err
	}
	b = &Baseline{UUID: id, Name: name, GuestOS: system}
	guest, err := b.Guest()
	if err != nil {
		return nil, err
	}

	dir, err := newDir(id)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			removeIncomplete(dir)
		}
	}()

	logrus.Infof("importing baseline %q from %s", name, src)
	if err = guest.ImportBaseline(src, dir); err != nil {
		return nil, fmt.Errorf("import vm bundle: %w", err)
	}
	lock, err := lockExclusive(dir)
	if err != nil {
		return nil, err
	}
	// Held until the record exists. Nothing can look dir up before that,
	// but setup expects its caller to hold the lock.
	defer lock.Close()

	res, err := guest.Setup(ctx, dir, platform.SetupImport)
	if err != nil {
		return nil, fmt.Errorf("import %s failed: %w", id, err)
	}

	applySetup(b, res)
	if err = createRecord(b); err != nil {
		return nil, fmt.Errorf("save baseline: %w", err)
	}

	logrus.Infof("baseline %s is ready", id)
	return b, nil
}

// newDir makes the directory of the new baseline id.
func newDir(id string) (string, error) {
	dir := dirOf(id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", fmt.Errorf("create baseline directory: %w", err)
	}
	return dir, nil
}

// removeIncomplete removes the directory of a baseline that was not recorded.
func removeIncomplete(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		logrus.Warnf("failed to remove incomplete baseline %s: %v", dir, err)
		return
	}
	logrus.Infof("removed incomplete baseline %s", dir)
}

// System returns the name of the baseline's guest system.
func (b *Baseline) System() string {
	return cmp.Or(b.GuestOS, platform.GuestMacOS) // older records name none
}

// Guest returns the guest system the baseline runs.
func (b *Baseline) Guest() (platform.GuestOS, error) {
	switch b.System() {
	case platform.GuestMacOS:
		return macos.Guest{}, nil
	case platform.GuestLinux:
		return linux.Guest{}, nil
	default:
		return nil, fmt.Errorf("baseline %s runs guest system %q, which this machbox does not support", b.Name, b.GuestOS)
	}
}

// Check fails when no job could work on the baseline, as far as its record
// tells without booting it.
func (b *Baseline) Check() error {
	guest, err := b.Guest()
	if err != nil {
		return err
	}
	if err := guest.CheckBaseline(b.Features); err != nil {
		return fmt.Errorf("baseline %s: %w", b.Name, err)
	}
	return nil
}

// Snapshot copies the baseline's files, not its record, to the directory dir
// (which must exist): what a run boots, or a duplicate.
// The baseline is locked meanwhile: a snapshot is never of one being set up,
// and never torn by a setup starting midway, file by file.
func (b *Baseline) Snapshot(dir string) error {
	guest, err := b.Guest()
	if err != nil {
		return err
	}
	src := dirOf(b.UUID)
	lock, err := readLock(src)
	if err != nil {
		return fmt.Errorf("baseline %s: %w", b.Name, err)
	}
	defer lock.Close()
	if err := guest.Snapshot(src, dir); err != nil {
		return fmt.Errorf("snapshot baseline %s: %w", b.UUID, err)
	}
	return nil
}

// applySetup records what setup found in b.
func applySetup(b *Baseline, res *platform.SetupResult) {
	b.OSName = res.Info.OSName
	b.OSVersion = res.Info.OSVersion
	b.OSBuild = res.Info.BuildVersion
	b.AgentVersion = res.Info.AgentVersion
	b.Features = res.Features
}

// Reconfigure sets an imported baseline up again, with the current guest
// agent, then refreshes guest metadata in its record. The on-disk baseline is
// kept on failure.
func Reconfigure(ctx context.Context, identifier string, mode platform.SetupMode) (*Baseline, error) {
	b, err := Resolve(identifier)
	if err != nil {
		return nil, err
	}
	guest, err := b.Guest()
	if err != nil {
		return nil, err
	}

	dir := dirOf(b.UUID)
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("baseline files %s: %w", dir, err)
	}
	// Held while setup writes to the baseline, and until its record is saved.
	lock, err := lockExclusive(dir)
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	logrus.Infof("configuring baseline %s (%s)", b.Name, b.UUID)
	res, err := guest.Setup(ctx, dir, mode)
	if err != nil {
		return nil, fmt.Errorf("setup of %s failed: %w", b.UUID, err)
	}

	b, err = updateRecord(b.UUID, func(b *Baseline) { applySetup(b, res) })
	if err != nil {
		return nil, fmt.Errorf("save baseline after setup: %w", err)
	}

	logrus.Infof("baseline %s configured, agent version %q", b.UUID, b.AgentVersion)
	return b, nil
}

// Duplicate clones an imported baseline into a new one named newName. The
// clone shares blocks with the source until either is written to, and is
// configured independently from then on. On failure nothing is left behind.
func Duplicate(identifier, newName string) (_ *Baseline, err error) {
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return nil, errors.New("name is required")
	}
	src, err := Resolve(identifier)
	if err != nil {
		return nil, err
	}
	if err := nameFree(newName, ""); err != nil {
		return nil, err
	}

	id, err := newUUID()
	if err != nil {
		return nil, err
	}
	dir, err := newDir(id)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			removeIncomplete(dir)
		}
	}()
	if err := src.Snapshot(dir); err != nil {
		return nil, fmt.Errorf("duplicate %s: %w", src.UUID, err)
	}

	dup := *src
	dup.UUID, dup.Name = id, newName
	dup.Features = slices.Clone(src.Features)
	dup.CreatedAt, dup.UpdatedAt = time.Time{}, time.Time{}
	if err := createRecord(&dup); err != nil {
		return nil, fmt.Errorf("save baseline: %w", err)
	}

	logrus.Infof("duplicated baseline %s (%s) as %s (%s)", src.Name, src.UUID, dup.Name, dup.UUID)
	return &dup, nil
}

// errInUse is returned when another machbox process holds a
// conflicting lock on a baseline.
var errInUse = errors.New("baseline is in use by another machbox command " +
	"(vm import, setup, duplicate or remove, or a run being created); try again when it is done")

// lockExclusive takes the exclusive lock of a baseline directory, held by
// whatever writes to the baseline or removes it: no other lock, shared or
// exclusive, is granted meanwhile. Closing the file releases it.
func lockExclusive(dir string) (*os.File, error) {
	return flock(dir, unix.LOCK_EX)
}

// readLock takes a shared lock of a baseline directory, held while
// copying it (a run's snapshot, a duplicate): copies go on
// together, never while the baseline is written or removed.
func readLock(dir string) (*os.File, error) {
	return flock(dir, unix.LOCK_SH)
}

// flock locks dir without waiting: a conflicting holder is a
// command that can take an hour (setup), so it fails at once instead.
func flock(dir string, how int) (*os.File, error) {
	f, err := os.Open(dir) // #nosec G304 -- a managed baseline directory
	if err != nil {
		return nil, fmt.Errorf("open baseline: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), how|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errInUse
		}
		return nil, fmt.Errorf("lock baseline: %w", err)
	}
	return f, nil
}

// Rename changes the display name of a baseline.
func Rename(identifier, newName string) (*Baseline, error) {
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return nil, errors.New("name is required")
	}

	b, err := Resolve(identifier)
	if err != nil {
		return nil, err
	}
	b, err = updateRecord(b.UUID, func(b *Baseline) { b.Name = newName })
	if err != nil {
		return nil, fmt.Errorf("rename baseline: %w", err)
	}
	return b, nil
}

// Remove deletes a baseline record and its on-disk bundle; it refuses
// while the baseline is in use.
func Remove(identifier string) (*Baseline, error) {
	b, err := Resolve(identifier)
	if err != nil {
		return nil, err
	}

	dir := dirOf(b.UUID)
	lock, err := lockExclusive(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if lock != nil {
		defer lock.Close()
	}
	// The record goes first: a removal that fails halfway leaves files
	// that no command lists, rather than a baseline missing some.
	if err := deleteRecord(b.UUID); err != nil {
		return nil, fmt.Errorf("remove baseline record: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, fmt.Errorf("remove baseline files %s: %w", dir, err)
	}

	logrus.Infof("removed baseline %s (%s)", b.Name, b.UUID)
	return b, nil
}

// Resolve looks up a baseline by UUID or name, which is unique.
func Resolve(identifier string) (*Baseline, error) {
	identifier = strings.TrimSpace(identifier)
	notFound := fmt.Errorf("no baseline found for %q", identifier)
	if identifier == "" {
		return nil, notFound
	}

	if looksLikeUUID(identifier) {
		b, err := getRecord(strings.ToLower(identifier))
		if err == nil {
			return b, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}

	baselines, err := findByName(identifier)
	if err != nil {
		return nil, err
	}
	if len(baselines) == 0 {
		return nil, notFound
	}
	return &baselines[0], nil
}

func newUUID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("generate uuid: %w", err)
	}
	return id.String(), nil
}

func looksLikeUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}
