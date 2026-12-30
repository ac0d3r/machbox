package gateway

import (
	"context"
	"errors"
	"net"
	"net/url"
	"sync"
	"testing"

	"github.com/containers/gvisor-tap-vsock/pkg/services/dns"
	mdns "github.com/miekg/dns"
)

// upstream records the names the gateway's DNS asks the host about.
type upstream struct {
	mu    sync.Mutex
	asked []string
}

func (u *upstream) ask(name string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.asked = append(u.asked, name)
	return errors.New("no such host")
}

func (u *upstream) LookupIPAddr(_ context.Context, h string) ([]net.IPAddr, error) {
	return nil, u.ask(h)
}
func (u *upstream) LookupCNAME(_ context.Context, h string) (string, error) { return "", u.ask(h) }
func (u *upstream) LookupMX(_ context.Context, n string) ([]*net.MX, error) { return nil, u.ask(n) }
func (u *upstream) LookupNS(_ context.Context, n string) ([]*net.NS, error) { return nil, u.ask(n) }
func (u *upstream) LookupSRV(_ context.Context, _, _, n string) (string, []*net.SRV, error) {
	return "", nil, u.ask(n)
}
func (u *upstream) LookupTXT(_ context.Context, n string) ([]string, error) { return nil, u.ask(n) }

func TestDNSZones(t *testing.T) {
	up := &url.URL{Scheme: "https", Host: "api.example.com"}
	proxy := []*Proxy{{Host: ProxyDomain, Upstream: up}, {Host: "vt." + ProxyDomain, Upstream: up}}
	tests := []struct {
		name     string
		opts     Options
		qtype    uint16
		query    string
		answer   string // the A record, if any
		upstream bool   // asked the host
	}{
		{"none: proxy name", Options{Egress: EgressNone, Proxies: proxy}, mdns.TypeA, "machbox.internal.", gatewayIP, false},
		{"none: named proxy", Options{Egress: EgressNone, Proxies: proxy}, mdns.TypeA, "vt.machbox.internal.", gatewayIP, false},
		{"none: other proxy name", Options{Egress: EgressNone, Proxies: proxy}, mdns.TypeA, "gh.machbox.internal.", "", false},
		{"none: other name", Options{Egress: EgressNone, Proxies: proxy}, mdns.TypeA, "example.com.", "", false},
		{"none: other internal", Options{Egress: EgressNone, Proxies: proxy}, mdns.TypeA, "db.internal.", "", false},
		{"none: txt", Options{Egress: EgressNone}, mdns.TypeTXT, "c2.example.com.", "", false},
		{"none: aaaa", Options{Egress: EgressNone}, mdns.TypeAAAA, "c2.example.com.", "", false},
		{"public: a", Options{Egress: EgressPublic}, mdns.TypeA, "example.com.", "", true},
		{"all: proxy name", Options{Egress: EgressAll, Proxies: proxy}, mdns.TypeA, "machbox.internal.", gatewayIP, false},
		{"all: other internal", Options{Egress: EgressAll, Proxies: proxy}, mdns.TypeA, "db.internal.", "", false},
		{"public: other test name", Options{Egress: EgressPublic, Rebinds: []*Rebind{{Host: "a.test"}}}, mdns.TypeA, "b.test.", "", false},
		{"all: other name", Options{Egress: EgressAll, Proxies: proxy}, mdns.TypeA, "example.com.", "", true},
	}
	for _, tt := range tests {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		up := &upstream{}
		srv, _ := dns.NewWithUpstreamResolver(pc, nil, dnsZones(tt.opts), up)
		go func() { _ = srv.Serve() }()

		m := new(mdns.Msg)
		m.SetQuestion(tt.query, tt.qtype)
		r, _, err := new(mdns.Client).Exchange(m, pc.LocalAddr().String())
		_ = pc.Close()
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		var got string
		for _, rr := range r.Answer {
			if a, ok := rr.(*mdns.A); ok {
				got = a.A.String()
			}
		}
		if got != tt.answer {
			t.Errorf("%s: answer %q, want %q", tt.name, got, tt.answer)
		}
		if asked := len(up.asked) > 0; asked != tt.upstream {
			t.Errorf("%s: asked the host %v (%v), want %v", tt.name, asked, up.asked, tt.upstream)
		}
	}
}
