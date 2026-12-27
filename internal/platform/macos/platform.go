// Package macos runs macOS guests on a Mac: Apple's Virtualization.framework,
// APFS clones, baselines imported from VirtualBuddy and set up in a window.
// Its guest side is guest-agent/macos.
package macos

import (
	"fmt"

	"github.com/ac0d3r/machbox/internal/platform"
)

// Platform implements platform.Platform.
type Platform struct{}

var _ platform.Platform = Platform{}

// ImportBaseline clones the VirtualBuddy bundle src. It keeps only what
// machbox boots from; VirtualBuddy metadata stays behind.
func (Platform) ImportBaseline(src, dir string) error {
	bundle, err := DecodeVBVM(src)
	if err != nil {
		return err
	}
	_, err = bundle.Import(dir)
	return err
}

// CloneBaseline implements platform.Platform.
func (Platform) CloneBaseline(src, dst string) error {
	bundle, err := LoadBundle(src)
	if err != nil {
		return fmt.Errorf("load baseline bundle: %w", err)
	}
	_, err = bundle.Import(dst)
	return err
}

// Snapshot implements platform.Platform. A snapshot is a bundle too.
func (Platform) Snapshot(baseline, dir string) error {
	bundle, err := LoadBundle(baseline)
	if err != nil {
		return fmt.Errorf("load baseline bundle: %w", err)
	}
	_, err = bundle.Snapshot(dir)
	return err
}

// NewMachine implements platform.Platform.
func (Platform) NewMachine(dir string, opts platform.VMOptions) (platform.Machine, error) {
	bundle, err := LoadBundle(dir)
	if err != nil {
		return nil, fmt.Errorf("load bundle: %w", err)
	}
	return newMachine(bundle, opts)
}
