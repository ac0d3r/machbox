// Package platform is what machbox needs of a VM (Machine) and of a system
// it runs as a guest (GuestOS). VMs are in platform/vz, guest systems in
// internal/guest; package baseline picks a baseline's.
package platform

import (
	"context"
	"net"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"

	"github.com/sirupsen/logrus"
)

// The guest systems, as baseline records and plugins name them.
const (
	GuestMacOS = "macos"
	GuestLinux = "linux"
)

// GuestOS is one system machbox runs as a guest. A baseline is a directory
// whose files only its system knows.
type GuestOS interface {
	// ImportBaseline makes a baseline in the directory dir (which must exist
	// and be empty) from the VM at src, which it never modifies.
	ImportBaseline(src, dir string) error
	// Snapshot makes a copy of a baseline, for a run to boot or to be a
	// baseline of its own, in the directory dir (which must exist and be
	// empty). What is written to one never reaches the other.
	Snapshot(baseline, dir string) error
	// Setup boots the baseline dir itself, for the guest agent to be
	// installed or updated, and returns what is then in place.
	Setup(ctx context.Context, dir string, mode SetupMode) (*SetupResult, error)
	// NewMachine returns a VM that boots the baseline or snapshot dir.
	NewMachine(dir string, opts VMOptions) (Machine, error)

	// CheckBaseline fails when no job could work on a baseline with the
	// recorded features. The caller adds which baseline it is.
	CheckBaseline(features []string) error
	// LiveFeatures returns the features of a booted guest: those recorded
	// for its baseline, corrected by what info, read live, tells.
	LiveFeatures(recorded []string, info agent.GuestInfo) []string
	// WaitSession waits until the booted guest is ready for a job's steps,
	// and returns the user its terminal sessions run as. info asks the
	// guest: agent.Client.Info.
	WaitSession(ctx context.Context, info func(context.Context) (agent.GuestInfo, error)) (string, error)
}

// Machine is one VM.
type Machine interface {
	// Start boots the VM and returns once it runs. The host does not
	// idle-sleep, which would pause the guest, until the VM has stopped.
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

// SetupMode is what Setup is for.
type SetupMode int

const (
	SetupImport SetupMode = iota // a new baseline
	SetupTools                   // update the agent, and the user installs tools
	SetupAgent                   // only update the agent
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
