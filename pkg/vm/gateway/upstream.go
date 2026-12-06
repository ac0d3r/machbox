package gateway

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// LocalUpstream reports whether u names the host or its networks by
// address (or as localhost): a proxy refuses it unless AllowLocal is set.
// Names that resolve there are refused when dialed.
func LocalUpstream(u *url.URL) bool {
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && (&policy{egress: EgressPublic}).blocked(ip)
}

// envProxy is the host's HTTP proxy for a request, if any.
var envProxy = http.ProxyFromEnvironment

// localGuard refuses the addresses egress public refuses: the host's own,
// its loopback, and private, link-local and shared networks.
type localGuard struct {
	mu sync.Mutex
	p  policy
	// proxyAddrs are the host's proxies: dialed as they are, since the
	// user set them.
	proxyAddrs map[string]bool
}

func newLocalGuard() *localGuard {
	return &localGuard{
		p:          policy{egress: EgressPublic},
		proxyAddrs: map[string]bool{},
	}
}

func (g *localGuard) local(ip netip.Addr) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.p.blocked(ip)
}

func localErr(ip netip.Addr) error {
	return fmt.Errorf("upstream address %s is on the host or its network, which needs --allow-local-proxy", ip)
}

// transport is http.DefaultTransport, dialing only public addresses but
// for the host's own proxy.
func (g *localGuard) transport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	plain := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	guarded := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: g.control}
	t.Proxy = g.proxy
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		g.mu.Lock()
		viaProxy := g.proxyAddrs[addr]
		g.mu.Unlock()
		if viaProxy {
			return plain.DialContext(ctx, network, addr)
		}
		return guarded.DialContext(ctx, network, addr)
	}
	return t
}

// control checks each address the dialer tries, after name resolution.
func (g *localGuard) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if g.local(ap.Addr()) {
		return localErr(ap.Addr())
	}
	return nil
}

// proxy returns the host's proxy for req. That proxy resolves and dials
// the upstream, so its addresses are checked here first; a name the host
// cannot resolve is refused. Best effort: the proxy resolves the name
// again, and may get another answer (DNS rebinding).
func (g *localGuard) proxy(req *http.Request) (*url.URL, error) {
	pu, err := envProxy(req)
	if err != nil || pu == nil {
		return pu, err
	}
	host := req.URL.Hostname()
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else if ips, err = net.DefaultResolver.LookupNetIP(req.Context(), "ip", host); err != nil {
		return nil, fmt.Errorf("resolve upstream %s on the host, to check it before its proxy dials it "+
			"(--allow-local-proxy skips the check): %w", host, err)
	}
	for _, ip := range ips {
		if g.local(ip) {
			return nil, localErr(ip)
		}
	}
	g.mu.Lock()
	g.proxyAddrs[proxyAddr(pu)] = true
	g.mu.Unlock()
	return pu, nil
}

// proxyAddr is the address http.Transport dials for proxy u.
func proxyAddr(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443", "socks5": "1080", "socks5h": "1080"}[u.Scheme]
	}
	return net.JoinHostPort(u.Hostname(), port)
}
