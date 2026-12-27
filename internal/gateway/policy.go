package gateway

import (
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

// Egress is what the guest reaches beyond the gateway's own services.
type Egress string

const (
	// EgressNone: nothing; DNS answers only the gateway's own names.
	EgressNone Egress = "none"
	// EgressPublic: public addresses.
	EgressPublic Egress = "public"
	// EgressAll: whatever the host reaches, but the host itself.
	EgressAll Egress = "all"
)

// EgressNames lists the policies, the default first.
const EgressNames = "none, public, all"

// ParseEgress returns the policy named s, case-insensitively; "" is
// EgressNone.
func ParseEgress(s string) (Egress, error) {
	if s == "" {
		return EgressNone, nil
	}
	for _, e := range []Egress{EgressNone, EgressPublic, EgressAll} {
		if strings.EqualFold(s, string(e)) {
			return e, nil
		}
	}
	return "", fmt.Errorf("unknown egress %q (%s)", s, EgressNames)
}

const (
	etherTypeIPv4 = 0x0800
	etherTypeARP  = 0x0806

	protoTCP = 6
	protoUDP = 17

	hostAddrsTTL = 5 * time.Second
)

var (
	broadcast   = netip.AddrFrom4([4]byte{255, 255, 255, 255})
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8") // 0.0.0.0 reaches the host's loopback
	// sharedAddressSpace is carrier-grade NAT (RFC 6598), and where
	// Tailscale and similar overlays number their peers: not public.
	sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")
)

// policy decides which guest frames reach the gateway's stack. The stack's
// forwarders dial whatever address a frame is for, so a dropped frame is a
// connection never made.
type policy struct {
	gateway netip.Addr
	egress  Egress
	// proxy opens the gateway's port 80, where the proxies are served.
	proxy bool
	// interfaceAddrs lists the host's addresses; net.InterfaceAddrs if nil.
	interfaceAddrs func() ([]net.Addr, error)

	hostAddrs map[netip.Addr]struct{}
	refreshed time.Time
}

// allow reports whether frame, sent by the guest, may enter the stack. It
// returns the destination for logging when it does not.
func (p *policy) allow(frame []byte) (bool, netip.Addr) {
	if len(frame) < 14 {
		return false, netip.Addr{}
	}
	switch binary.BigEndian.Uint16(frame[12:14]) {
	case etherTypeARP:
		return true, netip.Addr{}
	case etherTypeIPv4:
		return p.allowIPv4(frame[14:])
	default:
		// The stack only speaks IPv4, so IPv6 never leaves anyway.
		return false, netip.Addr{}
	}
}

func (p *policy) allowIPv4(pkt []byte) (bool, netip.Addr) {
	if len(pkt) < 20 {
		return false, netip.Addr{}
	}
	dst := netip.AddrFrom4([4]byte(pkt[16:20]))
	if dst != p.gateway && dst != broadcast {
		return p.egress != EgressNone && !p.blocked(dst), dst
	}

	// Only the gateway's own DHCP, DNS and proxies: anything else for
	// these addresses would be dialed on the host's network.
	ihl := int(pkt[0]&0x0f) * 4
	firstFragment := binary.BigEndian.Uint16(pkt[6:8])&0x1fff == 0
	if ihl < 20 || len(pkt) < ihl+4 || !firstFragment {
		return false, dst
	}
	port := binary.BigEndian.Uint16(pkt[ihl+2 : ihl+4])
	switch pkt[9] {
	case protoUDP:
		return port == 67 || (port == 53 && dst == p.gateway), dst
	case protoTCP:
		return dst == p.gateway && (port == 53 || (p.proxy && port == 80)), dst
	}
	return false, dst
}

// blocked reports whether the guest must not reach ip. The host itself is
// never reachable: the gateway dials from the host, so a connection to one
// of its own addresses goes over loopback, past its firewall. Multicast and
// broadcast are not forwarded. EgressPublic adds private, link-local and
// shared (CGNAT, overlay VPN) networks.
func (p *policy) blocked(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsMulticast() || ip.IsUnspecified() || thisNetwork.Contains(ip) || ip == broadcast {
		return true
	}
	if p.egress == EgressPublic && (ip.IsPrivate() || ip.IsLinkLocalUnicast() || sharedAddressSpace.Contains(ip)) {
		return true
	}
	return p.isHostAddr(ip)
}

func (p *policy) isHostAddr(ip netip.Addr) bool {
	if time.Since(p.refreshed) > hostAddrsTTL {
		p.refreshHostAddrs()
	}
	_, ok := p.hostAddrs[ip]
	return ok
}

func (p *policy) refreshHostAddrs() {
	list := p.interfaceAddrs
	if list == nil {
		list = net.InterfaceAddrs
	}
	// Retried after hostAddrsTTL, not on every frame, if it fails.
	p.refreshed = time.Now()
	addrs, err := list()
	if err != nil {
		return // keep the last known set
	}
	p.hostAddrs = make(map[netip.Addr]struct{}, len(addrs))
	for _, a := range addrs {
		if pfx, err := netip.ParsePrefix(a.String()); err == nil {
			p.hostAddrs[pfx.Addr().Unmap()] = struct{}{}
		}
	}
}
