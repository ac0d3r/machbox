package vz

import (
	"errors"
	"fmt"
	"net"

	"github.com/ac0d3r/machbox/internal/platform"

	vz "github.com/Code-Hex/vz/v4"
)

// Config is what a guest system boots with; the rest is the same for all.
type Config struct {
	Platform   vz.PlatformConfiguration
	BootLoader vz.BootLoader
	CPUCount   uint
	MemorySize uint64
	// DiskPath is the boot disk, attached writable before any other.
	DiskPath string

	// Display is shown by Machine.ShowGraphic; nil for none.
	Display *Display
	// PointingDevices are added to the USB one.
	PointingDevices []vz.PointingDeviceConfiguration
	// MACAddress is the network device's, if there is one.
	MACAddress *vz.MACAddress

	// WrapAgentConn, if set, wraps each connection to the guest agent, as
	// the agent's listener does on its side.
	WrapAgentConn func(net.Conn) net.Conn
}

// Display is a guest display, its size in pixels.
type Display struct {
	Device        vz.GraphicsDeviceConfiguration
	Width, Height int64
}

// newVMConfig returns the configuration that boots cfg with opts.
func newVMConfig(cfg Config, opts platform.VMOptions) (*vz.VirtualMachineConfiguration, error) {
	vmcfg, err := vz.NewVirtualMachineConfiguration(cfg.BootLoader, cfg.CPUCount, cfg.MemorySize)
	if err != nil {
		return nil, fmt.Errorf("create virtual machine configuration: %w", err)
	}
	vmcfg.SetPlatformVirtualMachineConfiguration(cfg.Platform)

	if cfg.Display != nil {
		vmcfg.SetGraphicsDevicesVirtualMachineConfiguration([]vz.GraphicsDeviceConfiguration{cfg.Display.Device})
	}
	// The boot disk first, writable.
	if err := configureStorage(vmcfg, append([]platform.StorageDisk{{Path: cfg.DiskPath}}, opts.Disks...)); err != nil {
		return nil, err
	}
	if err := configurePointingDevices(vmcfg, cfg.PointingDevices); err != nil {
		return nil, err
	}
	if err := configureKeyboard(vmcfg); err != nil {
		return nil, err
	}
	if err := configureEntropy(vmcfg); err != nil {
		return nil, err
	}
	if err := configureVirtioSocket(vmcfg); err != nil {
		return nil, err
	}
	if err := configureFileSystemDevice(vmcfg, opts.Shares); err != nil {
		return nil, err
	}
	if err := configureNetwork(vmcfg, opts.Network, cfg.MACAddress); err != nil {
		return nil, err
	}

	ok, err := vmcfg.Validate()
	if err != nil {
		return nil, fmt.Errorf("invalid virtual machine configuration: %w", err)
	}
	if !ok {
		return nil, errors.New("invalid virtual machine configuration")
	}
	return vmcfg, nil
}

func configureStorage(vmcfg *vz.VirtualMachineConfiguration, disks []platform.StorageDisk) error {
	devices := make([]vz.StorageDeviceConfiguration, 0, len(disks))
	for _, d := range disks {
		attachment, err := vz.NewDiskImageStorageDeviceAttachment(d.Path, d.ReadOnly)
		if err != nil {
			return fmt.Errorf("create disk attachment for %q: %w", d.Path, err)
		}
		block, err := vz.NewVirtioBlockDeviceConfiguration(attachment)
		if err != nil {
			return fmt.Errorf("create block device for %q: %w", d.Path, err)
		}
		devices = append(devices, block)
	}
	vmcfg.SetStorageDevicesVirtualMachineConfiguration(devices)
	return nil
}

func configurePointingDevices(vmcfg *vz.VirtualMachineConfiguration, more []vz.PointingDeviceConfiguration) error {
	usbPointer, err := vz.NewUSBScreenCoordinatePointingDeviceConfiguration()
	if err != nil {
		return fmt.Errorf("create USB pointing device configuration: %w", err)
	}
	vmcfg.SetPointingDevicesVirtualMachineConfiguration(append([]vz.PointingDeviceConfiguration{usbPointer}, more...))
	return nil
}

func configureKeyboard(vmcfg *vz.VirtualMachineConfiguration) error {
	keyboard, err := vz.NewUSBKeyboardConfiguration()
	if err != nil {
		return fmt.Errorf("create USB keyboard configuration: %w", err)
	}
	vmcfg.SetKeyboardsVirtualMachineConfiguration([]vz.KeyboardConfiguration{keyboard})
	return nil
}

func configureEntropy(vmcfg *vz.VirtualMachineConfiguration) error {
	entropy, err := vz.NewVirtioEntropyDeviceConfiguration()
	if err != nil {
		return fmt.Errorf("create entropy device configuration: %w", err)
	}
	vmcfg.SetEntropyDevicesVirtualMachineConfiguration([]*vz.VirtioEntropyDeviceConfiguration{entropy})
	return nil
}

func configureVirtioSocket(vmcfg *vz.VirtualMachineConfiguration) error {
	socket, err := vz.NewVirtioSocketDeviceConfiguration()
	if err != nil {
		return fmt.Errorf("create virtio socket device configuration: %w", err)
	}
	vmcfg.SetSocketDevicesVirtualMachineConfiguration([]vz.SocketDeviceConfiguration{socket})
	return nil
}

func configureFileSystemDevice(vmcfg *vz.VirtualMachineConfiguration, shares []platform.ShareDir) error {
	var devices []vz.DirectorySharingDeviceConfiguration

	for _, s := range shares {
		dir, err := vz.NewSharedDirectory(s.Dir, s.ReadOnly)
		if err != nil {
			return fmt.Errorf("create shared directory: %w", err)
		}

		share, err := vz.NewSingleDirectoryShare(dir)
		if err != nil {
			return fmt.Errorf("create single directory share: %w", err)
		}

		fsDev, err := vz.NewVirtioFileSystemDeviceConfiguration(s.Tag)
		if err != nil {
			return fmt.Errorf("create virtio filesystem device configuration: %w", err)
		}
		fsDev.SetDirectoryShare(share)

		devices = append(devices, fsDev)
	}

	vmcfg.SetDirectorySharingDevicesVirtualMachineConfiguration(devices)
	return nil
}

func configureNetwork(vmcfg *vz.VirtualMachineConfiguration, n platform.Network, mac *vz.MACAddress) error {
	if !n.Enable {
		return nil
	}
	var (
		attachment vz.NetworkDeviceAttachment
		err        error
	)
	switch n.Mode {
	case platform.NetworkNAT:
		if attachment, err = vz.NewNATNetworkDeviceAttachment(); err != nil {
			return fmt.Errorf("create NAT network device attachment: %w", err)
		}
	case platform.NetworkGateway:
		if n.File == nil {
			return errors.New("gateway network needs a socket")
		}
		if attachment, err = vz.NewFileHandleNetworkDeviceAttachment(n.File); err != nil {
			return fmt.Errorf("create file handle network device attachment: %w", err)
		}
	default:
		return fmt.Errorf("unknown network %q", n.Mode)
	}

	dev, err := vz.NewVirtioNetworkDeviceConfiguration(attachment)
	if err != nil {
		return fmt.Errorf("create virtio network device configuration: %w", err)
	}
	if mac != nil {
		dev.SetMACAddress(mac)
	}
	vmcfg.SetNetworkDevicesVirtualMachineConfiguration([]*vz.VirtioNetworkDeviceConfiguration{dev})
	return nil
}
