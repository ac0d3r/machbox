package gateway

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	mdns "github.com/miekg/dns"
	"golang.org/x/sys/unix"
)

var lastID uint16

// dnsFrame is a guest's query for name, padded as short frames are.
func dnsFrame(t *testing.T, dst, name string, qtype uint16) []byte {
	t.Helper()
	m := new(mdns.Msg)
	m.SetQuestion(name, qtype)
	lastID++ // a query's own: the same one again is a retransmission
	m.Id = lastID
	q, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	f := make([]byte, 14+20+8, 14+20+8+len(q)+18)
	copy(f, []byte{0x5a, 0x94, 0xef, 0xe4, 0x0c, 0xdd, 0x52, 0x54, 0, 1, 2, 3, 0x08, 0x00})
	ip := f[14:]
	ip[0], ip[8], ip[9] = 0x45, 64, protoUDP
	binary.BigEndian.PutUint16(ip[2:], uint16(28+len(q)))
	copy(ip[12:], netip.MustParseAddr("192.168.127.2").AsSlice())
	copy(ip[16:], netip.MustParseAddr(dst).AsSlice())
	binary.BigEndian.PutUint16(ip[10:], ipChecksum(ip[:20]))
	udp := ip[20:]
	binary.BigEndian.PutUint16(udp, 40000)
	binary.BigEndian.PutUint16(udp[2:], 53)
	binary.BigEndian.PutUint16(udp[4:], uint16(8+len(q))) // no checksum
	return append(append(f, q...), make([]byte, 18)...)
}

func addrs(ips ...string) []netip.Addr {
	var out []netip.Addr
	for _, ip := range ips {
		out = append(out, netip.MustParseAddr(ip))
	}
	return out
}

func TestResolverAnswer(t *testing.T) {
	r := newResolver([]*Record{{Host: "a.test", Answers: addrs("192.0.2.1")}}, nil)
	for name, f := range map[string][]byte{
		"other name":   dnsFrame(t, gatewayIP, "b.test.", mdns.TypeA),
		"other server": dnsFrame(t, "1.1.1.1", "a.test.", mdns.TypeA),
		"tcp":          ipv4Frame(protoTCP, gatewayIP, 53),
		"empty":        nil,
	} {
		if got := r.answer(f); got != nil {
			t.Errorf("%s: answered", name)
		}
	}
	// The guest sends what it likes: no part of a query may panic, nor any
	// byte of it changed.
	f := dnsFrame(t, gatewayIP, "a.test.", mdns.TypeA)
	for i := range f {
		r.answer(f[:i])
		for _, b := range []byte{0x00, 0x4f, 0xff} {
			bad := slices.Clone(f)
			bad[i] = b
			r.answer(bad)
		}
	}
}

// A resolver without a reply in time sends its query again: that uses up no
// answer. The same ID from another port is another query.
func TestResolverRetransmit(t *testing.T) {
	r := newResolver([]*Record{{Host: "a.test", Answers: addrs("192.0.2.1", "192.0.2.2", "192.0.2.3"), Rebind: RebindRoundRobin}}, nil)
	first, second := dnsFrame(t, gatewayIP, "a.test.", mdns.TypeA), dnsFrame(t, gatewayIP, "a.test.", mdns.TypeA)
	otherPort := slices.Clone(second)
	otherPort[14+20]++
	for i, tt := range []struct {
		frame []byte
		want  string
	}{
		{first, "192.0.2.1"}, {first, "192.0.2.1"}, {first, "192.0.2.1"},
		{second, "192.0.2.2"}, {second, "192.0.2.2"},
		{otherPort, "192.0.2.3"},
		{first, "192.0.2.1"},
	} {
		if got := addresses(unpackReply(t, r.answer(tt.frame))); got != tt.want {
			t.Errorf("query %d = %s, want %s", i+1, got, tt.want)
		}
	}
}

func TestResolverBounds(t *testing.T) {
	rec := &Record{Host: "*.test", Answers: addrs("192.0.2.1", "192.0.2.2")}
	r := newResolver([]*Record{rec}, nil)
	for i := range maxNames + 10 {
		r.pick(rec, fmt.Sprintf("n%d.test.", i), queryID{})
	}
	if n := len(r.names); n != maxNames {
		t.Errorf("%d names kept, want %d", n, maxNames)
	}
	for name, want := range map[string]netip.Addr{"n0.test.": rec.Answers[1], "new.test.": rec.Answers[0]} {
		r.pick(rec, name, queryID{id: 1})
		if got := r.pick(rec, name, queryID{id: 2})[0]; got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}

	// The longest name with the most answers still fits in a UDP reply.
	name := strings.Repeat("a.", 124) + "test."
	r = newResolver([]*Record{{Host: "*.test", Answers: slices.Repeat(addrs("192.0.2.1"), MaxAnswers), Rebind: RebindAll}}, nil)
	if n := len(r.answer(dnsFrame(t, gatewayIP, name, mdns.TypeA))) - 42; n <= 0 || n > mdns.MinMsgSize {
		t.Errorf("longest reply has %d bytes", n)
	}
}

// guestResolver plays the guest at fd, the VM's end of the link: it answers
// the stack's ARP requests as they come, and returns a DNS client. It stops
// when the test ends.
func guestResolver(t *testing.T, fd int) func(name string, qtype uint16) *mdns.Msg {
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Usec: 50000}); err != nil {
		t.Fatal(err)
	}
	arp := []byte{
		0x5a, 0x94, 0xef, 0xe4, 0x0c, 0xdd, 0x52, 0x54, 0, 1, 2, 3, 0x08, 0x06,
		0, 1, 8, 0, 6, 4, 0, 2, // reply, IPv4 over Ethernet
		0x52, 0x54, 0, 1, 2, 3, 192, 168, 127, 2,
		0x5a, 0x94, 0xef, 0xe4, 0x0c, 0xdd, 192, 168, 127, 1,
	}
	answers := make(chan *mdns.Msg, 16)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		buf := make([]byte, 1<<16)
		for {
			select {
			case <-stop:
				return
			default:
			}
			n, err := unix.Read(fd, buf)
			switch {
			case err != nil: // nothing yet
			case n >= 14 && buf[12] == 0x08 && buf[13] == 0x06:
				_, _ = unix.Write(fd, arp)
			case n > 42 && buf[12] == 0x08 && buf[13] == 0 && buf[14+9] == protoUDP:
				m := new(mdns.Msg)
				if m.Unpack(buf[42:n]) == nil {
					answers <- m
				}
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-stopped })

	return func(name string, qtype uint16) *mdns.Msg {
		t.Helper()
		if _, err := unix.Write(fd, dnsFrame(t, gatewayIP, name, qtype)); err != nil {
			t.Fatal(err)
		}
		select {
		case m := <-answers:
			return m
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no answer", name)
			return nil
		}
	}
}

// unpackReply returns the DNS message in a frame from resolver.answer.
func unpackReply(t *testing.T, frame []byte) *mdns.Msg {
	t.Helper()
	m := new(mdns.Msg)
	if err := m.Unpack(frame[42:]); err != nil {
		t.Fatal(err)
	}
	return m
}

// addresses are the A records in m, or its error.
func addresses(m *mdns.Msg) string {
	if m.Rcode != mdns.RcodeSuccess {
		return mdns.RcodeToString[m.Rcode]
	}
	var ips []string
	for _, rr := range m.Answer {
		ips = append(ips, rr.(*mdns.A).A.String())
	}
	return strings.Join(ips, "+")
}

func TestRebindModes(t *testing.T) {
	const a, b, c = "203.0.113.10", "127.0.0.1", "192.168.1.1"
	r := newResolver([]*Record{
		{Host: "seq.test", Answers: addrs(a, a, b), Rebind: RebindSequence},
		{Host: "rr.test", Answers: addrs(a, b, c), Rebind: RebindRoundRobin, TTL: 7},
		{Host: "rr1.test", Answers: addrs(a), Rebind: RebindRoundRobin},
		{Host: "rand.test", Answers: addrs(a, b), Rebind: RebindRandom},
		{Host: "all.test", Answers: addrs(a, b), Rebind: RebindAll},
		{Host: "*.w.test", Answers: addrs(a, b), Rebind: RebindSequence},
		{Host: "exact.w.test", Answers: addrs("192.0.2.1"), Rebind: RebindSequence},
		{Host: "*.deep.w.test", Answers: addrs("192.0.2.2"), Rebind: RebindSequence},
		{Host: "a.evil.com", Answers: addrs(b)},
	}, []*HTTPService{{Host: "www.evil.com"}, {Host: "*.x.evil.com"}, {Host: "a.evil.com"}, {Host: "one.w.test"}})
	// query returns nil for a name left to the network's DNS server.
	query := func(name string, qtype uint16) *mdns.Msg {
		t.Helper()
		f := r.answer(dnsFrame(t, gatewayIP, name, qtype))
		if f == nil {
			return nil
		}
		return unpackReply(t, f)
	}

	// Another type has no records, and uses up no answer.
	if m := query("seq.test.", mdns.TypeAAAA); m == nil || len(m.Answer) != 0 || m.Rcode != mdns.RcodeSuccess {
		t.Errorf("aaaa: %v", m)
	}
	for _, tt := range []struct {
		name string
		want []string
	}{
		{"Seq.test.", []string{a, a}},
		{"seq.test.", []string{b, b, b}}, // the same name
		{"rr.test.", []string{a, b, c, a, b, c, a}},
		{"rr1.test.", []string{a, a, a}},
		{"all.test.", []string{a + "+" + b, a + "+" + b}},
		{"x1.w.test.", []string{a, b, b}},
		{"x2.w.test.", []string{a, b}}, // on its own
		{"y.x1.w.test.", []string{a, b}},
		{"exact.w.test.", []string{"192.0.2.1"}},
		{"x.deep.w.test.", []string{"192.0.2.2"}},
		{"w.test.", []string{""}},
		{"other.test.", []string{""}},
		// The HTTP services' names, unless a record has them.
		{"WWW.evil.com.", []string{gatewayIP, gatewayIP}},
		{"b.a.x.evil.com.", []string{gatewayIP}},
		{"a.evil.com.", []string{b, b}},
		{"one.w.test.", []string{a, b}},
		{"evil.com.", []string{""}},
		{"x.evil.com.", []string{""}},
	} {
		for i, want := range tt.want {
			got := ""
			if m := query(tt.name, mdns.TypeA); m != nil {
				got = addresses(m)
			}
			if got != want {
				t.Errorf("%s query %d = %q, want %q", tt.name, i+1, got, want)
			}
		}
	}
	seen := map[string]bool{}
	for range 64 {
		seen[addresses(query("rand.test.", mdns.TypeA))] = true
	}
	if len(seen) != 2 || !seen[a] || !seen[b] {
		t.Errorf("random answers: %v", seen)
	}
	for _, name := range []string{"rand.test.", "all.test."} {
		if _, ok := r.names[name]; ok {
			t.Errorf("%s is kept, which its mode does not need", name)
		}
	}
	if ttl := query("rr.test.", mdns.TypeA).Answer[0].Header().Ttl; ttl != 7 {
		t.Errorf("ttl = %d, want 7", ttl)
	}
}

// The guest's side of a whole gateway. Few queries: under -race its network
// stack keeps the CPU busy, and each can take a second.
func TestRebind(t *testing.T) {
	g, err := Start(Options{Records: []*Record{{Host: "a.test", Answers: addrs("203.0.113.10", "127.0.0.1")}}})
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last first: the guest stops, then the gateway.
	t.Cleanup(func() {
		if err := g.Close(); err != nil {
			t.Errorf("Close = %v", err)
		}
	})
	query := guestResolver(t, int(g.VMFile().Fd()))
	for _, tt := range []struct{ name, want string }{
		{"a.test.", "203.0.113.10"},
		{"a.test.", "127.0.0.1"},
		{"other.test.", "NXDOMAIN"},
	} {
		if got := addresses(query(tt.name, mdns.TypeA)); got != tt.want {
			t.Errorf("%s = %s, want %s", tt.name, got, tt.want)
		}
	}
}
