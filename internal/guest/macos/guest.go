// Package macos is macOS as a guest: baselines imported from VirtualBuddy and
// set up in a window, and what booting and using them takes. Its guest side
// is guest-agent/macos.
package macos

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/platform"

	"github.com/sirupsen/logrus"
)

// Guest implements platform.GuestOS.
type Guest struct{}

var _ platform.GuestOS = Guest{}

// ImportBaseline clones the VirtualBuddy bundle src. It keeps only what
// machbox boots from; VirtualBuddy metadata stays behind.
func (Guest) ImportBaseline(src, dir string) error {
	bundle, err := decodeVBVM(src)
	if err != nil {
		return err
	}
	return bundle.Snapshot(dir)
}

// Snapshot implements platform.GuestOS. A snapshot is a bundle too.
func (Guest) Snapshot(baseline, dir string) error {
	bundle, err := LoadBundle(baseline)
	if err != nil {
		return fmt.Errorf("load baseline bundle: %w", err)
	}
	return bundle.Snapshot(dir)
}

// NewMachine implements platform.GuestOS.
func (Guest) NewMachine(dir string, opts platform.VMOptions) (platform.Machine, error) {
	bundle, err := LoadBundle(dir)
	if err != nil {
		return nil, fmt.Errorf("load bundle: %w", err)
	}
	return newMachine(bundle, opts)
}

// sessionTimeout bounds the wait for the baseline's automatic login.
const sessionTimeout = 5 * time.Minute

var sessionPoll = 2 * time.Second

// WaitSession waits until a user is logged in at the guest console with
// their desktop up. The agent starts before that; baselines log in
// automatically, so samples get a real GUI session.
func (Guest) WaitSession(ctx context.Context, getInfo func(context.Context) (agent.GuestInfo, error)) (string, error) {
	waitCtx, cancel := context.WithTimeout(ctx, sessionTimeout)
	defer cancel()
	logrus.Info("waiting for the guest user session")
	for {
		info, err := getInfo(waitCtx)
		if err == nil && info.ConsoleUser != "" {
			// Terminal sessions run as this user, and the guest may lie:
			// refuse anything but a user name.
			if !agent.ValidUserName(info.ConsoleUser) {
				return "", fmt.Errorf("guest console user %q is not a valid user name", info.ConsoleUser)
			}
			logrus.Infof("guest user %s logged in", info.ConsoleUser)
			return info.ConsoleUser, nil
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", fmt.Errorf("no user logged in at the guest console after %s; "+
				"enable automatic login on the baseline (see docs/environment-setup.md)", sessionTimeout)
		case <-time.After(sessionPoll):
		}
	}
}

// LiveFeatures implements platform.GuestOS: only SIP is read live.
func (Guest) LiveFeatures(recorded []string, info agent.GuestInfo) []string {
	return agent.WithSIP(recorded, info.SIPDisabled)
}

// CheckBaseline fails before boot when the guest could not read the
// share, which every job uses for the plugin's files: with SIP on, TCC keeps
// it from an agent without Full Disk Access.
func (Guest) CheckBaseline(features []string) error {
	if slices.Contains(features, agent.FeatureSIPDisabled) || slices.Contains(features, agent.FeatureFullDiskAccess) {
		return nil
	}
	return errors.New("SIP is on and the agent lacks Full Disk Access, so the guest cannot read the plugin or inputs; " +
		"grant it in Machbox Setup (machbox vm setup, see docs/environment-setup.md)")
}
