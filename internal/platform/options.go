package platform

import (
	"fmt"
	"os"
	"strings"
)

const (
	// NetworkNAT is vz NAT (vmnet): the system forwards the traffic.
	NetworkNAT = "nat"
	// NetworkGateway goes through machbox's user-mode gateway on the host,
	// which enforces an egress policy and can capture the traffic.
	NetworkGateway = "gateway"
)

var NetworkModes = []string{NetworkNAT, NetworkGateway}

// ParseNetwork returns the network for mode: "none" (or empty) or one of
// NetworkModes, case-insensitively.
func ParseNetwork(mode string) (Network, error) {
	if strings.EqualFold(mode, "none") || mode == "" {
		return Network{}, nil
	}
	for _, m := range NetworkModes {
		if strings.EqualFold(mode, m) {
			return Network{Enable: true, Mode: m}, nil
		}
	}
	return Network{}, fmt.Errorf("unknown network %q (none, %s)", mode, strings.Join(NetworkModes, ", "))
}

type Network struct {
	Enable bool
	Mode   string
	// File is the VM end of a connected datagram socket (the gateway).
	File *os.File
}

// Gateway reports whether n goes through the host gateway.
func (n Network) Gateway() bool {
	return n.Enable && n.Mode == NetworkGateway
}

type VMOptions struct {
	// Disks are attached after the bundle's boot disk.
	Disks   []StorageDisk
	Shares  []ShareDir
	Network Network
}

type ShareDir struct {
	Dir      string
	Tag      string
	ReadOnly bool
}

type StorageDisk struct {
	Path     string
	ReadOnly bool
}
