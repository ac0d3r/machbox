package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ac0d3r/machbox/internal/assets"
	"github.com/ac0d3r/machbox/internal/db"
	"github.com/ac0d3r/machbox/internal/host"
	"github.com/ac0d3r/machbox/internal/platform"

	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// ImportOptions configures a baseline import.
type ImportOptions struct {
	VbvmPath string // source VirtualBuddy bundle; never modified
	Name     string // display name, unique among baselines
}

// Import clones a VirtualBuddy VM into the managed baseline directory, runs setup
// (GUI + guest agent handshake), and records the baseline. On failure the
// clone is removed and nothing is recorded.
func Import(ctx context.Context, opts ImportOptions) (vm *db.VM, err error) {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return nil, errors.New("name is required")
	}
	if strings.TrimSpace(opts.VbvmPath) == "" {
		return nil, errors.New("vbvm path is required")
	}
	// Checked again when the baseline is recorded; this saves setting up
	// one that cannot be.
	if err := db.NameFree(name, ""); err != nil {
		return nil, err
	}

	src, err := filepath.Abs(opts.VbvmPath)
	if err != nil {
		return nil, fmt.Errorf("resolve vbvm path: %w", err)
	}
	id, err := newUUID()
	if err != nil {
		return nil, err
	}
	// VirtualBuddy runs only macOS.
	vm = &db.VM{UUID: id, Name: name, GuestOS: db.GuestMacOS}
	guest, err := host.Guest(vm)
	if err != nil {
		return nil, err
	}

	dir := assets.VMPath(id)
	defer func() {
		if err == nil {
			return
		}
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			logrus.Warnf("failed to remove incomplete baseline %s: %v", dir, rmErr)
		} else {
			logrus.Infof("removed incomplete baseline %s", id)
		}
	}()

	logrus.Infof("importing baseline %q from %s", name, src)
	if err = guest.ImportBaseline(src, dir); err != nil {
		return nil, fmt.Errorf("import vm bundle: %w", err)
	}
	lock, err := lockBaseline(dir)
	if err != nil {
		return nil, err
	}
	// Held until the record exists. Nothing can look dir up before that,
	// but setup expects its caller to hold the lock.
	defer lock.Close()

	res, err := guest.Setup(ctx, dir, platform.PurposeImport)
	if err != nil {
		return nil, fmt.Errorf("import %s failed: %w", id, err)
	}

	applySetup(vm, res)
	if err = db.CreateVM(vm); err != nil {
		return nil, fmt.Errorf("save baseline: %w", err)
	}

	logrus.Infof("baseline %s is ready", id)
	return vm, nil
}

// applySetup records what setup found in vm.
func applySetup(vm *db.VM, res *platform.SetupResult) {
	vm.OSName = res.Info.OSName
	vm.OSVersion = res.Info.OSVersion
	vm.OSBuild = res.Info.BuildVersion
	vm.AgentVersion = res.Info.AgentVersion
	vm.Features = res.Features
}

// Reconfigure boots an imported baseline with the current guest.dmg attached
// so the user can run Machbox Setup, then refreshes guest metadata in its
// record. The on-disk baseline is kept on failure.
func Reconfigure(ctx context.Context, identifier string) (*db.VM, error) {
	vm, err := Resolve(identifier)
	if err != nil {
		return nil, err
	}
	guest, err := host.Guest(vm)
	if err != nil {
		return nil, err
	}

	dir := assets.VMPath(vm.UUID)
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("baseline files %s: %w", dir, err)
	}
	// Held while setup writes to the baseline, and until its record is saved.
	lock, err := lockBaseline(dir)
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	logrus.Infof("configuring baseline %s (%s)", vm.Name, vm.UUID)
	res, err := guest.Setup(ctx, dir, platform.PurposeReconfigure)
	if err != nil {
		return nil, fmt.Errorf("setup of %s failed: %w", vm.UUID, err)
	}

	vm, err = db.UpdateVM(vm.UUID, func(vm *db.VM) { applySetup(vm, res) })
	if err != nil {
		return nil, fmt.Errorf("save baseline after setup: %w", err)
	}

	logrus.Infof("baseline %s configured, agent version %q", vm.UUID, vm.AgentVersion)
	return vm, nil
}

// Duplicate clones an imported baseline into a new one named newName. The
// clone shares blocks with the source until either is written to, and is
// configured independently from then on. On failure nothing is left behind.
func Duplicate(identifier, newName string) (*db.VM, error) {
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return nil, errors.New("name is required")
	}
	src, err := Resolve(identifier)
	if err != nil {
		return nil, err
	}
	guest, err := host.Guest(src)
	if err != nil {
		return nil, err
	}
	if err := db.NameFree(newName, ""); err != nil {
		return nil, err
	}

	id, err := newUUID()
	if err != nil {
		return nil, err
	}
	dir := assets.VMPath(id)
	if err := cloneBaseline(guest, assets.VMPath(src.UUID), dir); err != nil {
		return nil, fmt.Errorf("duplicate %s: %w", src.UUID, err)
	}

	dup := *src
	dup.UUID, dup.Name = id, newName
	dup.Features = slices.Clone(src.Features)
	dup.CreatedAt, dup.UpdatedAt = time.Time{}, time.Time{}
	if err := db.CreateVM(&dup); err != nil {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			logrus.Warnf("failed to remove incomplete baseline %s: %v", dir, rmErr)
		}
		return nil, fmt.Errorf("save baseline: %w", err)
	}

	logrus.Infof("duplicated baseline %s (%s) as %s (%s)", src.Name, src.UUID, dup.Name, dup.UUID)
	return &dup, nil
}

// cloneBaseline clones the baseline of guest at src to dst, which must not exist. It
// holds src's shared lock: a baseline being configured is mid-write.
func cloneBaseline(guest platform.GuestOS, src, dst string) (err error) {
	lock, err := readLockBaseline(src)
	if err != nil {
		return err
	}
	defer lock.Close()

	if err := guest.CloneBaseline(src, dst); err != nil {
		if rmErr := os.RemoveAll(dst); rmErr != nil {
			logrus.Warnf("failed to remove incomplete baseline %s: %v", dst, rmErr)
		}
		return err
	}
	return nil
}

// errBaselineInUse is returned when another machbox process holds a
// conflicting lock on a baseline.
var errBaselineInUse = errors.New("baseline is in use by another machbox command " +
	"(vm import, setup, duplicate or remove, or a run being created); try again when it is done")

// lockBaseline takes the exclusive lock of a baseline directory, held by
// whatever writes to the baseline or removes it: no other lock, shared or
// exclusive, is granted meanwhile. Closing the file releases it.
func lockBaseline(dir string) (*os.File, error) {
	return flockBaseline(dir, unix.LOCK_EX)
}

// readLockBaseline takes a shared lock of a baseline directory, held while
// copying it (a run's snapshot, a duplicate): copies go on
// together, never while the baseline is written or removed.
func readLockBaseline(dir string) (*os.File, error) {
	return flockBaseline(dir, unix.LOCK_SH)
}

// flockBaseline locks dir without waiting: a conflicting holder is a
// command that can take an hour (setup), so it fails at once instead.
func flockBaseline(dir string, how int) (*os.File, error) {
	f, err := os.Open(dir) // #nosec G304 -- a managed baseline directory
	if err != nil {
		return nil, fmt.Errorf("open baseline: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), how|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errBaselineInUse
		}
		return nil, fmt.Errorf("lock baseline: %w", err)
	}
	return f, nil
}

// List returns imported baselines.
func List() ([]db.VM, error) {
	return db.ListVMs()
}

// Rename changes the display name of a baseline.
func Rename(identifier, newName string) (*db.VM, error) {
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return nil, errors.New("name is required")
	}

	vm, err := Resolve(identifier)
	if err != nil {
		return nil, err
	}
	vm, err = db.UpdateVM(vm.UUID, func(vm *db.VM) { vm.Name = newName })
	if err != nil {
		return nil, fmt.Errorf("rename baseline: %w", err)
	}
	return vm, nil
}

// Remove deletes a baseline record and its on-disk bundle; it refuses
// while the baseline is in use.
func Remove(identifier string) (*db.VM, error) {
	vm, err := Resolve(identifier)
	if err != nil {
		return nil, err
	}

	dir := assets.VMPath(vm.UUID)
	lock, err := lockBaseline(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if lock != nil {
		defer lock.Close()
	}
	// The record goes first: a removal that fails halfway leaves files
	// that no command lists, rather than a baseline missing some.
	if err := db.DeleteVM(vm.UUID); err != nil {
		return nil, fmt.Errorf("remove baseline record: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, fmt.Errorf("remove baseline files %s: %w", dir, err)
	}

	logrus.Infof("removed baseline %s (%s)", vm.Name, vm.UUID)
	return vm, nil
}

// Resolve looks up a baseline by UUID or name, which is unique.
func Resolve(identifier string) (*db.VM, error) {
	identifier = strings.TrimSpace(identifier)
	notFound := fmt.Errorf("no baseline found for %q", identifier)
	if identifier == "" {
		return nil, notFound
	}

	if looksLikeUUID(identifier) {
		vm, err := db.GetVMByUUID(strings.ToLower(identifier))
		if err == nil {
			return vm, nil
		}
		if !errors.Is(err, db.ErrNotFound) {
			return nil, err
		}
	}

	vms, err := db.FindVMsByName(identifier)
	if err != nil {
		return nil, err
	}
	if len(vms) == 0 {
		return nil, notFound
	}
	return &vms[0], nil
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
