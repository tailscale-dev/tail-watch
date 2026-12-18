package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	dnsTestTimeout = 2 * time.Second
	dnsHangTimeout = 300 * time.Millisecond
	dnsListenTries = 10
)

func TestParseDNSCheck(t *testing.T) {
	t.Parallel()
	label63 := strings.Repeat("x", dnsLabelMax)
	tests := []struct {
		in     string
		qtype  dnsmessage.Type
		expect string
		key    string
	}{
		{
			in: "dns:nas.corp.example", qtype: dnsmessage.TypeA, expect: "",
			key: "dns:nas.corp.example|A|",
		},
		{
			in: "dns:nas.corp.example|A", qtype: dnsmessage.TypeA, expect: "",
			key: "dns:nas.corp.example|A|",
		},
		{
			in: "dns:nas.corp.example|aaaa", qtype: dnsmessage.TypeAAAA, expect: "",
			key: "dns:nas.corp.example|AAAA|",
		},
		{
			in: "dns:nas.corp.example|AAAA|fd00::50", qtype: dnsmessage.TypeAAAA,
			expect: "fd00::50", key: "dns:nas.corp.example|AAAA|fd00::50",
		},
		{in: "dns:NAS.corp.|A", qtype: dnsmessage.TypeA, expect: "", key: "dns:nas.corp|A|"},
		{in: "dns:nas.corp|a", qtype: dnsmessage.TypeA, expect: "", key: "dns:nas.corp|A|"},
		{in: "dns:nas.corp", qtype: dnsmessage.TypeA, expect: "", key: "dns:nas.corp|A|"},
		{
			in: "dns:nas.corp|AAAA|FD00:0:0:0:0:0:0:50", qtype: dnsmessage.TypeAAAA,
			expect: "fd00::50", key: "dns:nas.corp|AAAA|fd00::50",
		},
		{
			in: "dns:a." + label63, qtype: dnsmessage.TypeA, expect: "",
			key: "dns:a." + label63 + "|A|",
		},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			assertParsedDNS(t, tt.in, tt.qtype, tt.expect, tt.key)
		})
	}
}

func TestParseDNSCheckInvalid(t *testing.T) {
	t.Parallel()
	label64 := strings.Repeat("x", dnsLabelMax+1)
	tests := []struct {
		in  string
		err string
	}{
		{in: "dns:", err: "invalid DNS name"},
		{in: "dns:.", err: "invalid DNS name"},
		{in: "dns:bad name", err: "invalid DNS name"},
		{in: "dns:nas.corp|MX", err: `invalid DNS record type "MX": must be A or AAAA`},
		{
			in:  "dns:nas.corp|A|fd00::50",
			err: `invalid DNS expected address "fd00::50": must be an IPv4 address for an A record`,
		},
		{
			in:  "dns:nas.corp|A|::ffff:10.0.0.5",
			err: `invalid DNS expected address "::ffff:10.0.0.5": must be an IPv4 address for an A record`,
		},
		{
			in:  "dns:nas.corp|AAAA|10.0.0.5",
			err: `invalid DNS expected address "10.0.0.5": must be an IPv6 address for an AAAA record`,
		},
		{in: "dns:nas.corp|AAAA|::ffff:10.0.0.5", err: "invalid DNS expected address"},
		{in: "dns:nas.corp|A|nas", err: `invalid DNS expected address "nas"`},
		{in: "dns:nas.corp|A|", err: "invalid DNS expected address"},
		{in: "dns:nas.corp|A|10.0.0.1|extra", err: "invalid DNS check"},
		{in: "dns:nas.corp||10.0.0.1", err: "invalid DNS record type"},
		{in: "dns:a." + label64, err: "label longer than 63 bytes"},
		{in: "dns:.nas.corp", err: "leading dot"},
		{in: "dns:a..", err: "empty label"},
		{in: "dns:nas.corp|AAAA|fe80::1%eth0", err: "must not have a zone"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			_, err := parseCheck(tt.in)
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Fatalf("err %v, want substring %q", err, tt.err)
			}
		})
	}
}

func assertParsedDNS(t *testing.T, in string, qtype dnsmessage.Type, expect, key string) {
	t.Helper()
	c, err := parseCheck(in)
	if err != nil {
		t.Fatal(err)
	}
	if c.String() != in {
		t.Fatalf("String %q", c.String())
	}
	if c.Kind() != checkDNS {
		t.Fatalf("Kind %q", c.Kind())
	}
	got := c.(dnsCheck)
	if got.qtype != qtype {
		t.Fatalf("type %v", got.qtype)
	}
	if expect == "" {
		if got.expect.IsValid() {
			t.Fatalf("expect %s", got.expect)
		}
	} else if got.expect.String() != expect {
		t.Fatalf("expect %s", got.expect)
	}
	if probeKey(c) != key {
		t.Fatalf("probeKey %q, want %q", probeKey(c), key)
	}
}

func TestIsTailscaleResolver(t *testing.T) {
	t.Parallel()
	trueAddrs := []string{
		"100.100.100.100",
		" 100.100.100.100 ",
		"fd7a:115c:a1e0::53",
		"FD7A:115c:a1e0::53",
		"::ffff:100.100.100.100",
	}
	for _, addr := range trueAddrs {
		if !isTailscaleResolver(addr) {
			t.Errorf("%q is a Tailscale resolver", addr)
		}
	}
	falseAddrs := []string{"", "10.0.0.53", "100.100.100.101", "nas.corp", "100.100.100.100."}
	for _, addr := range falseAddrs {
		if isTailscaleResolver(addr) {
			t.Errorf("%q is not a Tailscale resolver", addr)
		}
	}
}

func TestDNSRun(t *testing.T) {
	t.Parallel()
	a50 := dnsA(netip.MustParseAddr("10.20.0.50"))
	a49 := dnsA(netip.MustParseAddr("10.20.0.49"))
	a9 := dnsA(netip.MustParseAddr("10.20.0.9"))
	aWrong1 := dnsA(netip.MustParseAddr("10.0.0.9"))
	aWrong2 := dnsA(netip.MustParseAddr("10.0.0.10"))

	t.Run("pass", func(t *testing.T) {
		t.Parallel()
		res, err := runDNS(
			t, "dns:nas.corp.example",
			answersScript(dnsmessage.RCodeSuccess, []dnsmessage.Resource{a50}),
		)
		assertDNSPass(t, res, err)
	})
	t.Run("expected among several", func(t *testing.T) {
		t.Parallel()
		_, err := runDNS(t, "dns:nas.corp.example|A|10.20.0.50",
			answersScript(dnsmessage.RCodeSuccess, []dnsmessage.Resource{a49, a50}))
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("cname chain", func(t *testing.T) {
		t.Parallel()
		cname := dnsCNAME("www.corp.example.", "web.corp.example.")
		aaaa := dnsAAAA("web.corp.example.", netip.MustParseAddr("fd00::50"))
		_, err := runDNS(t, "dns:www.corp.example|AAAA",
			answersScript(dnsmessage.RCodeSuccess, []dnsmessage.Resource{cname, aaaa}))
		if err != nil {
			t.Fatal(err)
		}
	})
	runDNSAnswerCases(t, a50, a9, aWrong1, aWrong2)
	t.Run("malformed", func(t *testing.T) {
		t.Parallel()
		_, err := runDNS(t, "dns:nas.corp.example", malformedScript())
		assertDNSText(t, err, "DNS bad response from 127.0.0.1 for nas.corp.example (A):")
	})
	t.Run("mismatched id", func(t *testing.T) {
		t.Parallel()
		_, err := runDNS(t, "dns:nas.corp.example", mismatchScript([]dnsmessage.Resource{a50}))
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("truncated", func(t *testing.T) {
		t.Parallel()
		_, err := runDNS(t, "dns:nas.corp.example", tcScript(nil, []dnsmessage.Resource{a50}))
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		host, port := startDNS(t, silentScript)
		chk := mustCheck(t, "dns:nas.corp.example").(dnsCheck)
		chk.port = port
		ctx, cancel := context.WithTimeout(t.Context(), dnsHangTimeout)
		defer cancel()
		_, err := chk.Run(ctx, new(kernelEnv), tlsTarget(host, false))
		if err == nil || !strings.Contains(err.Error(), "timeout") {
			t.Fatalf("err %v", err)
		}
		if isDNSAnswer(err) {
			t.Fatalf("timeout typed as an answer: %v", err)
		}
	})
}

func TestDNSRecursionDesired(t *testing.T) {
	t.Parallel()
	a50 := dnsA(netip.MustParseAddr("10.20.0.50"))
	got := make(chan bool, 1)
	script := func(h dnsmessage.Header, q dnsmessage.Question) ([][]byte, []byte) {
		select {
		case got <- h.RecursionDesired:
		default:
		}
		answer := answersScript(dnsmessage.RCodeSuccess, []dnsmessage.Resource{a50})
		return answer(h, q)
	}
	res, err := runDNS(t, "dns:nas.corp.example", script)
	assertDNSPass(t, res, err)
	select {
	case rd := <-got:
		if !rd {
			t.Fatal("RecursionDesired is false")
		}
	default:
		t.Fatal("query header was not recorded")
	}
}

func TestDNSMismatchedQuestion(t *testing.T) {
	t.Parallel()
	a50 := dnsA(netip.MustParseAddr("10.20.0.50"))
	_, err := runDNS(t, "dns:nas.corp.example", wrongQuestionScript([]dnsmessage.Resource{a50}))
	if err != nil {
		t.Fatal(err)
	}
}

func TestDNSHeaderOnlyError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		rcode dnsmessage.RCode
		want  string
		tcp   bool
	}{
		{name: "REFUSED", rcode: dnsmessage.RCodeRefused, want: "REFUSED", tcp: false},
		{name: "FORMERR", rcode: dnsmessage.RCodeFormatError, want: "FORMERR", tcp: false},
		{name: "REFUSED tcp", rcode: dnsmessage.RCodeRefused, want: "REFUSED", tcp: true},
		{name: "FORMERR tcp", rcode: dnsmessage.RCodeFormatError, want: "FORMERR", tcp: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			script := headerOnlyScript(tt.rcode)
			if tt.tcp {
				script = headerOnlyTCPScript(tt.rcode)
			}
			_, err := runDNS(t, "dns:nas.corp.example", script)
			assertDNSRCode(t, err, tt.want)
		})
	}
}

func TestDNSHeaderOnlyNOERROR(t *testing.T) {
	t.Parallel()
	a50 := dnsA(netip.MustParseAddr("10.20.0.50"))
	res, err := runDNS(t, "dns:nas.corp.example", headerOnlyThenAnswer([]dnsmessage.Resource{a50}))
	assertDNSPass(t, res, err)
}

func assertDNSPass(t *testing.T, res Result, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if res.Err != nil || res.Latency <= 0 || res.Kind != checkDNS || res.Check != "dns:nas.corp.example" {
		t.Fatalf("result %+v", res)
	}
	if res.Target == nil || res.Target.Addr != "127.0.0.1" || res.Ping != nil {
		t.Fatalf("result %+v", res)
	}
}

func runDNSAnswerCases(t *testing.T, a50, a9, wrong1, wrong2 dnsmessage.Resource) {
	t.Helper()
	answers := []struct {
		name    string
		spec    string
		rcode   dnsmessage.RCode
		records []dnsmessage.Resource
		want    string
	}{
		{
			name: "nxdomain", spec: "dns:nas.corp.example", rcode: dnsmessage.RCodeNameError,
			records: nil, want: "DNS NXDOMAIN for nas.corp.example (A)",
		},
		{
			name: "servfail", spec: "dns:nas.corp.example", rcode: dnsmessage.RCodeServerFailure,
			records: nil, want: "DNS SERVFAIL for nas.corp.example (A)",
		},
		{
			name: "refused", spec: "dns:nas.corp.example", rcode: dnsmessage.RCodeRefused,
			records: nil, want: "DNS REFUSED for nas.corp.example (A)",
		},
		{
			name: "formerr", spec: "dns:nas.corp.example", rcode: dnsmessage.RCodeFormatError,
			records: nil, want: "DNS FORMERR for nas.corp.example (A)",
		},
		{
			name: "notimp", spec: "dns:nas.corp.example", rcode: dnsmessage.RCodeNotImplemented,
			records: nil, want: "DNS NOTIMP for nas.corp.example (A)",
		},
		{
			name: "rcode", spec: "dns:nas.corp.example", rcode: dnsmessage.RCode(9),
			records: nil, want: "DNS RCODE 9 for nas.corp.example (A)",
		},
		{
			name: "empty", spec: "dns:nas.corp.example|AAAA", rcode: dnsmessage.RCodeSuccess,
			records: []dnsmessage.Resource{a50}, want: "DNS no AAAA record for nas.corp.example",
		},
		{
			name: "wrong", spec: "dns:nas.corp.example|A|10.20.0.50", rcode: dnsmessage.RCodeSuccess,
			records: []dnsmessage.Resource{a9},
			want:    "DNS A for nas.corp.example is 10.20.0.9; want 10.20.0.50",
		},
		{
			name: "wrong several", spec: "dns:nas.corp.example|A|10.0.0.5", rcode: dnsmessage.RCodeSuccess,
			records: []dnsmessage.Resource{wrong1, wrong2},
			want:    "DNS A for nas.corp.example is 10.0.0.9, 10.0.0.10; want 10.0.0.5",
		},
	}
	for _, tt := range answers {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertDNSAnswer(t, tt.spec, answersScript(tt.rcode, tt.records), tt.want)
		})
	}
}

func assertDNSAnswer(t *testing.T, spec string, script dnsScript, want string) {
	t.Helper()
	_, err := runDNS(t, spec, script)
	assertDNSText(t, err, want)
}

func assertDNSText(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err %v, want substring %q", err, want)
	}
	if _, ok := errors.AsType[*dnsAnswerError](err); !ok {
		t.Fatalf("type %T", err)
	}
}

func assertDNSRCode(t *testing.T, err error, rcode string) {
	t.Helper()
	if err == nil {
		t.Fatal("nil error")
	}
	got := err.Error()
	if !strings.Contains(got, rcode) || !strings.Contains(got, "nas.corp.example") {
		t.Fatalf("err %v, want %s for nas.corp.example", err, rcode)
	}
	if strings.Contains(got, "timeout") {
		t.Fatalf("timeout, want %s: %v", rcode, err)
	}
	if !isDNSAnswer(err) {
		t.Fatalf("type %T", err)
	}
}

func runDNS(t *testing.T, spec string, script dnsScript) (Result, error) {
	t.Helper()
	host, port := startDNS(t, script)
	chk := mustCheck(t, spec).(dnsCheck)
	chk.port = port
	ctx, cancel := context.WithTimeout(t.Context(), dnsTestTimeout)
	t.Cleanup(cancel)
	return chk.Run(ctx, new(kernelEnv), tlsTarget(host, false))
}

type dnsScript func(h dnsmessage.Header, q dnsmessage.Question) (udp [][]byte, tcp []byte)

func startDNS(t *testing.T, script dnsScript) (string, int) {
	t.Helper()
	var last error
	for range dnsListenTries {
		pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0, Zone: ""})
		if err != nil {
			t.Fatal(err)
		}
		port := pc.LocalAddr().(*net.UDPAddr).Port
		ln, lerr := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port, Zone: ""})
		if lerr != nil {
			_ = pc.Close()
			last = lerr
			continue
		}
		t.Cleanup(func() { _ = pc.Close() })
		t.Cleanup(func() { _ = ln.Close() })
		go serveDNSUDP(pc, script)
		go serveDNSTCP(ln, script)
		return "127.0.0.1", port
	}
	t.Fatal(last)
	return "", 0
}

func serveDNSUDP(pc *net.UDPConn, script dnsScript) {
	buf := make([]byte, dnsPacketSize)
	for {
		n, raddr, err := pc.ReadFromUDP(buf)
		if err != nil {
			return
		}
		h, q, ok := dnsQueryOf(buf[:n])
		if !ok {
			continue
		}
		pkts, _ := script(h, q)
		for _, pkt := range pkts {
			_, _ = pc.WriteToUDP(pkt, raddr)
		}
	}
}

func serveDNSTCP(ln *net.TCPListener, script dnsScript) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handleDNSTCP(conn, script)
	}
}

func handleDNSTCP(conn net.Conn, script dnsScript) {
	defer func() { _ = conn.Close() }()
	raw, err := readTCPFrame(conn)
	if err != nil {
		return
	}
	h, q, ok := dnsQueryOf(raw)
	if !ok {
		return
	}
	_, pkt := script(h, q)
	if pkt == nil {
		return
	}
	_ = writeDNSMessage(conn, pkt, true)
}

func dnsQueryOf(raw []byte) (dnsmessage.Header, dnsmessage.Question, bool) {
	var msg dnsmessage.Message
	if err := msg.Unpack(raw); err != nil || len(msg.Questions) == 0 {
		var h dnsmessage.Header
		var q dnsmessage.Question
		return h, q, false
	}
	return msg.Header, msg.Questions[0], true
}

func answersScript(rcode dnsmessage.RCode, answers []dnsmessage.Resource) dnsScript {
	return func(h dnsmessage.Header, q dnsmessage.Question) ([][]byte, []byte) {
		pkt, err := packDNS(h.ID, rcode, false, q, answers)
		if err != nil {
			return nil, nil
		}
		return [][]byte{pkt}, nil
	}
}

func mismatchScript(answers []dnsmessage.Resource) dnsScript {
	return func(h dnsmessage.Header, q dnsmessage.Question) ([][]byte, []byte) {
		bad, err1 := packDNS(h.ID+1, dnsmessage.RCodeNameError, false, q, nil)
		good, err2 := packDNS(h.ID, dnsmessage.RCodeSuccess, false, q, answers)
		if err1 != nil || err2 != nil {
			return nil, nil
		}
		return [][]byte{bad, good}, nil
	}
}

func wrongQuestionScript(answers []dnsmessage.Resource) dnsScript {
	return func(h dnsmessage.Header, q dnsmessage.Question) ([][]byte, []byte) {
		other, nerr := dnsmessage.NewName("other.example.")
		if nerr != nil {
			return nil, nil
		}
		wrong := q
		wrong.Name = other
		bad, err1 := packDNS(h.ID, dnsmessage.RCodeNameError, false, wrong, nil)
		good, err2 := packDNS(h.ID, dnsmessage.RCodeSuccess, false, q, answers)
		if err1 != nil || err2 != nil {
			return nil, nil
		}
		return [][]byte{bad, good}, nil
	}
}

func headerOnlyScript(rcode dnsmessage.RCode) dnsScript {
	return func(h dnsmessage.Header, _ dnsmessage.Question) ([][]byte, []byte) {
		pkt, err := packDNSHeader(h.ID, rcode)
		if err != nil {
			return nil, nil
		}
		return [][]byte{pkt}, nil
	}
}

func headerOnlyTCPScript(rcode dnsmessage.RCode) dnsScript {
	return func(h dnsmessage.Header, q dnsmessage.Question) ([][]byte, []byte) {
		udp, err1 := packDNS(h.ID, dnsmessage.RCodeSuccess, true, q, nil)
		tcp, err2 := packDNSHeader(h.ID, rcode)
		if err1 != nil || err2 != nil {
			return nil, nil
		}
		return [][]byte{udp}, tcp
	}
}

func headerOnlyThenAnswer(answers []dnsmessage.Resource) dnsScript {
	return func(h dnsmessage.Header, q dnsmessage.Question) ([][]byte, []byte) {
		skip, err1 := packDNSHeader(h.ID, dnsmessage.RCodeSuccess)
		good, err2 := packDNS(h.ID, dnsmessage.RCodeSuccess, false, q, answers)
		if err1 != nil || err2 != nil {
			return nil, nil
		}
		return [][]byte{skip, good}, nil
	}
}

func tcScript(udpAnswers, tcpAnswers []dnsmessage.Resource) dnsScript {
	return func(h dnsmessage.Header, q dnsmessage.Question) ([][]byte, []byte) {
		udp, err1 := packDNS(h.ID, dnsmessage.RCodeSuccess, true, q, udpAnswers)
		tcp, err2 := packDNS(h.ID, dnsmessage.RCodeSuccess, false, q, tcpAnswers)
		if err1 != nil || err2 != nil {
			return nil, nil
		}
		return [][]byte{udp}, tcp
	}
}

func malformedScript() dnsScript {
	return func(h dnsmessage.Header, q dnsmessage.Question) ([][]byte, []byte) {
		pkt, err := packDNS(h.ID, dnsmessage.RCodeSuccess, false, q, nil)
		const headerLen = 12
		if err != nil || len(pkt) < headerLen {
			return nil, nil
		}
		pkt[6] = 0
		pkt[7] = 1
		return [][]byte{pkt}, nil
	}
}

func silentScript(dnsmessage.Header, dnsmessage.Question) ([][]byte, []byte) {
	return nil, nil
}

func packDNSHeader(id uint16, rcode dnsmessage.RCode) ([]byte, error) {
	var msg dnsmessage.Message
	msg.Header.ID = id
	msg.Header.Response = true
	msg.Header.RCode = rcode
	return msg.Pack()
}

func packDNS(
	id uint16, rcode dnsmessage.RCode, truncated bool, q dnsmessage.Question, answers []dnsmessage.Resource,
) ([]byte, error) {
	var msg dnsmessage.Message
	msg.Header.ID = id
	msg.Header.Response = true
	msg.Header.Authoritative = true
	msg.Header.Truncated = truncated
	msg.Header.RecursionAvailable = true
	msg.Header.RCode = rcode
	msg.Questions = []dnsmessage.Question{q}
	msg.Answers = slices.Clone(answers)
	return msg.Pack()
}

func dnsA(ip netip.Addr) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{
			Name:   dnsmessage.MustNewName("nas.corp.example."),
			Type:   dnsmessage.TypeA,
			Class:  dnsmessage.ClassINET,
			TTL:    60,
			Length: 0,
		},
		Body: &dnsmessage.AResource{A: ip.As4()},
	}
}

func dnsAAAA(name string, ip netip.Addr) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{
			Name:   dnsmessage.MustNewName(name),
			Type:   dnsmessage.TypeAAAA,
			Class:  dnsmessage.ClassINET,
			TTL:    60,
			Length: 0,
		},
		Body: &dnsmessage.AAAAResource{AAAA: ip.As16()},
	}
}

func dnsCNAME(name, target string) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{
			Name:   dnsmessage.MustNewName(name),
			Type:   dnsmessage.TypeCNAME,
			Class:  dnsmessage.ClassINET,
			TTL:    60,
			Length: 0,
		},
		Body: &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName(target)},
	}
}
