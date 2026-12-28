package linux

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/assets"
	"github.com/ac0d3r/machbox/internal/platform"

	"github.com/sirupsen/logrus"
)

const (
	// bootTimeout bounds each of setup's boots, the work in it included.
	bootTimeout = 10 * time.Minute
	// shutdownTimeout bounds the guest's own shutdown.
	shutdownTimeout = 2 * time.Minute
)

// installScript installs the agent from the seed disk. On an import
// cloud-init has just done so, and must finish before the guest stops; it is
// off in a baseline that is set up again.
const installScript = `cloud-init status --wait >/dev/null
set -e
dir=$(mktemp -d)
mount -o ro /dev/disk/by-label/cidata "$dir"
sh "$dir/install.sh"
umount "$dir"`

// Setup installs or updates the agent from the seed disk, then boots the
// baseline once more as runs do, to record what is in place. Both boots end
// with a clean shutdown: runs start from this disk. They have no network.
func (Guest) Setup(ctx context.Context, dir string) (*platform.SetupResult, error) {
	seed, err := assets.LinuxSeed()
	if err != nil {
		return nil, err
	}
	logrus.Info("installing the guest agent")
	err = withGuest(ctx, dir, []platform.StorageDisk{{Path: seed, ReadOnly: true}},
		func(ctx context.Context, c *agent.Client, _ agent.GuestInfo) error {
			// The agent here may be an older one: not checked.
			_, err := c.RunTask(ctx, &agent.Task{Command: "/bin/sh", Args: []string{"-c", installScript}, Timeout: 300})
			return err
		})
	if err != nil {
		return nil, fmt.Errorf("install the guest agent: %w", err)
	}

	logrus.Info("checking the guest")
	var res *platform.SetupResult
	err = withGuest(ctx, dir, nil, func(ctx context.Context, c *agent.Client, info agent.GuestInfo) (err error) {
		res, err = checkGuest(ctx, c, info)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("check the guest: %w", err)
	}
	agent.LogGuest(res.Info, res.Features)
	return res, nil
}

// withGuest boots dir, calls fn once the agent answers and shuts the guest
// down.
func withGuest(ctx context.Context, dir string, disks []platform.StorageDisk,
	fn func(context.Context, *agent.Client, agent.GuestInfo) error,
) error {
	ctx, cancel := context.WithTimeout(ctx, bootTimeout)
	defer cancel()
	m, err := newMachine(dir, platform.VMOptions{Disks: disks})
	if err != nil {
		return fmt.Errorf("create vm: %w", err)
	}
	if err := m.Start(); err != nil {
		return err
	}
	defer platform.Stop(m)

	c, info, err := agent.WaitReady(ctx, m.DialAgent, time.Second)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("no guest agent after %s; the image must be for arm64, with cloud-init and systemd", bootTimeout)
		}
		return fmt.Errorf("wait for guest agent: %w", err)
	}
	if err := fn(ctx, c, info); err != nil {
		return err
	}
	return powerOff(ctx, c, m)
}

// powerOffScript lets the boot finish first: the agent answers before that,
// and a service stopped while it starts can hold up the shutdown for 90 s.
const powerOffScript = `timeout 30 systemctl is-system-running --wait >/dev/null
systemctl poweroff`

// powerOff has the guest shut down, so that all it wrote is on its disk.
func powerOff(ctx context.Context, c *agent.Client, m platform.Machine) error {
	ctx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	// The connection may end before the answer.
	_, taskErr := c.RunTask(ctx, &agent.Task{Command: "/bin/sh", Args: []string{"-c", powerOffScript}})
	select {
	case <-m.AlreadyShutdown():
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the guest did not shut down: %w", errors.Join(ctx.Err(), taskErr))
	}
}

// checkGuest returns what is in place, or why no job could work with it.
func checkGuest(ctx context.Context, c *agent.Client, info agent.GuestInfo) (*platform.SetupResult, error) {
	if err := agent.CompatibleAgent(info.AgentVersion); err != nil {
		return nil, err
	}
	if !agent.ValidUserName(info.ConsoleUser) {
		return nil, errors.New("the guest has no ordinary user (uid 1000 or above) who can log in")
	}
	report, err := c.Check(ctx)
	if err != nil {
		return nil, err
	}
	features := []string{agent.FeatureAgent}
	for _, f := range report.Features {
		if agent.KnownFeature(f) && !slices.Contains(features, f) {
			features = append(features, f)
		}
	}
	return &platform.SetupResult{Info: info, Features: features}, nil
}
