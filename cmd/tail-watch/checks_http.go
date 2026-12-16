package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/http/httpguts"
)

const (
	httpBodyLimit = 1 << 20
	httpExcerpt   = 300
)

// httpHeader is one non-secret request header. Values are never logged.
type httpHeader struct {
	Name  string
	Value string
}

// statusMatcher is the expected status set. An unset matcher accepts 200 to 399.
type statusMatcher struct {
	set     bool
	codes   map[int]struct{}
	classes [4]bool
}

func (m statusMatcher) allows(code int) bool {
	if !m.set {
		return code >= 200 && code < 400
	}
	if _, ok := m.codes[code]; ok {
		return true
	}
	if code < 200 || code > 599 {
		return false
	}
	return m.classes[code/100-2]
}

type httpCheck struct {
	raw       string
	url       string
	host      string
	text      string
	match     bool
	method    string
	status    statusMatcher
	statusRaw string
}

func (c httpCheck) String() string { return c.raw }
func (c httpCheck) Kind() string   { return checkHTTP }

func (c httpCheck) wanted() string {
	if !c.status.set {
		return ""
	}
	return c.statusRaw
}

// httpStatusError is an HTTP check that received a status outside its expected set.
// want is the status= text when the check named a set, and empty for the default.
type httpStatusError struct {
	code int
	want string
}

func (e *httpStatusError) Error() string {
	if e == nil {
		return "HTTP status"
	}
	if e.want == "" {
		return fmt.Sprintf("HTTP status %d", e.code)
	}
	return fmt.Sprintf("HTTP status %d, want %s", e.code, e.want)
}

// httpBodyError is an HTTP check whose body did not contain the required text.
type httpBodyError struct {
	text     string
	excerpt  string
	withheld bool
}

func (e *httpBodyError) Error() string {
	if e == nil {
		return "body missing"
	}
	if e.withheld {
		return fmt.Sprintf("body missing %q (excerpt withheld: target sends http_headers)", e.text)
	}
	return fmt.Sprintf("body missing %q; first 300 bytes: %q", e.text, e.excerpt)
}

func httpBodyFailure(text string, body []byte, t *Target) *httpBodyError {
	if t != nil && len(t.HTTPHeaders) > 0 {
		return &httpBodyError{text: text, excerpt: "", withheld: true}
	}
	if len(body) > httpExcerpt {
		body = body[:httpExcerpt]
	}
	return &httpBodyError{text: text, excerpt: string(body), withheld: false}
}

// httpResponseWithheldError hides a response error that can quote an
// http_headers value. Unwrap keeps the original for classification.
type httpResponseWithheldError struct {
	err error
}

func (e *httpResponseWithheldError) Error() string {
	return "response error withheld: target sends http_headers"
}

func (e *httpResponseWithheldError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func withholdAfterHeaders(req *http.Request, t *Target) (*http.Request, func(error) error) {
	keep := func(err error) error { return err }
	if req == nil || t == nil || len(t.HTTPHeaders) == 0 {
		return req, keep
	}
	var wrote atomic.Bool
	trace := new(httptrace.ClientTrace)
	trace.WroteHeaders = func() { wrote.Store(true) }
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	return req, func(err error) error {
		if err == nil || !wrote.Load() {
			return err
		}
		return &httpResponseWithheldError{err: err}
	}
}

// parseHTTPCheck parses an http: check. A remainder that starts with http:// or
// https://, ignoring case, keeps the pre-options parse: a space after the URL is
// a valid path, so options can only appear before the URL.
func parseHTTPCheck(s string) (check, error) {
	rest := strings.TrimPrefix(s, "http:")
	if legacyHTTPRemainder(rest) {
		return parseLegacyHTTP(s, rest)
	}
	return parseHTTPOptions(s, rest)
}

func legacyHTTPRemainder(rest string) bool {
	const httpsScheme = "https://"
	if len(rest) >= len(httpsScheme) && strings.EqualFold(rest[:len(httpsScheme)], httpsScheme) {
		return true
	}
	const httpScheme = "http://"
	return len(rest) >= len(httpScheme) && strings.EqualFold(rest[:len(httpScheme)], httpScheme)
}

func parseLegacyHTTP(s, rest string) (check, error) {
	urlPart, text, hasText := strings.Cut(rest, "|")
	host, err := httpURLHost(urlPart)
	if err != nil {
		return nil, err
	}
	return httpCheck{
		raw: s, url: urlPart, host: host, text: text, match: hasText,
		method: http.MethodGet, statusRaw: "",
		status: statusMatcher{set: false, codes: nil, classes: [4]bool{}},
	}, nil
}

func parseHTTPOptions(s, rest string) (check, error) {
	head, text, hasText := strings.Cut(rest, "|")
	fields := strings.Fields(head)
	if len(fields) == 0 {
		return nil, errors.New("missing HTTP URL")
	}
	urlPart := fields[len(fields)-1]
	host, err := httpURLHost(urlPart)
	if err != nil {
		return nil, err
	}
	method := http.MethodGet
	var statusRaw string
	status := statusMatcher{set: false, codes: nil, classes: [4]bool{}}
	seen := map[string]bool{}
	for _, tok := range fields[:len(fields)-1] {
		key, val, ok := strings.Cut(tok, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid HTTP option %q", tok)
		}
		if seen[key] {
			return nil, fmt.Errorf("repeated HTTP option %q", key)
		}
		seen[key] = true
		switch key {
		case "status":
			parsed, perr := parseStatusSet(val)
			if perr != nil {
				return nil, perr
			}
			status = parsed
			statusRaw = val
		case "method":
			if val != http.MethodGet && val != http.MethodHead {
				return nil, fmt.Errorf("invalid HTTP method %q", val)
			}
			method = val
		default:
			return nil, fmt.Errorf("unknown HTTP option %q", key)
		}
	}
	if method == http.MethodHead && hasText {
		return nil, errors.New("body text cannot be used with HEAD")
	}
	return httpCheck{
		raw: s, url: urlPart, host: host, text: text, match: hasText,
		method: method, status: status, statusRaw: statusRaw,
	}, nil
}

func httpURLHost(urlPart string) (string, error) {
	u, err := url.Parse(urlPart)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid HTTP URL %q", urlPart)
	}
	return u.Hostname(), nil
}

func parseStatusSet(raw string) (statusMatcher, error) {
	if raw == "" || strings.ContainsAny(raw, " \t") {
		return statusMatcher{}, fmt.Errorf("invalid HTTP status set %q", raw)
	}
	m := statusMatcher{set: true, codes: map[int]struct{}{}, classes: [4]bool{}}
	seen := map[string]struct{}{}
	for part := range strings.SplitSeq(raw, ",") {
		if _, dup := seen[part]; dup || part == "" {
			return statusMatcher{}, fmt.Errorf("invalid HTTP status set %q", raw)
		}
		seen[part] = struct{}{}
		switch part {
		case "2xx", "3xx", "4xx", "5xx":
			m.classes[part[0]-'2'] = true
		default:
			code, err := strconv.Atoi(part)
			if err != nil || len(part) != 3 || code < 200 || code > 599 {
				return statusMatcher{}, fmt.Errorf("invalid HTTP status set %q", raw)
			}
			m.codes[code] = struct{}{}
		}
	}
	return m, nil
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
	method := c.method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url, nil)
	if err != nil {
		res.Err = err
		return res, err
	}
	applyHTTPHeaders(req, t)
	req, hide := withholdAfterHeaders(req, t)
	resp, err := client.Do(req)
	res.Latency = time.Since(start)
	if err != nil {
		err = classifyProbeErr(hide(err), false)
		res.Err = err
		return res, err
	}
	defer func() { _ = resp.Body.Close() }()
	if !c.status.allows(resp.StatusCode) {
		err = &httpStatusError{code: resp.StatusCode, want: c.wanted()}
		res.Err = err
		return res, err
	}
	if method == http.MethodHead || !c.match {
		return res, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, httpBodyLimit))
	if err != nil {
		err = hide(err)
		res.Err = err
		return res, err
	}
	if !strings.Contains(string(body), c.text) {
		err = httpBodyFailure(c.text, body, t)
		res.Err = err
		return res, err
	}
	return res, nil
}

func applyHTTPHeaders(req *http.Request, t *Target) {
	if req == nil || t == nil {
		return
	}
	for _, h := range t.HTTPHeaders {
		if http.CanonicalHeaderKey(h.Name) == "Host" {
			req.Host = h.Value
			continue
		}
		req.Header.Set(h.Name, h.Value)
	}
}

func httpHeadersForTarget(loc, label string, raw map[string]string, checks []string) ([]httpHeader, []error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var errs []error
	if !rawHasHTTPCheck(checks) {
		errs = append(errs, httpHeaderErr(loc, label, "http_headers requires an http: check"))
	}
	seen := map[string]string{}
	out := make([]httpHeader, 0, len(raw))
	for _, name := range slices.Sorted(mapsKeys(raw)) {
		value := raw[name]
		if msg := httpHeaderProblem(name, value, seen); msg != "" {
			errs = append(errs, httpHeaderErr(loc, label, msg))
			continue
		}
		canon := http.CanonicalHeaderKey(name)
		seen[canon] = name
		out = append(out, httpHeader{Name: canon, Value: value})
	}
	slices.SortFunc(out, func(a, b httpHeader) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out, errs
}

func httpHeaderProblem(name, value string, seen map[string]string) string {
	if !httpguts.ValidHeaderFieldName(name) {
		return fmt.Sprintf("header name %q is invalid", name)
	}
	trimmed := strings.Trim(value, " \t")
	if trimmed == "" {
		return fmt.Sprintf("header %q has an empty value", name)
	}
	if trimmed != value {
		return fmt.Sprintf("header %q has leading or trailing whitespace", name)
	}
	if !httpguts.ValidHeaderFieldValue(value) {
		return fmt.Sprintf("header %q has an invalid value", name)
	}
	if value == redactedHeaderValue {
		return fmt.Sprintf(
			"header %q has the placeholder value %q; enter the real value",
			name, redactedHeaderValue,
		)
	}
	canon := http.CanonicalHeaderKey(name)
	if canon == "Host" && !validHTTPHost(value) {
		return fmt.Sprintf("header %q is not a valid host", name)
	}
	if prev, ok := seen[canon]; ok {
		return fmt.Sprintf("header %q duplicates %q", name, prev)
	}
	if credentialHeader(strings.ToLower(name)) {
		return fmt.Sprintf(
			"header %q may carry a credential; http_headers takes only non-secret headers",
			name,
		)
	}
	if canon == "Accept-Encoding" {
		return fmt.Sprintf("header %q disables response decompression", name)
	}
	if framingHeader(canon) {
		return fmt.Sprintf("header %q is a framing header", name)
	}
	return ""
}

func validHTTPHost(value string) bool {
	if strings.HasSuffix(value, ":") || strings.Contains(value, " ") || !httpguts.ValidHostHeader(value) {
		return false
	}
	u, err := url.Parse("http://" + value)
	if err != nil || u.Host != value || u.Hostname() == "" || u.User != nil {
		return false
	}
	if u.Port() == "" {
		return true
	}
	_, err = parsePort(u.Port(), "host")
	return err == nil
}

func credentialHeader(lowerName string) bool {
	for _, sub := range []string{
		"auth", "cookie", "token", "secret", "passw", "key", "session", "credential",
	} {
		if strings.Contains(lowerName, sub) {
			return true
		}
	}
	return false
}

func framingHeader(canon string) bool {
	switch canon {
	case "Content-Length", "Transfer-Encoding", "Connection", "Keep-Alive",
		"Proxy-Connection", "Te", "Trailer", "Upgrade", "Expect":
		return true
	default:
		return false
	}
}

func rawHasHTTPCheck(checks []string) bool {
	for _, c := range checks {
		if strings.HasPrefix(c, "http:") {
			return true
		}
	}
	return false
}

func httpHeaderErr(loc, label, msg string) error {
	return fmt.Errorf("%s.http_headers: target %s: %s", loc, label, msg)
}

// headerMap is the JSON and YAML view of resolved headers. An empty slice is
// omitted by omitempty.
func headerMap(hs []httpHeader) map[string]string {
	if len(hs) == 0 {
		return nil
	}
	out := make(map[string]string, len(hs))
	for _, h := range hs {
		out[h.Name] = h.Value
	}
	return out
}
