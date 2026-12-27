// Package macos is macOS as a guest: baselines imported from VirtualBuddy and
// set up in a window, and what booting and using them takes. Its guest side
// is guest-agent/macos.
package macos

import (
	"fmt"

	"github.com/ac0d3r/machbox/internal/platform"
)

// Guest implements platform.GuestOS.
type Guest struct{}

var _ platform.GuestOS = Guest{}

// ImportBaseline clones the VirtualBuddy bundle src. It keeps only what
// machbox boots from; VirtualBuddy metadata stays behind.
func (Guest) ImportBaseline(src, dir string) error {
	bundle, err := DecodeVBVM(src)
	if err != nil {
		return err
	}
	_, err = bundle.Import(dir)
	return err
}

// CloneBaseline implements platform.GuestOS.
func (Guest) CloneBaseline(src, dst string) error {
	bundle, err := LoadBundle(src)
	if err != nil {
		return fmt.Errorf("load baseline bundle: %w", err)
	}
	_, err = bundle.Import(dst)
	return err
}

// Snapshot implements platform.GuestOS. A snapshot is a bundle too.
func (Guest) Snapshot(baseline, dir string) error {
	bundle, err := LoadBundle(baseline)
	if err != nil {
		return fmt.Errorf("load baseline bundle: %w", err)
	}
	_, err = bundle.Snapshot(dir)
	return err
}

// NewMachine implements platform.GuestOS.
func (Guest) NewMachine(dir string, opts platform.VMOptions) (platform.Machine, error) {
	bundle, err := LoadBundle(dir)
	if err != nil {
		return nil, fmt.Errorf("load bundle: %w", err)
	}
	return newMachine(bundle, opts)
}
