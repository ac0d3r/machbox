package gateway

import (
	"encoding/binary"
	"math/rand/v2"
	"net/netip"
	"strings"

	"github.com/miekg/dns"
	"github.com/sirupsen/logrus"
)

const (
	// RebindDomain is the zone of the names that rebind. It is reserved
	// (RFC 6761), so answering all of it hides no real name.
	RebindDomain = "test"

	// MaxRebindAnswers is how many addresses always fit in one 512-byte
	// reply, for RebindAll.
	MaxRebindAnswers = 15

	// maxRebindNames bounds the names whose next answer is kept: with a
	// wildcard, the guest makes them up.
	maxRebindNames = 4096
	// maxRebindLogged bounds the answers logged.
	maxRebindLogged = 64
)

// RebindMode is how a name goes through its answers.
type RebindMode string

const (
	// RebindSequence gives them in order, then keeps to the last.
	RebindSequence RebindMode = "sequence"
	// RebindRoundRobin gives them in order, over and over.
	RebindRoundRobin RebindMode = "round-robin"
	// RebindRandom gives any one of them.
	RebindRandom RebindMode = "random"
	// RebindAll gives all of them at once.
	RebindAll RebindMode = "all"
)

// Rebind is a name whose address changes from one query to the next, as in
// a DNS rebinding attack. It only changes what the name resolves to: the
// policy still checks where the guest's frames go.
type Rebind struct {
	// Host is a name in RebindDomain, in lower case, or *.<name> for every
	// name below that one, each going through the answers on its own. An exact name goes
	// before a wildcard, a longer wildcard before a shorter one.
	Host string
	// Answers are IPv4: 1 to MaxRebindAnswers.
	Answers []netip.Addr
	Mode    RebindMode
	// TTL is how long the guest may cache an answer, in seconds.
	TTL uint32
}

// rebinder answers the guest's queries for the names that rebind, in place
// of the network's DNS server, whose records are fixed. It is not safe for
// concurrent use. It sees only UDP; over TCP, which resolvers keep for
// answers too long for UDP, these names do not exist.
type rebinder struct {
	gateway netip.Addr
	// rebinds are by Host, fully qualified.
	rebinds map[string]*Rebind
	// names is where each name is, for the modes that go in order; a name
	// not in it starts at the first answer.
	names  map[string]rebindState
	logged int
}

// rebindState is where a name is in its answers.
type rebindState struct {
	// query is the last one, which got the answer at index last.
	query queryID
	last  int
	// next is the index of the answer to another query.
	next int
}

// queryID tells a query from another one: a resolver that had no reply in
// time sends the same again.
type queryID struct{ port, id uint16 }

func newRebinder(rebinds []*Rebind) *rebinder {
	r := &rebinder{gateway: netip.MustParseAddr(gatewayIP), rebinds: map[string]*Rebind{}, names: map[string]rebindState{}}
	for _, rb := range rebinds {
		r.rebinds[dns.Fqdn(rb.Host)] = rb
	}
	return r
}

// lookup returns the rebind for name, fully qualified and in lower case.
func (r *rebinder) lookup(name string) *Rebind {
	if rb := r.rebinds[name]; rb != nil {
		return rb
	}
	for {
		_, parent, ok := strings.Cut(name, ".")
		if !ok || parent == "" {
			return nil
		}
		if rb := r.rebinds["*."+parent]; rb != nil {
			return rb
		}
		name = parent
	}
}

// answer returns the frame that answers the guest's frame, or nil if it is
// not a query for a name that rebinds.
func (r *rebinder) answer(frame []byte) []byte {
	payload := dnsQuery(frame, r.gateway)
	if payload == nil {
		return nil
	}
	var q dns.Msg
	if err := q.Unpack(payload); err != nil || q.Response || q.Opcode != dns.OpcodeQuery || len(q.Question) != 1 {
		return nil
	}
	question := q.Question[0]
	name := strings.ToLower(question.Name)
	rb := r.lookup(name)
	if rb == nil || question.Qclass != dns.ClassINET {
		return nil
	}

	m := new(dns.Msg)
	m.SetReply(&q)
	m.RecursionAvailable = true
	m.Compress = true
	// The name exists, but has no records of another type (AAAA, HTTPS).
	if question.Qtype == dns.TypeA {
		ips := r.pick(rb, name, queryID{port: sourcePort(frame), id: q.Id})
		for _, ip := range ips {
			m.Answer = append(m.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: question.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: rb.TTL},
				A:   ip.AsSlice(),
			})
		}
		r.log(name, ips)
	}
	reply, err := m.Pack()
	if err != nil {
		return nil
	}
	return udpReply(frame, reply)
}

// pick returns the answers to a query for name, which rb matches, and moves
// name on to its next one; a query sent again gets the same answer. Past
// maxRebindNames, new names stay at the first.
func (r *rebinder) pick(rb *Rebind, name string, query queryID) []netip.Addr {
	switch rb.Mode {
	case RebindAll:
		return rb.Answers
	case RebindRandom:
		i := rand.IntN(len(rb.Answers)) // #nosec G404 -- nothing depends on its secrecy
		return rb.Answers[i : i+1]
	}
	st, known := r.names[name]
	if known && st.query == query {
		return rb.Answers[st.last : st.last+1]
	}
	i := st.next
	next := i + 1
	if next == len(rb.Answers) {
		next = i // RebindSequence keeps to the last
		if rb.Mode == RebindRoundRobin {
			next = 0
		}
	}
	if known || len(r.names) < maxRebindNames {
		r.names[name] = rebindState{query: query, last: i, next: next}
	}
	return rb.Answers[i : i+1]
}

func (r *rebinder) log(name string, ips []netip.Addr) {
	if r.logged >= maxRebindLogged {
		return
	}
	r.logged++
	more := ""
	if r.logged == maxRebindLogged {
		more = "; not logging further answers"
	}
	logrus.Infof("rebind: %s resolves to %v%s", clean(strings.TrimSuffix(name, ".")), ips, more)
}

// dnsQuery returns the payload of a UDP packet for server's port 53 in an
// Ethernet frame, or nil.
func dnsQuery(frame []byte, server netip.Addr) []byte {
	if len(frame) < 14+20 || binary.BigEndian.Uint16(frame[12:14]) != etherTypeIPv4 {
		return nil
	}
	pkt := frame[14:]
	// Without the padding of a short frame.
	if total := int(binary.BigEndian.Uint16(pkt[2:4])); total >= 20 && total < len(pkt) {
		pkt = pkt[:total]
	}
	ihl := int(pkt[0]&0x0f) * 4
	if ihl < 20 || len(pkt) < ihl+8 || pkt[9] != protoUDP || netip.AddrFrom4([4]byte(pkt[16:20])) != server ||
		binary.BigEndian.Uint16(pkt[ihl+2:ihl+4]) != 53 {
		return nil
	}
	return pkt[ihl+8:]
}

// sourcePort is the source port of a frame for which dnsQuery returned a
// payload.
func sourcePort(frame []byte) uint16 {
	pkt := frame[14:]
	return binary.BigEndian.Uint16(pkt[int(pkt[0]&0x0f)*4:])
}

// udpReply returns the frame that carries payload back to the sender of
// frame, for which dnsQuery returned one.
func udpReply(frame, payload []byte) []byte {
	const ipLen, udpLen = 20, 8
	src := frame[14:]
	ports := src[int(src[0]&0x0f)*4:]

	out := make([]byte, 14+ipLen+udpLen, 14+ipLen+udpLen+len(payload))
	copy(out[0:6], frame[6:12])
	copy(out[6:12], frame[0:6])
	binary.BigEndian.PutUint16(out[12:], etherTypeIPv4)

	ip := out[14:]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:], uint16(ipLen+udpLen+len(payload))) // #nosec G115 -- at most 512 bytes of payload
	ip[6] = 0x40                                                          // don't fragment
	ip[8] = 64
	ip[9] = protoUDP
	copy(ip[12:16], src[16:20])
	copy(ip[16:20], src[12:16])
	binary.BigEndian.PutUint16(ip[10:], ipChecksum(ip[:ipLen]))

	udp := ip[ipLen:]
	copy(udp[0:2], ports[2:4])
	copy(udp[2:4], ports[0:2])
	binary.BigEndian.PutUint16(udp[4:], uint16(udpLen+len(payload))) // #nosec G115 -- as above
	// The checksum stays 0, for none: optional over IPv4.
	return append(out, payload...)
}

// ipChecksum is the checksum of an IPv4 header whose own is still 0.
func ipChecksum(h []byte) uint16 {
	var sum uint32
	for i := 0; i < len(h); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(h[i:]))
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum) // #nosec G115 -- folded to 16 bits
}
