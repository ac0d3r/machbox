package macos

import (
	"crypto/rand"
	"fmt"
	"net"

	"github.com/ac0d3r/machbox/internal/guest/macos/flow"
	"github.com/ac0d3r/machbox/internal/platform"
	vzhost "github.com/ac0d3r/machbox/internal/platform/vz"

	vz "github.com/Code-Hex/vz/v4"
)

// The guest display, in pixels.
const (
	displayWidth         = int64(1920)
	displayHeight        = int64(1200)
	displayPixelsPerInch = int64(80)
)

// newMachine returns the VM that boots bundle with opts.
func newMachine(bundle *Bundle, opts platform.VMOptions) (platform.Machine, error) {
	pcfg, err := newPlatformConf(bundle)
	if err != nil {
		return nil, fmt.Errorf("create platform configuration: %w", err)
	}
	bootloader, err := vz.NewMacOSBootLoader()
	if err != nil {
		return nil, fmt.Errorf("create macOS bootloader: %w", err)
	}
	graphics, err := newGraphics()
	if err != nil {
		return nil, err
	}
	mac, err := appleMACAddress()
	if err != nil {
		return nil, err
	}
	cfg := vzhost.Config{
		Platform:   pcfg,
		BootLoader: bootloader,
		CPUCount:   bundle.CPUCount,
		MemorySize: bundle.MemorySize,
		DiskPath:   bundle.DiskPath,
		Display:    &vzhost.Display{Device: graphics, Width: displayWidth, Height: displayHeight},
		MACAddress: mac,
		// The agent's listener does the same.
		WrapAgentConn: flow.Control,
	}
	// Optional: not every macOS version offers it.
	if trackpad, err := vz.NewMacTrackpadConfiguration(); err == nil {
		cfg.PointingDevices = append(cfg.PointingDevices, trackpad)
	}
	return vzhost.NewMachine(cfg, opts)
}

func newPlatformConf(b *Bundle) (*vz.MacPlatformConfiguration, error) {
	storage, err := vz.NewMacAuxiliaryStorage(b.AuxiliaryStoragePath)
	if err != nil {
		return nil, fmt.Errorf("create Mac auxiliary storage from %q: %w", b.AuxiliaryStoragePath, err)
	}

	hardware, err := vz.NewMacHardwareModelWithDataPath(b.HardwareModelPath)
	if err != nil {
		return nil, fmt.Errorf("create Mac hardware model from %q: %w", b.HardwareModelPath, err)
	}

	mid, err := vz.NewMacMachineIdentifierWithDataPath(b.MachineIdentifierPath)
	if err != nil {
		return nil, fmt.Errorf("create Mac machine identifier from %q: %w", b.MachineIdentifierPath, err)
	}

	c, err := vz.NewMacPlatformConfiguration(
		vz.WithMacAuxiliaryStorage(storage),
		vz.WithMacHardwareModel(hardware),
		vz.WithMacMachineIdentifier(mid),
	)
	if err != nil {
		return nil, fmt.Errorf("create Mac platform configuration: %w", err)
	}

	return c, nil
}

func newGraphics() (vz.GraphicsDeviceConfiguration, error) {
	dev, err := vz.NewMacGraphicsDeviceConfiguration()
	if err != nil {
		return nil, fmt.Errorf("create graphics device configuration: %w", err)
	}
	display, err := vz.NewMacGraphicsDisplayConfiguration(displayWidth, displayHeight, displayPixelsPerInch)
	if err != nil {
		return nil, fmt.Errorf("create graphics display configuration: %w", err)
	}
	dev.SetDisplays(display)
	return dev, nil
}

// appleMACAddress returns a random address under an Apple OUI: vz's default
// locally administered one gives the VM away.
func appleMACAddress() (*vz.MACAddress, error) {
	addr := net.HardwareAddr{0x3c, 0x22, 0xfb, 0, 0, 0}
	if _, err := rand.Read(addr[3:]); err != nil {
		return nil, fmt.Errorf("generate MAC address: %w", err)
	}
	mac, err := vz.NewMACAddress(addr)
	if err != nil {
		return nil, fmt.Errorf("create MAC address: %w", err)
	}
	return mac, nil
}
