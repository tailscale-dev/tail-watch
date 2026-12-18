package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/ping"
	"tailscale.com/tailcfg"
	"tailscale.com/tstime"
	"tailscale.com/types/key"
)

const (
	checkICMP      = "icmp"
	checkTCP       = "tcp"
	checkHTTP      = "http"
	checkTSPing    = "tsping"
	checkTLS       = "tls"
	checkKeyExpiry = "key-expiry"
	checkDNS       = "dns"
	httpBodyLimit  = 1 << 20
	httpExcerpt    = 300
	statusCacheTTL = 30 * time.Second

	icmpPermissionMsg = "cannot open an ICMP socket: set net.ipv4.ping_group_range or grant CAP_NET_RAW"

	// tlsExpiryWindow is how far out a leaf must remain valid when a tls:
	// check names no window. A leaf inside the window fails even though
	// clients still accept it.
	tlsExpiryWindow = 7 * 24 * time.Hour

	// keyExpiryWindow is how far out a node key must remain valid when a
	// key-expiry check names no window.
	keyExpiryWindow = 7 * 24 * time.Hour
)

type checkBinder interface {
	bind(clock tstime.Clock, resolver *tsResolver) check
}

type check interface {
	String() string
	Kind() string
	Run(ctx context.Context, env netEnv, t *Target) (Result, error)
}

func parsePort(portStr, kind string) (int, error) {
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid %s port %q", kind, portStr)
	}
	return port, nil
}

// knownCheckKinds lists every check kind parseCheck accepts, in the order the
// docs present them. A check string's kind is the text before its first colon.
func knownCheckKinds() []string {
	return []string{checkICMP, checkTCP, checkHTTP, checkTSPing, checkTLS, checkKeyExpiry, checkDNS}
}

func parseCheck(s string) (check, error) {
	if kind, _, _ := strings.Cut(s, ":"); !slices.Contains(knownCheckKinds(), kind) {
		return nil, fmt.Errorf("unknown check type %q", s)
	}
	switch {
	case s == checkICMP:
		return icmpCheck{}, nil
	case s == checkTSPing:
		return tspingCheck{resolver: nil}, nil
	case s == checkKeyExpiry:
		return keyExpiryCheck{
			window: keyExpiryWindow, windowRaw: "", severity: "",
			clock: nil, resolver: nil,
		}, nil
	case strings.HasPrefix(s, "key-expiry:"):
		return parseKeyExpiryCheck(strings.TrimPrefix(s, "key-expiry:"))
	case strings.HasPrefix(s, "tls:"):
		return parseTLSCheck(strings.TrimPrefix(s, "tls:"))
	case strings.HasPrefix(s, "tcp:"):
		port, err := parsePort(strings.TrimPrefix(s, "tcp:"), "TCP")
		if err != nil {
			return nil, err
		}
		return tcpCheck{port: port}, nil
	case strings.HasPrefix(s, "http:"):
		rest := strings.TrimPrefix(s, "http:")
		urlPart, text, hasText := strings.Cut(rest, "|")
		u, err := url.Parse(urlPart)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("invalid HTTP URL %q", urlPart)
		}
		return httpCheck{raw: s, url: urlPart, host: u.Hostname(), text: text, match: hasText}, nil
	case strings.HasPrefix(s, "dns:"):
		return parseDNSCheck(strings.TrimPrefix(s, "dns:"))
	default:
		return nil, fmt.Errorf("unknown check type %q", s)
	}
}

type icmpCheck struct{}

func (icmpCheck) String() string { return checkICMP }
func (icmpCheck) Kind() string   { return checkICMP }

func (c icmpCheck) Run(ctx context.Context, env netEnv, t *Target) (Result, error) {
	res := Result{Target: t, Check: c.String(), Kind: c.Kind(),
		Start:      time.Time{},
		Generation: 0,
		Latency:    0,
		Err:        nil,
		Ping:       nil,
	}
	ip, err := lookupAddr(ctx, t.Addr)
	if err != nil {
		res.Err = err
		return res, err
	}
	p := ping.New(ctx, func(format string, args ...any) {
		//nolint:sloglint // Checks use the CLI-configured process logger.
		slog.DebugContext(ctx, fmt.Sprintf(format, args...))
	}, env)
	p.Unprivileged = env.UnprivilegedICMP()
	defer func() { _ = p.Close() }()
	start := time.Now()
	d, err := p.Send(ctx, &net.IPAddr{IP: ip.AsSlice(), Zone: ip.Zone()}, nil)
	if err != nil {
		err = classifyProbeErr(err, !env.UnprivilegedICMP())
		res.Err = err
		return res, err
	}
	if d <= 0 {
		d = time.Since(start)
	}
	res.Latency = d
	return res, nil
}

func classifyProbeErr(err error, rawICMP bool) error {
	if err == nil {
		return nil
	}
	if isTimeout(err) {
		return fmt.Errorf("timeout: %w", err)
	}
	if isICMPPermission(err) || (rawICMP && isListenFailure(err)) {
		return fmt.Errorf("%s: %w", icmpPermissionMsg, err)
	}
	return err
}

func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func isICMPPermission(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "operation not permitted") ||
		strings.Contains(msg, "permission denied") ||
		strings.Contains(msg, "socket: permission")
}

func isListenFailure(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "listen" {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "listen")
}

type tcpCheck struct {
	port int
}

func (c tcpCheck) String() string { return fmt.Sprintf("tcp:%d", c.port) }
func (c tcpCheck) Kind() string   { return checkTCP }

func (c tcpCheck) Run(ctx context.Context, env netEnv, t *Target) (Result, error) {
	res := Result{Target: t, Check: c.String(), Kind: c.Kind(),
		Start:      time.Time{},
		Generation: 0,
		Latency:    0,
		Err:        nil,
		Ping:       nil,
	}
	start := time.Now()
	conn, err := env.Dial(ctx, "tcp", net.JoinHostPort(t.Addr, strconv.Itoa(c.port)))
	res.Latency = time.Since(start)
	if err != nil {
		err = classifyProbeErr(err, false)
		res.Err = err
		return res, err
	}
	if cerr := conn.Close(); cerr != nil {
		//nolint:sloglint // Checks use the CLI-configured process logger.
		slog.DebugContext(ctx, "close tcp", "err", cerr)
	}
	return res, nil
}

type tlsCheck struct {
	port int
	// window is how far out the leaf must remain valid. windowRaw is the
	// window as written, empty for the default.
	window    time.Duration
	windowRaw string
	severity  Severity
	clock     tstime.Clock
	resolver  *tsResolver
	// roots is the test trust pool. Nil uses the system roots.
	roots *x509.CertPool
}

func (c tlsCheck) String() string {
	out := fmt.Sprintf("tls:%d", c.port)
	if c.windowRaw != "" {
		out += "|" + c.windowRaw
	}
	if c.severity != "" {
		out += "|" + string(c.severity)
	}
	return out
}

func (c tlsCheck) Kind() string { return checkTLS }

// probeKey is what makes two of a target's checks the same probe. A tls:
// check is its port and effective window: tls:443, tls:443|7d and
// tls:443|168h probe alike, and two severities on one port and window always
// fail together. key-expiry shares the same effective-window normalization.
// A dns: check is its lower-case name, upper-case type and canonical
// expected address. Every other check is its string.
func probeKey(c check) string {
	switch c := c.(type) {
	case tlsCheck:
		return fmt.Sprintf("tls:%d|%s", c.port, c.expiryWindow())
	case keyExpiryCheck:
		return fmt.Sprintf("key-expiry:%s", c.expiryWindow())
	case dnsCheck:
		return c.identity()
	default:
		return c.String()
	}
}

// severityFor is the severity a failure with err carries: the check's own,
// but only for a leaf that is still valid and expires inside the window. That
// is the only failure a shorter window does not also produce, so a refused
// dial or a broken chain fails every tier alike and takes the target's
// severity, and a target whose tiers fail together opens one incident.
func (c tlsCheck) severityFor(err error) Severity {
	var expiry *certExpiryError
	if !errors.As(err, &expiry) || expiry.expired {
		return ""
	}
	return c.severity
}

const (
	tlsDay = 24 * time.Hour
	// maxTLSWindow bounds a window so that now plus the window cannot overflow.
	maxTLSWindow = 3650 * tlsDay
)

// parseTLSCheck parses the part of tls:<port>[|<window>[|<severity>]] after
// the prefix. The window is a whole number of days (d) or hours (h).
func parseTLSCheck(rest string) (check, error) {
	portStr, opts, hasOpts := strings.Cut(rest, "|")
	port, err := parsePort(portStr, "TLS")
	if err != nil {
		return nil, err
	}
	c := tlsCheck{
		port: port, window: tlsExpiryWindow, windowRaw: "", severity: "",
		clock: nil, resolver: nil, roots: nil,
	}
	if !hasOpts {
		return c, nil
	}
	windowStr, sevStr, hasSev := strings.Cut(opts, "|")
	if c.window, err = parseExpiryWindow(windowStr, "TLS"); err != nil {
		return nil, err
	}
	c.windowRaw = windowStr
	if !hasSev {
		return c, nil
	}
	sev, err := parseCheckSeverity(sevStr, "TLS")
	if err != nil {
		return nil, err
	}
	c.severity = sev
	return c, nil
}

func parseCheckSeverity(sevStr, kind string) (Severity, error) {
	switch Severity(sevStr) {
	case SeverityPage, SeverityWarn:
		return Severity(sevStr), nil
	case SeverityInfo:
	default:
	}
	return "", fmt.Errorf("invalid %s severity %q: must be page or warn", kind, sevStr)
}

func parseExpiryWindow(s, kind string) (time.Duration, error) {
	digits, unit := s, time.Duration(0)
	switch {
	case strings.HasSuffix(s, "d"):
		digits, unit = strings.TrimSuffix(s, "d"), tlsDay
	case strings.HasSuffix(s, "h"):
		digits, unit = strings.TrimSuffix(s, "h"), time.Hour
	}
	n, err := strconv.Atoi(digits)
	if unit == 0 || err != nil || strings.TrimLeft(digits, "0123456789") != "" ||
		n < 1 || time.Duration(n) > maxTLSWindow/unit {
		return 0, fmt.Errorf(
			"invalid %s window %q: want a whole number of days or hours, such as 14d or 36h",
			kind, s,
		)
	}
	return time.Duration(n) * unit, nil
}

func (c tlsCheck) Run(ctx context.Context, env netEnv, t *Target) (Result, error) {
	res := Result{Target: t, Check: c.String(), Kind: c.Kind(),
		Start:      time.Time{},
		Generation: 0,
		Latency:    0,
		Err:        nil,
		Ping:       nil,
	}
	name := c.verifiedName(ctx, t.Addr)
	cfg := &tls.Config{
		ServerName: name,
		RootCAs:    c.roots,
		Time:       c.now,
	}
	if t.InsecureTLS {
		cfg.InsecureSkipVerify = true
	}
	start := time.Now()
	raw, err := env.Dial(ctx, "tcp", net.JoinHostPort(t.Addr, strconv.Itoa(c.port)))
	if err != nil {
		res.Latency = time.Since(start)
		err = classifyProbeErr(err, false)
		res.Err = err
		return res, err
	}
	conn := tls.Client(raw, cfg)
	err = conn.HandshakeContext(ctx)
	res.Latency = time.Since(start)
	var leafErr error
	if err == nil {
		leafErr = checkLeaf(conn.ConnectionState().PeerCertificates, c.now(), c.expiryWindow())
	}
	if cerr := conn.Close(); cerr != nil {
		//nolint:sloglint // Checks use the CLI-configured process logger.
		slog.DebugContext(ctx, "close tls", "err", cerr)
	}
	if err != nil {
		err = classifyProbeErr(err, false)
		res.Err = err
		return res, err
	}
	if leafErr != nil {
		res.Err = leafErr
		return res, leafErr
	}
	return res, nil
}

func (c tlsCheck) bind(clock tstime.Clock, resolver *tsResolver) check {
	c.clock = clock
	if resolver != nil {
		c.resolver = resolver
	}
	return c
}

func (c tlsCheck) expiryWindow() time.Duration {
	if c.window <= 0 {
		return tlsExpiryWindow
	}
	return c.window
}

func (c tlsCheck) now() time.Time {
	if c.clock == nil {
		return tstime.StdClock{}.Now()
	}
	return c.clock.Now()
}

// verifiedName is the certificate name for addr. A status failure leaves the
// address itself, so a missing tailscaled does not fail a name that needs no peer.
func (c tlsCheck) verifiedName(ctx context.Context, addr string) string {
	if name, ok := c.resolver.peerDNS(ctx, addr); ok {
		return name
	}
	trimmed := strings.TrimSuffix(strings.TrimSpace(addr), ".")
	if ip, err := netip.ParseAddr(trimmed); err == nil {
		return ip.Unmap().String()
	}
	return trimmed
}

type leafDateError interface {
	error
	leafDate()
}

type certExpiryError struct {
	notAfter time.Time
	name     string
	expired  bool
}

func (*certExpiryError) leafDate() {}

func (e *certExpiryError) Error() string {
	return fmt.Sprintf("certificate expires %s: %s", e.notAfter.UTC().Format(time.RFC3339), e.name)
}

type certNotYetValidError struct {
	notBefore time.Time
	name      string
}

func (*certNotYetValidError) leafDate() {}

func (e *certNotYetValidError) Error() string {
	return fmt.Sprintf("certificate is not valid before %s: %s", e.notBefore.UTC().Format(time.RFC3339), e.name)
}

func checkLeaf(certs []*x509.Certificate, now time.Time, window time.Duration) error {
	if len(certs) == 0 || certs[0] == nil {
		return errors.New("server presented no certificate")
	}
	leaf := certs[0]
	name := leafName(leaf)
	if leaf.NotBefore.After(now) {
		return &certNotYetValidError{notBefore: leaf.NotBefore, name: name}
	}
	if leaf.NotAfter.Before(now.Add(window)) {
		return &certExpiryError{notAfter: leaf.NotAfter, name: name, expired: !leaf.NotAfter.After(now)}
	}
	return nil
}

func leafName(cert *x509.Certificate) string {
	if cert == nil {
		return ""
	}
	if len(cert.DNSNames) > 0 {
		return cert.DNSNames[0]
	}
	return cert.Subject.String()
}

type httpCheck struct {
	raw   string
	url   string
	host  string
	text  string
	match bool
}

func (c httpCheck) String() string { return c.raw }
func (c httpCheck) Kind() string   { return checkHTTP }

// httpStatusError is an HTTP check that received a status outside 2xx and 3xx.
type httpStatusError struct {
	code int
}

func (e *httpStatusError) Error() string {
	if e == nil {
		return "HTTP status"
	}
	return fmt.Sprintf("HTTP status %d", e.code)
}

// httpBodyError is an HTTP check whose body did not contain the required text.
type httpBodyError struct {
	text    string
	excerpt string
}

func (e *httpBodyError) Error() string {
	if e == nil {
		return "body missing"
	}
	return fmt.Sprintf("body missing %q; first 300 bytes: %q", e.text, e.excerpt)
}

func (c httpCheck) Run(ctx context.Context, env netEnv, t *Target) (Result, error) {
	res := Result{Target: t, Check: c.String(), Kind: c.Kind(),
		Start:      time.Time{},
		Generation: 0,
		Latency:    0,
		Err:        nil,
		Ping:       nil,
	}
	start := time.Now()
	transport := &http.Transport{
		Proxy:             nil, // Probe the target directly, ignoring environment proxies.
		DialContext:       env.Dial,
		DisableKeepAlives: true,
		ForceAttemptHTTP2: false,
	}
	if t != nil && t.InsecureTLS {
		// Devices such as a NAS often present a self-signed certificate.
		// Certificate expiry is the tls: check.
		transport.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // Per-target insecure_tls opt-in.
		}
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		res.Err = err
		return res, err
	}
	resp, err := client.Do(req)
	res.Latency = time.Since(start)
	if err != nil {
		err = classifyProbeErr(err, false)
		res.Err = err
		return res, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		err = &httpStatusError{code: resp.StatusCode}
		res.Err = err
		return res, err
	}
	if !c.match {
		return res, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, httpBodyLimit))
	if err != nil {
		res.Err = err
		return res, err
	}
	if !strings.Contains(string(body), c.text) {
		excerpt := body
		if len(excerpt) > httpExcerpt {
			excerpt = excerpt[:httpExcerpt]
		}
		err = &httpBodyError{text: c.text, excerpt: string(excerpt)}
		res.Err = err
		return res, err
	}
	return res, nil
}

type tspingCheck struct {
	resolver *tsResolver
}

func (tspingCheck) String() string { return checkTSPing }
func (tspingCheck) Kind() string   { return checkTSPing }

func (c tspingCheck) bind(_ tstime.Clock, resolver *tsResolver) check {
	if resolver != nil {
		c.resolver = resolver
	}
	return c
}

func (c tspingCheck) Run(ctx context.Context, env netEnv, t *Target) (Result, error) {
	r := c.resolver
	if r == nil {
		r = newTSResolver(tstime.StdClock{}, slog.Default(), func(ctx context.Context) (*ipnstate.Status, error) {
			return env.LocalClient().Status(ctx)
		})
	}
	ip, err := r.resolve(ctx, t.Addr)
	if err != nil {
		res := Result{Target: t, Check: c.String(), Kind: c.Kind(), Err: err,
			Start:      time.Time{},
			Generation: 0,
			Latency:    0,
			Ping:       nil,
		}
		return res, err
	}
	pr, err := env.LocalClient().Ping(ctx, ip, tailcfg.PingDisco)
	res, err := interpretPing(t.Addr, pr, err)
	res.Target = t
	res.Check = c.String()
	res.Kind = c.Kind()
	return res, err
}

func interpretPing(addr string, pr *ipnstate.PingResult, callErr error) (Result, error) {
	res := Result{Ping: pr,
		Target:     nil,
		Check:      "",
		Kind:       "",
		Start:      time.Time{},
		Generation: 0,
		Latency:    0,
		Err:        nil,
	}
	if noMatchingPeer(callErr, pr) {
		err := fmt.Errorf("no peer handles %s; check grants to tag:monitor", addr)
		res.Err = err
		return res, err
	}
	if callErr != nil {
		res.Err = callErr
		return res, callErr
	}
	if pr == nil {
		err := errors.New("tsping returned no result")
		res.Err = err
		return res, err
	}
	if pr.Err != "" {
		err := errors.New(pr.Err)
		res.Err = err
		return res, err
	}
	res.Latency = time.Duration(pr.LatencySeconds * float64(time.Second))
	return res, nil
}

type keyExpiryCheck struct {
	window    time.Duration
	windowRaw string
	severity  Severity
	clock     tstime.Clock
	resolver  *tsResolver
}

func (c keyExpiryCheck) String() string {
	out := checkKeyExpiry
	if c.windowRaw != "" {
		out += ":" + c.windowRaw
	}
	if c.severity != "" {
		out += "|" + string(c.severity)
	}
	return out
}

func (c keyExpiryCheck) Kind() string { return checkKeyExpiry }

func (c keyExpiryCheck) bind(clock tstime.Clock, resolver *tsResolver) check {
	if clock != nil {
		c.clock = clock
	}
	if resolver != nil {
		c.resolver = resolver
	}
	return c
}

func (c keyExpiryCheck) expiryWindow() time.Duration {
	if c.window <= 0 {
		return keyExpiryWindow
	}
	return c.window
}

func (c keyExpiryCheck) now() time.Time {
	if c.clock == nil {
		return tstime.StdClock{}.Now()
	}
	return c.clock.Now()
}

// severityFor applies c.severity only to an unexpired key inside the check's
// window. Already-expired keys, missing peers, and status failures take the
// target's or route's severity.
func (c keyExpiryCheck) severityFor(err error) Severity {
	expiry, ok := errors.AsType[*keyExpiryError](err)
	if !ok || expiry.expired {
		return ""
	}
	return c.severity
}

func parseKeyExpiryCheck(rest string) (check, error) {
	windowStr, sevStr, hasSev := strings.Cut(rest, "|")
	window, err := parseExpiryWindow(windowStr, "key-expiry")
	if err != nil {
		return nil, err
	}
	c := keyExpiryCheck{
		window: window, windowRaw: windowStr, severity: "",
		clock: nil, resolver: nil,
	}
	if !hasSev {
		return c, nil
	}
	sev, err := parseCheckSeverity(sevStr, "key-expiry")
	if err != nil {
		return nil, err
	}
	c.severity = sev
	return c, nil
}

type keyNoPeerError struct {
	addr string
}

func (e *keyNoPeerError) Error() string {
	return fmt.Sprintf("no peer matches %s; key-expiry requires a tailnet peer", e.addr)
}

type keyExpiryError struct {
	expiry  time.Time
	name    string
	expired bool
}

func (e *keyExpiryError) Error() string {
	if e.expired {
		if e.expiry.IsZero() {
			return fmt.Sprintf("node key expired: %s", e.name)
		}
		return fmt.Sprintf("node key expired %s: %s", e.expiry.UTC().Format(time.RFC3339), e.name)
	}
	return fmt.Sprintf("node key expires %s: %s", e.expiry.UTC().Format(time.RFC3339), e.name)
}

func (c keyExpiryCheck) Run(ctx context.Context, env netEnv, t *Target) (Result, error) {
	res := Result{Target: t, Check: c.String(), Kind: c.Kind(),
		Start:      time.Time{},
		Generation: 0,
		Latency:    0,
		Err:        nil,
		Ping:       nil,
	}
	r := c.resolver
	if r == nil {
		r = newTSResolver(c.clock, slog.Default(), func(ctx context.Context) (*ipnstate.Status, error) {
			return env.LocalClient().Status(ctx)
		})
	}
	start := time.Now()
	info, found, err := r.peerKey(ctx, t.Addr)
	res.Latency = time.Since(start)
	if err != nil {
		res.Err = err
		return res, err
	}
	if !found {
		err = &keyNoPeerError{addr: t.Addr}
		res.Err = err
		return res, err
	}
	if kerr := checkNodeKeyExpiry(info, c.now(), c.expiryWindow()); kerr != nil {
		res.Err = kerr
		return res, kerr
	}
	return res, nil
}

func checkNodeKeyExpiry(info peerKeyInfo, now time.Time, window time.Duration) error {
	if info.expired || (!info.expiry.IsZero() && !info.expiry.After(now)) {
		return &keyExpiryError{expiry: info.expiry, name: info.name, expired: true}
	}
	if !info.expiry.IsZero() && info.expiry.Before(now.Add(window)) {
		return &keyExpiryError{expiry: info.expiry, name: info.name, expired: false}
	}
	return nil
}

func noMatchingPeer(err error, pr *ipnstate.PingResult) bool {
	if err != nil && strings.Contains(err.Error(), "no matching peer") {
		return true
	}
	return pr != nil && strings.Contains(pr.Err, "no matching peer")
}

// pathKind reports direct, peer_relay, or derp from a pong.
func pathKind(pr *ipnstate.PingResult) (string, string) {
	if pr == nil {
		return "", ""
	}
	if pr.Endpoint != "" {
		return "direct", pr.Endpoint
	}
	if pr.PeerRelay != "" {
		return "peer_relay", pr.PeerRelay
	}
	if pr.DERPRegionCode != "" {
		return "derp", pr.DERPRegionCode
	}
	return "", ""
}

func lookupAddr(ctx context.Context, host string) (netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap(), nil
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return netip.Addr{}, err
	}
	ip, ok := preferIP(ips)
	if !ok {
		return netip.Addr{}, fmt.Errorf("no address for %s", host)
	}
	return ip, nil
}

func preferIP(ips []netip.Addr) (netip.Addr, bool) {
	var v6 netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if ip.Is4() {
			return ip, true
		}
		if ip.Is6() && !v6.IsValid() {
			v6 = ip
		}
	}
	if v6.IsValid() {
		return v6, true
	}
	return netip.Addr{}, false
}

type tsResolver struct {
	log      *slog.Logger
	cache    *statusCache
	presence *presence
}

type statusCache struct {
	mu    sync.Mutex
	clock tstime.Clock
	ttl   time.Duration
	fetch func(context.Context) (*ipnstate.Status, error)
	at    time.Time
	st    *ipnstate.Status
}

func newTSResolver(
	clock tstime.Clock,
	log *slog.Logger,
	fetch func(context.Context) (*ipnstate.Status, error),
) *tsResolver {
	if clock == nil {
		clock = tstime.StdClock{}
	}
	return &tsResolver{
		log: log,
		cache: &statusCache{
			clock: clock,
			ttl:   statusCacheTTL,
			fetch: fetch,

			mu: sync.Mutex{},
			at: time.Time{},
			st: nil,
		},

		presence: nil,
	}
}

func (r *tsResolver) resolve(ctx context.Context, addr string) (netip.Addr, error) {
	if ip, err := netip.ParseAddr(addr); err == nil {
		return ip.Unmap(), nil
	}
	if r.presence != nil && r.presence.seededNow() {
		if peer, found := r.presence.ByName(addr); found {
			if ip, ok := peer.tailscaleIP(); ok {
				return ip, nil
			}
		}
		return lookupAddr(ctx, addr)
	}
	st, err := r.cache.get(ctx)
	if err == nil {
		if ip, warn, ok := matchPeer(addr, st); ok {
			if warn != "" && r.log != nil {
				r.log.WarnContext(ctx, warn, "addr", addr)
			}
			return ip, nil
		}
	}
	ips, lerr := net.DefaultResolver.LookupNetIP(ctx, "ip", addr)
	if lerr != nil {
		if err != nil {
			return netip.Addr{}, err
		}
		return netip.Addr{}, lerr
	}
	ip, ok := preferIP(ips)
	if !ok {
		return netip.Addr{}, fmt.Errorf("no address for %s", addr)
	}
	return ip, nil
}

func (c *statusCache) get(ctx context.Context) (*ipnstate.Status, error) {
	c.mu.Lock()
	now := c.clock.Now()
	if c.st != nil && now.Sub(c.at) < c.ttl {
		st := c.st
		c.mu.Unlock()
		return st, nil
	}
	c.mu.Unlock()
	st, err := c.fetch(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.st = st
	c.at = c.clock.Now()
	c.mu.Unlock()
	return st, nil
}

type peerHit struct {
	ip   netip.Addr
	dns  string
	host string
	prio int
}

// matchPeerName ranks a peer's full DNS name, short DNS name, and hostname.
func matchPeerName(ps *ipnstate.PeerStatus, want, suffix string) (peerHit, bool) {
	if ps == nil {
		return peerHit{}, false
	}
	ip, ok := peerTailscaleIP(ps)
	if !ok {
		return peerHit{}, false
	}
	dns := strings.TrimSuffix(ps.DNSName, ".")
	short := dns
	if suffix != "" {
		suf := "." + suffix
		if strings.HasSuffix(strings.ToLower(short), strings.ToLower(suf)) {
			short = short[:len(short)-len(suf)]
		}
	}
	hit := peerHit{ip: ip, dns: dns, host: ps.HostName,
		prio: 0,
	}
	switch {
	case dns != "" && strings.EqualFold(dns, want):
		hit.prio = 0
	case short != "" && !strings.EqualFold(short, dns) && strings.EqualFold(short, want):
		hit.prio = 1
	case ps.HostName != "" && strings.EqualFold(ps.HostName, want):
		hit.prio = 2
	default:
		return peerHit{}, false
	}
	return hit, true
}

func matchPeer(addr string, st *ipnstate.Status) (netip.Addr, string, bool) {
	if st == nil {
		return netip.Addr{}, "", false
	}
	want := strings.TrimSuffix(strings.TrimSpace(addr), ".")
	if want == "" {
		return netip.Addr{}, "", false
	}
	suffix := strings.TrimSuffix(magicSuffix(st), ".")
	var hits []peerHit
	consider := func(ps *ipnstate.PeerStatus) {
		if hit, ok := matchPeerName(ps, want, suffix); ok {
			hits = append(hits, hit)
		}
	}
	consider(st.Self)
	keys := make([]key.NodePublic, 0, len(st.Peer))
	for k := range st.Peer {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key.NodePublic) int { return a.Compare(b) })
	for _, k := range keys {
		consider(st.Peer[k])
	}
	if len(hits) == 0 {
		return netip.Addr{}, "", false
	}
	best := hits[0].prio
	for _, h := range hits {
		if h.prio < best {
			best = h.prio
		}
	}
	chosen := make([]peerHit, 0, len(hits))
	for _, h := range hits {
		if h.prio == best {
			chosen = append(chosen, h)
		}
	}
	slices.SortFunc(chosen, func(a, b peerHit) int {
		if n := strings.Compare(strings.ToLower(a.dns), strings.ToLower(b.dns)); n != 0 {
			return n
		}
		if n := strings.Compare(strings.ToLower(a.host), strings.ToLower(b.host)); n != 0 {
			return n
		}
		return strings.Compare(a.ip.String(), b.ip.String())
	})
	warn := ""
	if len(chosen) > 1 {
		warn = fmt.Sprintf("ambiguous peer name %q matches %d nodes", addr, len(chosen))
	}
	return chosen[0].ip, warn, true
}

func magicSuffix(st *ipnstate.Status) string {
	if st == nil || st.CurrentTailnet == nil {
		return ""
	}
	return st.CurrentTailnet.MagicDNSSuffix
}

func peerTailscaleIP(ps *ipnstate.PeerStatus) (netip.Addr, bool) {
	return preferIP(ps.TailscaleIPs)
}
