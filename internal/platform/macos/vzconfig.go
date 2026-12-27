package macos

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net"

	"github.com/ac0d3r/machbox/internal/platform"

	vz "github.com/Code-Hex/vz/v4"
)

// The guest display, in pixels.
const (
	displayWidth         = int64(1920)
	displayHeight        = int64(1200)
	displayPixelsPerInch = int64(80)
)

// newVMConfig returns the configuration that boots bundle with opts.
func newVMConfig(bundle *Bundle, opts platform.VMOptions) (*vz.VirtualMachineConfiguration, error) {
	pcfg, err := newPlatformConf(bundle)
	if err != nil {
		return nil, fmt.Errorf("create platform configuration: %w", err)
	}
	bootloader, err := vz.NewMacOSBootLoader()
	if err != nil {
		return nil, fmt.Errorf("create macOS bootloader: %w", err)
	}
	vmcfg, err := vz.NewVirtualMachineConfiguration(bootloader, bundle.CPUCount, bundle.MemorySize)
	if err != nil {
		return nil, fmt.Errorf("create virtual machine configuration: %w", err)
	}
	vmcfg.SetPlatformVirtualMachineConfiguration(pcfg)

	if err := configureGraphics(vmcfg); err != nil {
		return nil, err
	}
	// The boot disk first, writable.
	if err := configureStorage(vmcfg, append([]platform.StorageDisk{{Path: bundle.DiskPath}}, opts.Disks...)); err != nil {
		return nil, err
	}
	if err := configurePointingDevices(vmcfg); err != nil {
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
	if err := configureNetwork(vmcfg, opts.Network); err != nil {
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

func configureGraphics(vmcfg *vz.VirtualMachineConfiguration) error {
	dev, err := vz.NewMacGraphicsDeviceConfiguration()
	if err != nil {
		return fmt.Errorf("create graphics device configuration: %w", err)
	}
	display, err := vz.NewMacGraphicsDisplayConfiguration(displayWidth, displayHeight, displayPixelsPerInch)
	if err != nil {
		return fmt.Errorf("create graphics display configuration: %w", err)
	}
	dev.SetDisplays(display)
	vmcfg.SetGraphicsDevicesVirtualMachineConfiguration([]vz.GraphicsDeviceConfiguration{dev})
	return nil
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

func configurePointingDevices(vmcfg *vz.VirtualMachineConfiguration) error {
	usbPointer, err := vz.NewUSBScreenCoordinatePointingDeviceConfiguration()
	if err != nil {
		return fmt.Errorf("create USB pointing device configuration: %w", err)
	}
	devices := []vz.PointingDeviceConfiguration{usbPointer}
	// Optional: not every macOS version offers it.
	if trackpad, err := vz.NewMacTrackpadConfiguration(); err == nil {
		devices = append(devices, trackpad)
	}
	vmcfg.SetPointingDevicesVirtualMachineConfiguration(devices)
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

func configureNetwork(vmcfg *vz.VirtualMachineConfiguration, n platform.Network) error {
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
	mac, err := appleMACAddress()
	if err != nil {
		return err
	}
	dev.SetMACAddress(mac)
	vmcfg.SetNetworkDevicesVirtualMachineConfiguration([]*vz.VirtioNetworkDeviceConfiguration{dev})
	return nil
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
