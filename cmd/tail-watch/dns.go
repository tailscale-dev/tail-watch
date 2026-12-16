package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"tailscale.com/net/tsaddr"
	"tailscale.com/util/dnsname"
)

const (
	dnsPort        = 53
	dnsPacketSize  = 1 << 16
	dnsTypeParts   = 2
	dnsExpectParts = 3
	dnsLabelMax    = 63
)

// dnsCheck is a dns:<name>[|<type>[|<expect>]] check. The resolver is the
// target address. port is the resolver port; zero means 53. Tests set it.
// The check syntax has no port.
type dnsCheck struct {
	raw     string
	name    string
	fqdn    string
	qtype   dnsmessage.Type
	typeRaw string
	expect  netip.Addr
	port    int
}

// parseDNSCheck parses the part of dns:<name>[|<type>[|<expect>]] after
// the prefix. The name is a DNS name, the type is A or AAAA, and the
// expected address is optional.
func parseDNSCheck(rest string) (check, error) {
	parts := strings.Split(rest, "|")
	if len(parts) > dnsExpectParts {
		return nil, fmt.Errorf(
			"invalid DNS check %q: want at most a name, a type and an expected address",
			"dns:"+rest,
		)
	}
	name := parts[0]
	if name == "" || name == "." {
		return nil, fmt.Errorf("invalid DNS name %q", name)
	}
	fqdn, err := dnsname.ToFQDN(name)
	if err != nil {
		return nil, fmt.Errorf("invalid DNS name %q: %w", name, err)
	}
	// ToFQDN measures a label only when a dot follows it, and it drops a
	// leading dot. Reject both, or a long final label loads and every probe
	// fails while packing the question.
	if err = validateDNSName(name); err != nil {
		return nil, fmt.Errorf("invalid DNS name %q: %w", name, err)
	}
	qtype := dnsmessage.TypeA
	typeRaw := ""
	if len(parts) >= dnsTypeParts {
		typeRaw = parts[1]
		qtype, err = parseDNSType(typeRaw)
		if err != nil {
			return nil, err
		}
	}
	var expect netip.Addr
	if len(parts) == dnsExpectParts {
		expect, err = parseDNSExpect(parts[2], qtype)
		if err != nil {
			return nil, err
		}
	}
	return dnsCheck{
		raw: "dns:" + rest, name: name, fqdn: fqdn.WithTrailingDot(),
		qtype: qtype, typeRaw: typeRaw, expect: expect, port: 0,
	}, nil
}

func validateDNSName(name string) error {
	if strings.HasPrefix(name, ".") {
		return errors.New("leading dot")
	}
	body := strings.TrimSuffix(name, ".")
	if body == "" {
		return errors.New("empty label")
	}
	for label := range strings.SplitSeq(body, ".") {
		switch {
		case label == "":
			return errors.New("empty label")
		case len(label) > dnsLabelMax:
			return fmt.Errorf("label longer than %d bytes", dnsLabelMax)
		}
	}
	return nil
}

func parseDNSType(raw string) (dnsmessage.Type, error) {
	switch strings.ToUpper(raw) {
	case "A":
		return dnsmessage.TypeA, nil
	case "AAAA":
		return dnsmessage.TypeAAAA, nil
	default:
		return 0, fmt.Errorf("invalid DNS record type %q: must be A or AAAA", raw)
	}
}

func parseDNSExpect(raw string, qtype dnsmessage.Type) (netip.Addr, error) {
	ip, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("invalid DNS expected address %q", raw)
	}
	if ip.Zone() != "" {
		return netip.Addr{}, fmt.Errorf("invalid DNS expected address %q: must not have a zone", raw)
	}
	// Reject a mapped address before Unmap, which would make it look like IPv4.
	mapped := ip.Is4In6()
	ip = ip.Unmap()
	switch {
	case qtype == dnsmessage.TypeA && (mapped || !ip.Is4()):
		return netip.Addr{}, fmt.Errorf(
			"invalid DNS expected address %q: must be an IPv4 address for an A record", raw,
		)
	case qtype == dnsmessage.TypeAAAA && !ip.Is6():
		return netip.Addr{}, fmt.Errorf(
			"invalid DNS expected address %q: must be an IPv6 address for an AAAA record", raw,
		)
	}
	return ip, nil
}

func (c dnsCheck) String() string { return c.raw }
func (c dnsCheck) Kind() string   { return checkDNS }

func (c dnsCheck) typeName() string {
	if c.typeRaw == "" {
		return "A"
	}
	return strings.ToUpper(c.typeRaw)
}

func (c dnsCheck) displayName() string {
	return strings.TrimSuffix(c.name, ".")
}

func (c dnsCheck) resolverPort() string {
	port := c.port
	if port == 0 {
		port = dnsPort
	}
	return strconv.Itoa(port)
}

// identity is the probe key: lower-case name, upper-case type, canonical
// expected address (empty when unset).
func (c dnsCheck) identity() string {
	expect := ""
	if c.expect.IsValid() {
		expect = c.expect.String()
	}
	name := strings.ToLower(strings.TrimSuffix(c.fqdn, "."))
	return fmt.Sprintf("dns:%s|%s|%s", name, c.typeName(), expect)
}

func (c dnsCheck) Run(ctx context.Context, env netEnv, t *Target) (Result, error) {
	res := Result{Target: t, Check: c.String(), Kind: c.Kind(),
		Start:      time.Time{},
		Generation: 0,
		Latency:    0,
		Err:        nil,
		Ping:       nil,
	}
	start := time.Now()
	msg, err := c.exchange(ctx, env, t)
	res.Latency = time.Since(start)
	if err == nil {
		err = c.checkAnswers(msg)
	}
	if err != nil && !isDNSAnswer(err) {
		err = classifyProbeErr(err, false)
	}
	res.Err = err
	return res, err
}

func (c dnsCheck) exchange(ctx context.Context, env netEnv, t *Target) (*dnsmessage.Message, error) {
	q, err := c.buildQuery()
	if err != nil {
		return nil, err
	}
	reply, err := c.roundTrip(ctx, env, t, "udp", q)
	if err != nil || !reply.truncated {
		return reply.msg, err
	}
	reply, err = c.roundTrip(ctx, env, t, "tcp", q)
	if err != nil {
		return nil, err
	}
	return reply.msg, nil
}

type dnsQuery struct {
	packed []byte
	id     uint16
	q      dnsmessage.Question
}

func (c dnsCheck) buildQuery() (dnsQuery, error) {
	wire, err := dnsmessage.NewName(c.fqdn)
	if err != nil {
		return dnsQuery{}, fmt.Errorf("invalid DNS name %q: %w", c.displayName(), err)
	}
	id, qerr := dnsQueryID()
	if qerr != nil {
		return dnsQuery{}, qerr
	}
	q := dnsmessage.Question{Name: wire, Type: c.qtype, Class: dnsmessage.ClassINET}
	var msg dnsmessage.Message
	msg.Header.ID = id
	msg.Header.RecursionDesired = true
	msg.Questions = []dnsmessage.Question{q}
	packed, err := msg.Pack()
	if err != nil {
		return dnsQuery{}, err
	}
	return dnsQuery{packed: packed, id: id, q: q}, nil
}

func dnsQueryID() (uint16, error) {
	var buf [2]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint16(buf[:]), nil
}

type dnsReply struct {
	msg       *dnsmessage.Message
	truncated bool
}

func (c dnsCheck) roundTrip(
	ctx context.Context, env netEnv, t *Target, network string, q dnsQuery,
) (dnsReply, error) {
	conn, err := env.Dial(ctx, network, net.JoinHostPort(t.Addr, c.resolverPort()))
	if err != nil {
		return dnsReply{}, err
	}
	defer closeDNSConn(ctx, conn)
	if derr := applyDNSDeadline(ctx, conn); derr != nil {
		return dnsReply{}, derr
	}
	if werr := writeDNSMessage(conn, q.packed, network == "tcp"); werr != nil {
		return dnsReply{}, werr
	}
	return readMatchingDNS(conn, network == "tcp", q, t.Addr, c.displayName(), c.typeName())
}

func applyDNSDeadline(ctx context.Context, conn net.Conn) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil
	}
	return conn.SetDeadline(deadline)
}

func writeDNSMessage(conn net.Conn, packed []byte, tcp bool) error {
	if tcp {
		if len(packed) > math.MaxUint16 {
			return fmt.Errorf("DNS query is %d bytes", len(packed))
		}
		var prefix [2]byte
		binary.BigEndian.PutUint16(prefix[:], uint16(len(packed))) //nolint:gosec // bounded above
		if err := writeAll(conn, prefix[:]); err != nil {
			return err
		}
	}
	return writeAll(conn, packed)
}

func writeAll(conn net.Conn, b []byte) error {
	for len(b) > 0 {
		n, err := conn.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func readMatchingDNS(
	conn net.Conn, tcp bool, q dnsQuery, addr, name, qtype string,
) (dnsReply, error) {
	buf := make([]byte, dnsPacketSize)
	for {
		pkt, err := readDNSPacket(conn, tcp, buf)
		if err != nil {
			return dnsReply{}, err
		}
		parsed := matchDNSPacket(pkt, q.id, q.q, addr, name, qtype, tcp)
		if parsed.bad != nil {
			return dnsReply{}, parsed.bad
		}
		if parsed.truncated && !tcp {
			return dnsReply{msg: nil, truncated: true}, nil
		}
		if parsed.msg != nil {
			return dnsReply{msg: parsed.msg, truncated: false}, nil
		}
	}
}

func readDNSPacket(conn net.Conn, tcp bool, buf []byte) ([]byte, error) {
	if tcp {
		return readTCPFrame(conn)
	}
	n, err := conn.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func readTCPFrame(conn net.Conn) ([]byte, error) {
	var prefix [2]byte
	if _, err := io.ReadFull(conn, prefix[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(prefix[:]))
	if n == 0 {
		return nil, errors.New("empty DNS response")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(conn, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// dnsParsed is one datagram. A zero value is a packet to ignore. bad is set
// when the packet is the query's response but its body cannot be parsed.
type dnsParsed struct {
	msg       *dnsmessage.Message
	truncated bool
	bad       error
}

func matchDNSPacket(
	buf []byte, id uint16, want dnsmessage.Question, addr, name, qtype string, tcp bool,
) dnsParsed {
	var p dnsmessage.Parser
	hdr, err := p.Start(buf)
	if err != nil || hdr.ID != id || !hdr.Response {
		return dnsParsed{}
	}
	if !acceptDNSQuestion(&p, hdr.RCode, want) {
		return dnsParsed{}
	}
	if hdr.Truncated && !tcp {
		return dnsParsed{msg: nil, truncated: true, bad: nil}
	}
	var msg dnsmessage.Message
	if uerr := msg.Unpack(buf); uerr != nil {
		return dnsParsed{msg: nil, truncated: false, bad: badDNS(addr, name, qtype, uerr)}
	}
	return dnsParsed{msg: &msg, truncated: hdr.Truncated, bad: nil}
}

// acceptDNSQuestion reports whether the reply's question section is want.
// A reply with no questions is accepted only when its rcode is not NOERROR,
// so a spoofed empty success cannot pass the check.
func acceptDNSQuestion(p *dnsmessage.Parser, rcode dnsmessage.RCode, want dnsmessage.Question) bool {
	q, err := p.Question()
	if errors.Is(err, dnsmessage.ErrSectionDone) {
		return rcode != dnsmessage.RCodeSuccess
	}
	return err == nil && sameDNSQuestion(q, want)
}

func sameDNSQuestion(a, b dnsmessage.Question) bool {
	return a.Type == b.Type && a.Class == b.Class &&
		strings.EqualFold(a.Name.String(), b.Name.String())
}

func (c dnsCheck) checkAnswers(msg *dnsmessage.Message) error {
	if msg == nil {
		return errors.New("empty DNS response")
	}
	if msg.RCode != dnsmessage.RCodeSuccess {
		return &dnsAnswerError{msg: fmt.Sprintf(
			"DNS %s for %s (%s)", dnsRCodeName(msg.RCode), c.displayName(), c.typeName(),
		)}
	}
	found := dnsAddrs(msg.Answers, c.qtype)
	if len(found) == 0 {
		return &dnsAnswerError{msg: fmt.Sprintf(
			"DNS no %s record for %s", c.typeName(), c.displayName(),
		)}
	}
	if !c.expect.IsValid() {
		return nil
	}
	return c.matchExpect(found)
}

func (c dnsCheck) matchExpect(found []netip.Addr) error {
	want := c.expect.Unmap()
	shown := make([]string, len(found))
	for i, ip := range found {
		ip = ip.Unmap()
		shown[i] = ip.String()
		if ip == want {
			return nil
		}
	}
	return &dnsAnswerError{msg: fmt.Sprintf(
		"DNS %s for %s is %s; want %s",
		c.typeName(), c.displayName(), strings.Join(shown, ", "), want.String(),
	)}
}

func dnsAddrs(answers []dnsmessage.Resource, qtype dnsmessage.Type) []netip.Addr {
	var out []netip.Addr
	for _, r := range answers {
		ip, ok := dnsRecordAddr(r, qtype)
		if ok {
			out = append(out, ip)
		}
	}
	return out
}

func dnsRecordAddr(r dnsmessage.Resource, qtype dnsmessage.Type) (netip.Addr, bool) {
	if r.Header.Type != qtype {
		return netip.Addr{}, false
	}
	if a, ok := r.Body.(*dnsmessage.AResource); ok && qtype == dnsmessage.TypeA {
		return netip.AddrFrom4(a.A), true
	}
	if a, ok := r.Body.(*dnsmessage.AAAAResource); ok && qtype == dnsmessage.TypeAAAA {
		return netip.AddrFrom16(a.AAAA), true
	}
	return netip.Addr{}, false
}

func dnsRCodeName(code dnsmessage.RCode) string {
	switch code {
	case dnsmessage.RCodeSuccess:
		return "NOERROR"
	case dnsmessage.RCodeFormatError:
		return "FORMERR"
	case dnsmessage.RCodeServerFailure:
		return "SERVFAIL"
	case dnsmessage.RCodeNameError:
		return "NXDOMAIN"
	case dnsmessage.RCodeNotImplemented:
		return "NOTIMP"
	case dnsmessage.RCodeRefused:
		return "REFUSED"
	default:
		return fmt.Sprintf("RCODE %d", code)
	}
}

// dnsAnswerError is a response from the resolver that is not the answer the
// check wanted. A dial, write or read failure is not this type, so
// classification can tell an answer from a dead resolver.
type dnsAnswerError struct {
	msg string
}

func (e *dnsAnswerError) Error() string { return e.msg }

func isDNSAnswer(err error) bool {
	_, ok := errors.AsType[*dnsAnswerError](err)
	return ok
}

func badDNS(addr, name, qtype string, err error) error {
	return &dnsAnswerError{msg: fmt.Sprintf(
		"DNS bad response from %s for %s (%s): %s", addr, name, qtype, err.Error(),
	)}
}

func closeDNSConn(ctx context.Context, conn net.Conn) {
	if cerr := conn.Close(); cerr != nil {
		//nolint:sloglint // Checks use the CLI-configured process logger.
		slog.DebugContext(ctx, "close dns", "err", cerr)
	}
}

// isTailscaleResolver reports whether addr is tailscaled's resolver,
// 100.100.100.100 or fd7a:115c:a1e0::53.
func isTailscaleResolver(addr string) bool {
	ip, err := netip.ParseAddr(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip == tsaddr.TailscaleServiceIP() || ip == tsaddr.TailscaleServiceIPv6()
}
