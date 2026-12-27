// Package platform is what machbox needs from the host (Platform, Machine)
// and from the systems it runs as guests there (GuestOS). Hosts are in
// packages below this one (vz), guest systems in internal/guest; the rest of
// machbox gets them from package host.
package platform

import (
	"context"
	"net"
	"os"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/db"

	"github.com/sirupsen/logrus"
)

// Platform is one kind of host.
type Platform interface {
	// CloneFile makes name, which must not exist, in dst from the open
	// file in, sharing its blocks, with mode perm and nothing else a copy
	// would not carry. On error, nothing is left and the caller copies.
	CloneFile(in *os.File, dst *os.Root, name string, perm os.FileMode) error
	// MarkUntrusted marks a file that came from a guest, so the host's
	// system treats it with care.
	MarkUntrusted(path string) error
	// KeepAwake keeps the host from idle-sleeping, which would pause the
	// guest, until the returned func is called or machbox exits.
	KeepAwake() func()
}

// GuestOS is one system machbox runs as a guest. A baseline is a directory
// whose files only its system knows.
type GuestOS interface {
	// ImportBaseline makes the baseline dir, which must not exist, from the
	// VM at src, which it never modifies.
	ImportBaseline(src, dir string) error
	// CloneBaseline makes the baseline dst, which must not exist, from src.
	CloneBaseline(src, dst string) error
	// Snapshot makes what a run boots, in the directory dir (which must
	// exist), from a baseline. What the run writes never reaches it.
	Snapshot(baseline, dir string) error
	// Setup boots the baseline dir itself, for the guest agent to be
	// installed or updated, and returns what is then in place.
	Setup(ctx context.Context, dir string, purpose SetupPurpose) (*SetupResult, error)
	// NewMachine returns a VM that boots the baseline or snapshot dir.
	NewMachine(dir string, opts VMOptions) (Machine, error)

	// CheckBaseline fails when no job could work on the baseline.
	CheckBaseline(b *db.VM) error
	// WaitSession waits until the booted guest is ready for a job's steps,
	// and returns the user its terminal sessions run as.
	WaitSession(ctx context.Context, g Guest) (string, error)
}

// Guest is what WaitSession asks of a booted guest: agent.Client.
type Guest interface {
	Info(ctx context.Context) (agent.GuestInfo, error)
}

// Machine is one VM.
type Machine interface {
	// Start boots the VM and returns once it runs.
	Start() error
	// ShowGraphic shows the VM's display in a window until the window is
	// closed or the VM stops. Call it on the main thread.
	ShowGraphic() error
	// DialAgent connects to the guest agent.
	DialAgent(ctx context.Context) (net.Conn, error)
	// Shutdown stops the VM at once, without the guest's cooperation.
	Shutdown() error
	// AlreadyShutdown is closed once the VM has stopped, for any reason.
	AlreadyShutdown() <-chan struct{}
}

// SetupPurpose is why a baseline is set up.
type SetupPurpose int

const (
	PurposeImport SetupPurpose = iota
	PurposeReconfigure
)

// SetupResult is what a finished setup records about the baseline.
type SetupResult struct {
	Info     agent.GuestInfo
	Features []string
}

// Stop stops the VM at once and waits until it has released its files:
// a run's snapshot is discarded, and setup has the user close the window, so
// the guest need not shut down cleanly.
func Stop(m Machine) {
	if err := m.Shutdown(); err != nil {
		logrus.Warnf("stop the VM: %v", err)
	}
	select {
	case <-m.AlreadyShutdown():
	case <-time.After(30 * time.Second):
		logrus.Warn("timed out waiting for the VM to stop")
	}
}
