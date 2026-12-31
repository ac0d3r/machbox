// Package gateway runs a user-mode network (gvisor-tap-vsock) on the host for
// a VM attached through a file-handle network device. The guest gets DHCP,
// DNS, optional HTTP proxies and services, and what its egress policy allows.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"syscall"

	"github.com/containers/gvisor-tap-vsock/pkg/types"
	"github.com/containers/gvisor-tap-vsock/pkg/virtualnetwork"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

const (
	subnet     = "192.168.127.0/24"
	gatewayIP  = "192.168.127.1"
	gatewayMAC = "5a:94:ef:e4:0c:dd"
	mtu        = 1500

	// vz wants SO_RCVBUF at least twice SO_SNDBUF, ideally four times.
	sndBuf = 1 << 20
	rcvBuf = 4 << 20

	// maxRefusedLogged bounds the destinations logged (and remembered) when
	// the guest scans.
	maxRefusedLogged = 64
)

// Gateway relays frames between the VM and the network stack, dropping
// those the policy refuses and capturing all of them.
//
//	VM ── vm|guest ── relay ── relay|stack ── virtual network
type Gateway struct {
	vn    *virtualnetwork.VirtualNetwork
	vm    *os.File
	guest net.Conn
	relay net.Conn
	stack net.Conn
	pcap  *pcapWriter
	// servers are the proxies and HTTP services, one for each port.
	servers []*http.Server
	wg      sync.WaitGroup

	stopSwitch context.CancelFunc
	switchDone chan struct{}
}

// Options configures a gateway.
type Options struct {
	// Capture, if not empty, receives every frame the guest sends or
	// receives as pcap, refused ones included.
	Capture string
	// Egress is what the guest reaches beyond the gateway; "" is EgressNone.
	Egress Egress
	// Proxies are served on the gateway's port 80, each at http://Host.
	Proxies []*Proxy
	// Records are names the gateway's DNS answers itself, under any policy.
	Records []*Record
	// HTTP are served on their own ports of the gateway, which their names
	// resolve to unless Records has them.
	HTTP []*HTTPService
}

// Start creates the gateway.
func Start(opts Options) (_ *Gateway, err error) {
	// Not the named result, which an error return sets to nil.
	g := &Gateway{}
	defer func() {
		if err != nil {
			_ = g.Close()
		}
	}()

	if opts.Egress == "" {
		opts.Egress = EgressNone
	}
	if g.vn, err = virtualnetwork.New(&types.Configuration{
		MTU:               mtu,
		Subnet:            subnet,
		GatewayIP:         gatewayIP,
		GatewayMacAddress: gatewayMAC,
		Protocol:          types.VfkitProtocol,
		DNS:               dnsZones(opts),
	}); err != nil {
		return nil, fmt.Errorf("create virtual network: %w", err)
	}
	if opts.Capture != "" {
		if g.pcap, err = newPcapWriter(opts.Capture); err != nil {
			return nil, fmt.Errorf("create capture: %w", err)
		}
	}

	var guest, stack *os.File
	if g.vm, guest, err = socketpair(); err != nil {
		return nil, err
	}
	g.guest, err = fileConn(guest)
	if err != nil {
		return nil, err
	}
	relay, stack, err := socketpair()
	if err != nil {
		return nil, err
	}
	if g.relay, err = fileConn(relay); err != nil {
		_ = stack.Close()
		return nil, err
	}
	if g.stack, err = fileConn(stack); err != nil {
		return nil, err
	}

	p := &policy{gateway: netip.MustParseAddr(gatewayIP), egress: opts.Egress, ports: map[uint16]bool{}}
	for port, h := range routers(opts) {
		l, err := g.vn.Listen("tcp", net.JoinHostPort(gatewayIP, strconv.Itoa(int(port))))
		if err != nil {
			return nil, fmt.Errorf("listen on the gateway's port %d: %w", port, err)
		}
		p.ports[port] = true
		g.servers = append(g.servers, serveHTTP(l, h))
	}
	names := newResolver(opts.Records, opts.HTTP)
	ctx, cancel := context.WithCancel(context.Background())
	g.stopSwitch, g.switchDone = cancel, make(chan struct{})
	go func() {
		defer close(g.switchDone)
		// The switch logs its own read errors, so Close stops it through ctx.
		if err := g.vn.AcceptVfkit(ctx, g.stack); err != nil && !errors.Is(err, net.ErrClosed) {
			logrus.Warnf("network gateway: %v", err)
		}
	}()
	g.wg.Go(func() { g.forward(g.guest, g.relay, p, names) })
	g.wg.Go(func() { g.forward(g.relay, g.guest, nil, nil) })
	return g, nil
}

// dnsZones are the names the network's DNS server answers itself, besides the
// resolver's; the host's resolver answers the rest.
func dnsZones(opts Options) []types.Zone {
	var zones []types.Zone
	if len(opts.Proxies) > 0 {
		// Other .internal names fail, not reach the host's resolver.
		var records []types.Record
		for _, px := range opts.Proxies {
			records = append(records, types.Record{Name: px.dnsName(), IP: net.ParseIP(gatewayIP)})
		}
		zones = append(zones, types.Zone{Name: zone + ".", Records: records, Protected: true})
	}
	if opts.Egress == EgressNone {
		// Matches every other name, without records: no query reaches the
		// host's resolver, a way out (DNS tunnelling).
		zones = append(zones, types.Zone{Protected: true})
	}
	return zones
}

// forward copies frames from src to dst until src is closed. Frames from
// the guest go through p; refused ones are only captured. Queries that
// names answers go no further.
func (g *Gateway) forward(src, dst net.Conn, p *policy, names *resolver) {
	out, err := dst.(syscall.Conn).SyscallConn()
	if err != nil {
		logrus.Warnf("network gateway: %v", err)
		return
	}
	back, err := src.(syscall.Conn).SyscallConn()
	if err != nil {
		logrus.Warnf("network gateway: %v", err)
		return
	}
	refused := map[netip.Addr]struct{}{}
	buf := make([]byte, 1<<16)
	for {
		n, err := src.Read(buf)
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				logrus.Warnf("network gateway: %v", err)
			}
			return
		}
		frame := buf[:n]
		g.pcap.write(frame)
		if p != nil {
			if ok, dst := p.allow(frame); !ok {
				// Multicast and broadcast are the OS's own LAN chatter (mDNS, IGMP), not connections.
				_, seen := refused[dst]
				if !seen && dst.IsValid() && !dst.IsMulticast() && dst != broadcast && len(refused) < maxRefusedLogged {
					refused[dst] = struct{}{}
					if len(refused) < maxRefusedLogged {
						logrus.Infof("network gateway: refused guest traffic to %s", dst)
					} else {
						logrus.Infof("network gateway: refused guest traffic to %s; not logging further destinations", dst)
					}
				}
				continue
			}
			if reply := names.answer(frame); reply != nil {
				g.pcap.write(reply)
				send(back, reply)
				continue
			}
		}
		send(out, frame)
	}
}

// send writes frame to one end of a link. A full receiver drops the frame,
// like a busy link. Not net.Conn's Write: on Linux it waits for room, so a
// guest that stops reading would block the gateway, and Close with it.
func send(c syscall.RawConn, frame []byte) {
	_ = c.Write(func(fd uintptr) bool {
		_, _ = unix.Write(int(fd), frame) // #nosec G115 -- a file descriptor
		return true
	})
}

// VMFile returns the VM end of the link, for platform.Network.File. It stays
// open until Close.
func (g *Gateway) VMFile() *os.File { return g.vm }

// Close stops the gateway and flushes the capture. The VM must be stopped
// first.
func (g *Gateway) Close() error {
	if g.stopSwitch != nil {
		// The switch checks ctx only between reads: wake it with a frame for
		// the gateway whose EtherType (local experimental) its stack drops.
		g.stopSwitch()
		wake := make([]byte, 14)
		mac, _ := net.ParseMAC(gatewayMAC)
		copy(wake, mac)
		wake[6] = 0x02
		wake[12], wake[13] = 0x88, 0xb5
		if _, err := g.relay.Write(wake); err == nil {
			<-g.switchDone
		}
	}
	for _, srv := range g.servers {
		_ = srv.Close()
	}
	for _, c := range []net.Conn{g.guest, g.relay, g.stack} {
		if c != nil {
			_ = c.Close()
		}
	}
	if g.switchDone != nil {
		<-g.switchDone
	}
	g.wg.Wait()
	if g.vm != nil {
		_ = g.vm.Close()
	}
	err := g.pcap.Close()
	if g.vn != nil {
		err = errors.Join(err, g.vn.Close())
	}
	return err
}

func socketpair() (a, b *os.File, err error) {
	// macOS has no SOCK_CLOEXEC; hold ForkLock so no child inherits them.
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, fmt.Errorf("socketpair: %w", err)
	}
	for _, fd := range fds {
		_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_SNDBUF, sndBuf)
		_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, rcvBuf)
	}
	return os.NewFile(uintptr(fds[0]), "gateway"), os.NewFile(uintptr(fds[1]), "gateway"), nil
}

// fileConn wraps f as a net.Conn and closes f.
func fileConn(f *os.File) (net.Conn, error) {
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, fmt.Errorf("gateway socket: %w", err)
	}
	return c, nil
}
