package linux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/assets"
	"github.com/ac0d3r/machbox/internal/platform"
	"github.com/ac0d3r/machbox/internal/terminal"

	"github.com/sirupsen/logrus"
)

const (
	bootTimeout     = 10 * time.Minute
	taskTimeout     = 5 * time.Minute
	shutdownTimeout = 10 * time.Minute // package upgrades in progress finish first
)

// installScript waits for cloud-init, which on an import has just installed
// the agent and must finish before the guest stops.
const installScript = `cloud-init status --wait >/dev/null
set -e
dir=$(mktemp -d)
mount -o ro /dev/disk/by-label/cidata "$dir"
sh "$dir/install.sh"
umount "$dir"`

// Setup installs the agent, opens a terminal if mode is platform.SetupTools,
// and checks the result, each in a boot of its own: the new agent serves the
// terminal, and the check sees what runs will. Only the terminal has a network.
func (Guest) Setup(ctx context.Context, dir string, mode platform.SetupMode) (*platform.SetupResult, error) {
	if mode == platform.SetupTools && !terminal.Interactive() {
		return nil, errors.New("installing tools needs a terminal on stdin and stdout; --agent-only updates only the agent")
	}
	seed, err := assets.LinuxSeed()
	if err != nil {
		return nil, err
	}
	logrus.Info("installing the guest agent")
	err = withGuest(ctx, dir, platform.VMOptions{Disks: []platform.StorageDisk{{Path: seed, ReadOnly: true}}},
		func(g *bootedGuest) error { return g.installAgent(ctx) })
	if err != nil {
		return nil, fmt.Errorf("install the guest agent: %w", err)
	}

	if mode == platform.SetupTools {
		logrus.Info("starting the guest for you to install tools")
		opts := platform.VMOptions{Network: platform.Network{Enable: true, Mode: platform.NetworkNAT}}
		if err := withGuest(ctx, dir, opts, func(g *bootedGuest) error { return g.openTerminal(ctx) }); err != nil {
			return nil, fmt.Errorf("install tools: %w", err)
		}
	}

	logrus.Info("checking the guest")
	var res *platform.SetupResult
	err = withGuest(ctx, dir, platform.VMOptions{}, func(g *bootedGuest) error {
		var err error
		res, err = g.check(ctx)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("check the guest: %w", err)
	}
	agent.LogGuest(res.Info, res.Features)
	return res, nil
}

type bootedGuest struct {
	machine platform.Machine
	agent   *agent.Client
	info    agent.GuestInfo
}

// withGuest boots dir, calls fn once the agent answers and shuts the guest
// down.
func withGuest(ctx context.Context, dir string, opts platform.VMOptions, fn func(*bootedGuest) error) error {
	m, err := newMachine(dir, opts)
	if err != nil {
		return fmt.Errorf("create vm: %w", err)
	}
	if err := m.Start(); err != nil {
		return err
	}
	defer platform.Stop(m)

	bootCtx, cancel := context.WithTimeout(ctx, bootTimeout)
	defer cancel()
	c, info, err := agent.WaitReady(bootCtx, m.DialAgent, time.Second)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if bootCtx.Err() != nil {
			return fmt.Errorf("no guest agent after %s; the image must be for arm64, with cloud-init and systemd", bootTimeout)
		}
		return fmt.Errorf("wait for guest agent: %w", err)
	}
	g := &bootedGuest{machine: m, agent: c, info: info}
	if err := fn(g); err != nil {
		return err
	}
	return g.powerOff(ctx)
}

// installAgent works with an older agent too.
func (g *bootedGuest) installAgent(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, taskTimeout)
	defer cancel()
	_, err := g.agent.RunTask(ctx, &agent.Task{
		Command: "/bin/sh",
		Args:    []string{"-c", installScript},
		Timeout: int(taskTimeout / time.Second),
	})
	return err
}

func (g *bootedGuest) validate() error {
	if err := agent.CompatibleAgent(g.info.AgentVersion); err != nil {
		return err
	}
	if !agent.ValidUserName(g.info.ConsoleUser) {
		return errors.New("the guest has no ordinary user (uid 1000 or above) who can log in")
	}
	return nil
}

// openTerminal returns once the user leaves the shell or shuts the guest
// down; after a restart it opens another.
func (g *bootedGuest) openTerminal(ctx context.Context) error {
	for {
		if err := g.validate(); err != nil {
			return err
		}
		user := g.info.ConsoleUser
		fmt.Fprintf(os.Stderr, "\nInstall what your plugins need, as %s. Exit the shell to finish.\n\n", user)
		_, err := terminal.Run(ctx, g.agent, os.Stdin, os.Stdout, agent.TTYRequest{
			User:    user,
			Command: "/bin/sh",
			Args:    []string{"-c", `cd; exec "$SHELL" -l`},
		})
		fmt.Fprintln(os.Stderr)
		if errors.Is(err, terminal.ErrDisconnected) {
			return nil
		}
		if !errors.Is(err, terminal.ErrLost) {
			return err
		}
		logrus.Info("terminal session lost; waiting for the guest to shut down or restart")
		if err := g.reconnect(ctx); err != nil {
			return err
		}
		if g.off() {
			return nil
		}
	}
}

// reconnect waits until the guest is off or its agent answers again.
func (g *bootedGuest) reconnect(ctx context.Context) error {
	waitCtx, cancel := g.whileOn(ctx, shutdownTimeout)
	defer cancel()
	_, info, err := agent.WaitReady(waitCtx, g.machine.DialAgent, time.Second)
	switch {
	case g.off():
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return fmt.Errorf("the guest neither shut down nor restarted: %w", err)
	}
	g.info = info
	return nil
}

// whileOn returns a context that also ends when the guest is off.
func (g *bootedGuest) whileOn(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	go func() {
		select {
		case <-g.machine.AlreadyShutdown():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (g *bootedGuest) off() bool {
	select {
	case <-g.machine.AlreadyShutdown():
		return true
	default:
		return false
	}
}

func (g *bootedGuest) check(ctx context.Context) (*platform.SetupResult, error) {
	if err := g.validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, taskTimeout)
	defer cancel()
	report, err := g.agent.Check(ctx)
	if err != nil {
		return nil, err
	}
	features := []string{agent.FeatureAgent}
	for _, f := range report.Features {
		if agent.KnownFeature(f) && !slices.Contains(features, f) {
			features = append(features, f)
		}
	}
	return &platform.SetupResult{Info: g.info, Features: features}, nil
}

// powerOffScript lets the boot finish first: the agent answers before that,
// and a service stopped while it starts can hold up the shutdown for 90 s.
const powerOffScript = `timeout 30 systemctl is-system-running --wait >/dev/null
systemctl poweroff`

// powerOff shuts down cleanly: runs start from this disk.
func (g *bootedGuest) powerOff(ctx context.Context) error {
	ctx, cancel := g.whileOn(ctx, shutdownTimeout)
	defer cancel()
	// The connection may end before the answer.
	_, taskErr := g.agent.RunTask(ctx, &agent.Task{Command: "/bin/sh", Args: []string{"-c", powerOffScript}})
	<-ctx.Done()
	if g.off() {
		return nil
	}
	return fmt.Errorf("the guest did not shut down: %w", errors.Join(ctx.Err(), taskErr))
}
