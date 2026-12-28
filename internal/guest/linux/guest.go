// Package linux is Linux as a guest: baselines made from a distribution's
// cloud image, set up without a window. Its guest side is guest-agent/linux.
package linux

import (
	"context"
	"fmt"

	"github.com/ac0d3r/machbox/internal/agent"
	"github.com/ac0d3r/machbox/internal/platform"
)

// Guest implements platform.GuestOS.
type Guest struct{}

var _ platform.GuestOS = Guest{}

// NewMachine implements platform.GuestOS.
func (Guest) NewMachine(dir string, opts platform.VMOptions) (platform.Machine, error) {
	return newMachine(dir, opts)
}

// CheckBaseline implements platform.GuestOS: setup already refuses a
// baseline no job could work on.
func (Guest) CheckBaseline([]string) error { return nil }

// LiveFeatures implements platform.GuestOS: none are read live.
func (Guest) LiveFeatures(recorded []string, _ agent.GuestInfo) []string { return recorded }

// WaitSession returns the guest's ordinary user. Nobody has to log in for
// one to be there.
func (Guest) WaitSession(ctx context.Context, getInfo func(context.Context) (agent.GuestInfo, error)) (string, error) {
	info, err := getInfo(ctx)
	if err != nil {
		return "", fmt.Errorf("find the guest user: %w", err)
	}
	// Terminal sessions run as this user, and the guest may lie.
	if !agent.ValidUserName(info.ConsoleUser) {
		return "", fmt.Errorf("guest user %q is not a valid user name", info.ConsoleUser)
	}
	return info.ConsoleUser, nil
}
