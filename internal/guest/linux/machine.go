package linux

import (
	"fmt"
	"path/filepath"

	"github.com/ac0d3r/machbox/internal/platform"
	vzhost "github.com/ac0d3r/machbox/internal/platform/vz"

	vz "github.com/Code-Hex/vz/v4"
)

// The hardware every Linux guest gets.
const (
	cpuCount      = 4
	memorySize    = 4 << 30
	displayWidth  = 1280
	displayHeight = 800
)

// newMachine returns the VM that boots the baseline or snapshot dir.
func newMachine(dir string, opts platform.VMOptions) (platform.Machine, error) {
	id, err := vz.NewGenericMachineIdentifierWithDataPath(filepath.Join(dir, machineIdentifierName))
	if err != nil {
		return nil, fmt.Errorf("read machine identifier: %w", err)
	}
	pcfg, err := vz.NewGenericPlatformConfiguration(vz.WithGenericMachineIdentifier(id))
	if err != nil {
		return nil, fmt.Errorf("create platform configuration: %w", err)
	}
	vars, err := vz.NewEFIVariableStore(filepath.Join(dir, efiVariablesName))
	if err != nil {
		return nil, fmt.Errorf("open EFI variable store: %w", err)
	}
	bootloader, err := vz.NewEFIBootLoader(vz.WithEFIVariableStore(vars))
	if err != nil {
		return nil, fmt.Errorf("create EFI boot loader: %w", err)
	}
	graphics, err := vz.NewVirtioGraphicsDeviceConfiguration()
	if err != nil {
		return nil, fmt.Errorf("create graphics device: %w", err)
	}
	scanout, err := vz.NewVirtioGraphicsScanoutConfiguration(displayWidth, displayHeight)
	if err != nil {
		return nil, fmt.Errorf("create display: %w", err)
	}
	graphics.SetScanouts(scanout)
	return vzhost.NewMachine(vzhost.Config{
		Platform:   pcfg,
		BootLoader: bootloader,
		CPUCount:   cpuCount,
		MemorySize: memorySize,
		DiskPath:   filepath.Join(dir, diskName),
		Display:    &vzhost.Display{Device: graphics, Width: displayWidth, Height: displayHeight},
	}, opts)
}
