package server

import (
	"fmt"
	"net"
	"net/netip"
	"testing"
)

func TestReachableIPv4(t *testing.T) {
	var addrs []net.Addr
	for _, s := range []string{"127.0.0.1/8", "169.254.3.4/16", "fe80::1/64", "2001:db8::5/64", "192.168.64.5/24", "10.0.0.2/8"} {
		p := netip.MustParsePrefix(s)
		addrs = append(addrs, &net.IPNet{IP: p.Addr().AsSlice(), Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen())})
	}
	if got := fmt.Sprint(reachableIPv4(addrs)); got != "[192.168.64.5 10.0.0.2]" {
		t.Errorf("reachableIPv4 = %s", got)
	}
}
