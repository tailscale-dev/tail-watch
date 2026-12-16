package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHTTPLegacyParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in    string
		url   string
		host  string
		text  string
		match bool
	}{
		{
			in: "http:https://10.20.0.50:5001/", url: "https://10.20.0.50:5001/",
			host: "10.20.0.50", text: "", match: false,
		},
		{
			in: "http:https://10.20.0.50:5001/|DSM", url: "https://10.20.0.50:5001/",
			host: "10.20.0.50", text: "DSM", match: true,
		},
		{in: "http:https://h/|302", url: "https://h/", host: "h", text: "302", match: true},
		{in: "http:https://h/|HEAD", url: "https://h/", host: "h", text: "HEAD", match: true},
		{in: "http:https://h/|a|b", url: "https://h/", host: "h", text: "a|b", match: true},
		{
			in: "http:https://h/|status=401 method=HEAD", url: "https://h/", host: "h",
			text: "status=401 method=HEAD", match: true,
		},
		{in: "http:https://h/|", url: "https://h/", host: "h", text: "", match: true},
		{in: "http:HTTPS://h/", url: "HTTPS://h/", host: "h", text: "", match: false},
		{
			in: "http:http://[fd7a:115c:a1e0::1]/", url: "http://[fd7a:115c:a1e0::1]/",
			host: "fd7a:115c:a1e0::1", text: "", match: false,
		},
		{in: "http:http://h/a b", url: "http://h/a b", host: "h", text: "", match: false},
		{in: "http:HTTP://h/a b", url: "HTTP://h/a b", host: "h", text: "", match: false},
		{in: "http:HtTpS://h/x|a b", url: "HtTpS://h/x", host: "h", text: "a b", match: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got := mustHTTP(t, tt.in)
			if got.url != tt.url || got.host != tt.host || got.text != tt.text || got.match != tt.match {
				t.Fatalf("url %q host %q text %q match %v", got.url, got.host, got.text, got.match)
			}
			if got.String() != tt.in {
				t.Fatalf("String() = %q", got.String())
			}
			if got.status.set || got.method != http.MethodGet {
				t.Fatalf("status set %v method %q", got.status.set, got.method)
			}
			if err := legacyHTTPParse(tt.in); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHTTPOptionParse(t *testing.T) {
	t.Parallel()
	ok := []struct {
		in     string
		method string
		status string
		text   string
		match  bool
	}{
		{in: "http:status=401 https://h/", method: http.MethodGet, status: "401", text: "", match: false},
		{in: "http:method=HEAD https://h/", method: http.MethodHead, status: "", text: "", match: false},
		{
			in: "http:status=401 method=HEAD https://h/", method: http.MethodHead,
			status: "401", text: "", match: false,
		},
		{
			in: "http:method=HEAD status=2xx,401 https://h/path", method: http.MethodHead,
			status: "2xx,401", text: "", match: false,
		},
		{in: "http:method=GET https://h/|ok", method: http.MethodGet, status: "", text: "ok", match: true},
		{
			in: "http:status=200,302 https://h.example/", method: http.MethodGet,
			status: "200,302", text: "", match: false,
		},
	}
	for _, tt := range ok {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			assertLegacyRejects(t, tt.in)
			got := mustHTTP(t, tt.in)
			if got.String() != tt.in || got.method != tt.method || got.statusRaw != tt.status ||
				got.text != tt.text || got.match != tt.match {
				t.Fatalf("%+v", got)
			}
			if (tt.status == "") != !got.status.set || got.host != "h" && got.host != "h.example" {
				t.Fatalf("status set %v host %q", got.status.set, got.host)
			}
		})
	}

	bad := []string{
		"http:timeout=5s https://h/",
		"http:status=200 status=302 https://h/",
		"http:status https://h/",
		"http:status=401",
		"http:method=POST https://h/",
		"http:method=head https://h/",
		"http:method=HEAD https://h/|ok",
		"http:method=HEAD https://h/|",
		"http:status=100 https://h/",
		"http:status=199 https://h/",
		"http:status=600 https://h/",
		"http:status=2XX https://h/",
		"http:status=20x https://h/",
		"http:status=2000 https://h/",
		"http:status=abc https://h/",
		"http:status=200,200 https://h/",
		"http:status=2xx,2xx https://h/",
		"http:status=200,,302 https://h/",
		"http:",
	}
	for _, in := range bad {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			assertLegacyRejects(t, in)
			if _, err := parseCheck(in); err == nil {
				t.Fatal("parsed")
			}
		})
	}
	_, err := parseCheck("http:method=HEAD https://h/|ok")
	if err == nil || !strings.Contains(err.Error(), "body text cannot be used with HEAD") {
		t.Fatalf("HEAD text error %v", err)
	}
}

func TestHTTPRedirectNotFollowed(t *testing.T) {
	t.Parallel()
	var landed atomic.Int32
	srv := httpCodeServer(t, &landed)
	host := httpHost(t, srv.URL)

	t.Run("default 302", func(t *testing.T) {
		t.Parallel()
		if msg, err := runHTTP(t, host, "http:"+srv.URL+"/bounce"); err != nil {
			t.Fatal(msg)
		}
		if landed.Load() != 0 {
			t.Fatal("followed the redirect")
		}
	})
	t.Run("status 302", func(t *testing.T) {
		t.Parallel()
		if msg, err := runHTTP(t, host, "http:status=302 "+srv.URL+"/bounce"); err != nil {
			t.Fatal(msg)
		}
		if landed.Load() != 0 {
			t.Fatal("followed the redirect")
		}
	})
	t.Run("status 200 against 302", func(t *testing.T) {
		t.Parallel()
		msg, err := runHTTP(t, host, "http:status=200 "+srv.URL+"/bounce")
		if msg != "HTTP status 302, want 200" {
			t.Fatalf("%v", err)
		}
		if _, ok := errors.AsType[*httpStatusError](err); !ok {
			t.Fatalf("%T", err)
		}
	})
}

func TestHTTPStatusSet(t *testing.T) {
	t.Parallel()
	srv := httpCodeServer(t, new(atomic.Int32))
	host := httpHost(t, srv.URL)

	t.Run("default 500", func(t *testing.T) {
		t.Parallel()
		msg, err := runHTTP(t, host, "http:"+srv.URL+"/code/500")
		if msg != "HTTP status 500" {
			t.Fatal(msg)
		}
		status, ok := errors.AsType[*httpStatusError](err)
		if !ok || status.want != "" {
			t.Fatalf("%#v", err)
		}
	})
	t.Run("401 expected", func(t *testing.T) {
		t.Parallel()
		if msg, err := runHTTP(t, host, "http:status=401 "+srv.URL+"/code/401"); err != nil {
			t.Fatal(msg)
		}
	})
	t.Run("class and list", func(t *testing.T) {
		t.Parallel()
		raw := "http:status=2xx,401 " + srv.URL
		if msg, err := runHTTP(t, host, raw+"/code/204"); err != nil {
			t.Fatal(msg)
		}
		if msg, err := runHTTP(t, host, raw+"/code/401"); err != nil {
			t.Fatal(msg)
		}
		msg, err := runHTTP(t, host, raw+"/code/403")
		if msg != "HTTP status 403, want 2xx,401" {
			t.Fatalf("%v", err)
		}
	})
}

func httpCodeServer(t *testing.T, landed *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/landed":
			landed.Add(1)
			w.WriteHeader(http.StatusOK)
		case "/bounce":
			http.Redirect(w, r, "/landed", http.StatusFound)
		default:
			var code int
			if _, err := fmt.Sscanf(r.URL.Path, "/code/%d", &code); err != nil {
				http.Error(w, "bad", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(code)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runHTTP(t *testing.T, host, raw string) (string, error) {
	t.Helper()
	chk := mustHTTP(t, raw)
	res, err := chk.Run(context.Background(), new(fakeEnv), testTarget(host, nil))
	if res.Check != raw {
		t.Fatalf("Result.Check = %q", res.Check)
	}
	if err == nil {
		return "", nil
	}
	return err.Error(), err
}

func httpHost(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Hostname()
}

func TestHTTPHead(t *testing.T) {
	t.Parallel()
	var method atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method.Store(r.Method)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "not-the-body")
	}))
	t.Cleanup(srv.Close)
	chk := mustHTTP(t, "http:method=HEAD "+srv.URL+"/")
	res, err := chk.Run(context.Background(), new(fakeEnv), testTarget("127.0.0.1", nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Check != chk.String() || strings.Contains(res.Check, "not-the-body") {
		t.Fatalf("check %q", res.Check)
	}
	if method.Load() != http.MethodHead {
		t.Fatalf("method %v", method.Load())
	}
}

func TestHTTPHeadersSent(t *testing.T) {
	t.Parallel()
	const secret = "hdr-secret-value"
	var gotHost, gotProbe, gotAccept atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost.Store(r.Host)
		gotProbe.Store(r.Header.Get("X-Tail-Watch-Probe"))
		gotAccept.Store(r.Header.Get("Accept"))
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	host, port, _ := strings.Cut(srv.Listener.Addr().String(), ":")
	raw := "http:" + srv.URL + "/v"
	chk := mustHTTP(t, raw)
	headers := []httpHeader{
		{Name: "Accept", Value: "text/html"},
		{Name: "Host", Value: "admin.internal"},
		{Name: "X-Tail-Watch-Probe", Value: secret},
	}
	res, err := chk.Run(context.Background(), new(fakeEnv), testTarget(host, headers))
	if err != nil {
		t.Fatal(err)
	}
	if gotHost.Load() != "admin.internal" {
		t.Fatalf("Host %v", gotHost.Load())
	}
	if gotProbe.Load() != secret || gotAccept.Load() != "text/html" {
		t.Fatalf("probe %v accept %v", gotProbe.Load(), gotAccept.Load())
	}
	if strings.Contains(res.Check, secret) || strings.Contains(chk.String(), secret) {
		t.Fatalf("check string contains the header value: %q", res.Check)
	}
	if !strings.Contains(chk.url, host+":"+port) {
		t.Fatalf("url %q does not address %s", chk.url, host)
	}
}

func TestHTTPBodyExcerptRedactsHeaders(t *testing.T) {
	t.Parallel()
	const secret = "probe-secret-echo"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "echo "+r.Header.Get("X-Tail-Watch-Probe")+" tail")
	}))
	t.Cleanup(srv.Close)
	chk := mustHTTP(t, "http:"+srv.URL+"/|not-in-body")
	headers := []httpHeader{{Name: "X-Tail-Watch-Probe", Value: secret}}
	_, err := chk.Run(context.Background(), new(fakeEnv), testTarget(httpHost(t, srv.URL), headers))
	if err == nil {
		t.Fatal("expected body mismatch")
	}
	if strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "[header]") {
		t.Fatalf("error %s", err)
	}
}

func TestHTTPBodyExcerptRedactsStraddle(t *testing.T) {
	t.Parallel()
	const secret = "boundary-secret"
	const pad = 295
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, strings.Repeat("x", pad)+r.Header.Get("X-Tail-Watch-Probe")+" tail")
	}))
	t.Cleanup(srv.Close)
	chk := mustHTTP(t, "http:"+srv.URL+"/|not-in-body")
	headers := []httpHeader{{Name: "X-Tail-Watch-Probe", Value: secret}}
	_, err := chk.Run(context.Background(), new(fakeEnv), testTarget(httpHost(t, srv.URL), headers))
	if err == nil || !strings.Contains(err.Error(), "body missing") {
		t.Fatalf("error %v", err)
	}
	msg := err.Error()
	if strings.Contains(msg, " tail") {
		t.Fatalf("value did not straddle the excerpt: %s", msg)
	}
	if strings.Contains(msg, secret[:5]) {
		t.Fatalf("error contains the value prefix %q: %s", secret[:5], msg)
	}
	for i := 0; i+5 <= len(secret); i++ {
		part := secret[i : i+5]
		if strings.Contains(msg, part) {
			t.Fatalf("error contains %q: %s", part, msg)
		}
	}
}

func TestHTTPBodyExcerptRedactsNestedValues(t *testing.T) {
	t.Parallel()
	const short = "demo"
	const long = "xx-demo-yy-secretish"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "echo: "+r.Header.Get("B-Long"))
	}))
	t.Cleanup(srv.Close)
	chk := mustHTTP(t, "http:"+srv.URL+"/|not-in-body")
	headers := []httpHeader{
		{Name: "A-Short", Value: short},
		{Name: "B-Long", Value: long},
	}
	_, err := chk.Run(context.Background(), new(fakeEnv), testTarget(httpHost(t, srv.URL), headers))
	if err == nil {
		t.Fatal("expected body mismatch")
	}
	msg := err.Error()
	if strings.Contains(msg, "secretish") || strings.Contains(msg, "xx-") {
		t.Fatalf("error contains a header value: %s", msg)
	}
	if !strings.Contains(msg, "[header]") {
		t.Fatalf("error %s", msg)
	}
	if headers[0].Name != "A-Short" || headers[1].Name != "B-Long" {
		t.Fatalf("headers reordered: %+v", headers)
	}
}

func TestHTTPBodyExcerptRedactsOverlappingValues(t *testing.T) {
	t.Parallel()
	const short = "abc-def"
	const long = "def-ghi-jkl"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "abc-def-ghi-jkl")
	}))
	t.Cleanup(srv.Close)
	chk := mustHTTP(t, "http:"+srv.URL+"/|not-in-body")
	headers := []httpHeader{
		{Name: "A-Short", Value: short},
		{Name: "B-Long", Value: long},
	}
	_, err := chk.Run(context.Background(), new(fakeEnv), testTarget(httpHost(t, srv.URL), headers))
	if err == nil {
		t.Fatal("expected body mismatch")
	}
	msg := err.Error()
	if !strings.Contains(msg, "[header]") {
		t.Fatalf("error %s", msg)
	}
	if strings.Contains(msg, "abc") || strings.Contains(msg, "jkl") {
		t.Fatalf("error contains a header fragment: %s", msg)
	}
	for _, value := range []string{short, long} {
		for i := 0; i+4 <= len(value); i++ {
			part := value[i : i+4]
			if strings.Contains(msg, part) {
				t.Fatalf("error contains %q: %s", part, msg)
			}
		}
	}
}

func TestHTTPHeaderRejections(t *testing.T) {
	t.Parallel()
	const secret = "hdr-secret-value"
	httpCheck := []string{"http:http://10.20.0.50/"}
	cases := []struct {
		name    string
		headers map[string]string
		checks  []string
		want    []string
	}{
		{
			name: "bad name", checks: httpCheck,
			headers: map[string]string{"Bad Name": secret},
			want:    []string{"Bad Name", "invalid"},
		},
		{
			name: "empty", checks: httpCheck,
			headers: map[string]string{"Accept": ""},
			want:    []string{"Accept", "empty value"},
		},
		{
			name: "placeholder", checks: httpCheck,
			headers: map[string]string{"X-Tail-Watch-Probe": redactedHeaderValue},
			want:    []string{"X-Tail-Watch-Probe", redactedHeaderValue, "placeholder"},
		},
		{
			name: "invalid value", checks: httpCheck,
			headers: map[string]string{"Accept": secret + "\nbad"},
			want:    []string{"Accept", "invalid value"},
		},
		{
			name: "host", checks: httpCheck,
			headers: map[string]string{"Host": "admin internal"},
			want:    []string{"Host", "valid host"},
		},
		{
			name: "duplicate", checks: httpCheck,
			headers: map[string]string{"X-A": secret, "x-a": "other-" + secret},
			want:    []string{"X-A", "x-a", "duplicates"},
		},
		{
			name: "auth", checks: httpCheck,
			headers: map[string]string{"X-Auth": secret},
			want:    []string{"X-Auth", "credential", "non-secret"},
		},
		{
			name: "authorization", checks: httpCheck,
			headers: map[string]string{"Authorization": "Bearer abc"},
			want:    []string{"Authorization"},
		},
		{
			name: "proxy-authorization", checks: httpCheck,
			headers: map[string]string{"Proxy-Authorization": secret},
			want:    []string{"Proxy-Authorization"},
		},
		{
			name: "cookie", checks: httpCheck,
			headers: map[string]string{"Cookie": secret},
			want:    []string{"Cookie", "credential"},
		},
		{
			name: "token", checks: httpCheck,
			headers: map[string]string{"X-Token": secret},
			want:    []string{"X-Token", "credential"},
		},
		{
			name: "secret", checks: httpCheck,
			headers: map[string]string{"X-Secret": secret},
			want:    []string{"X-Secret", "credential"},
		},
		{
			name: "passw", checks: httpCheck,
			headers: map[string]string{"X-Passwd": secret},
			want:    []string{"X-Passwd", "credential"},
		},
		{
			name: "key", checks: httpCheck,
			headers: map[string]string{"X-Api-Key": secret},
			want:    []string{"X-Api-Key", "credential"},
		},
		{
			name: "session", checks: httpCheck,
			headers: map[string]string{"X-Session": secret},
			want:    []string{"X-Session", "credential"},
		},
		{
			name: "credential", checks: httpCheck,
			headers: map[string]string{"X-Credential": secret},
			want:    []string{"X-Credential", "credential"},
		},
		{
			name: "content-length", checks: httpCheck,
			headers: map[string]string{"Content-Length": secret},
			want:    []string{"Content-Length", "framing"},
		},
		{
			name: "transfer-encoding", checks: httpCheck,
			headers: map[string]string{"Transfer-Encoding": secret},
			want:    []string{"Transfer-Encoding", "framing"},
		},
		{
			name: "connection", checks: httpCheck,
			headers: map[string]string{"Connection": secret},
			want:    []string{"Connection", "framing"},
		},
		{
			name: "keep-alive", checks: httpCheck,
			headers: map[string]string{"Keep-Alive": secret},
			want:    []string{"Keep-Alive", "framing"},
		},
		{
			name: "proxy-connection", checks: httpCheck,
			headers: map[string]string{"Proxy-Connection": secret},
			want:    []string{"Proxy-Connection", "framing"},
		},
		{
			name: "te", checks: httpCheck,
			headers: map[string]string{"TE": secret},
			want:    []string{"TE", "framing"},
		},
		{
			name: "trailer", checks: httpCheck,
			headers: map[string]string{"Trailer": secret},
			want:    []string{"Trailer", "framing"},
		},
		{
			name: "upgrade", checks: httpCheck,
			headers: map[string]string{"Upgrade": secret},
			want:    []string{"Upgrade", "framing"},
		},
		{
			name: "expect", checks: httpCheck,
			headers: map[string]string{"Expect": secret},
			want:    []string{"Expect", "framing"},
		},
		{
			name: "accept-encoding", checks: httpCheck,
			headers: map[string]string{"Accept-Encoding": "gzip"},
			want:    []string{"Accept-Encoding", "disables response decompression"},
		},
		{
			name: "no http check", headers: map[string]string{"Accept": secret}, checks: []string{"tcp:443"},
			want: []string{"http_headers", "http: check"},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := rawWith(rawT("nas", "10.20.0.50", tt.checks...), func(r *rawTarget) {
				r.HTTPHeaders = tt.headers
			})
			_, errs := resolveTargets([]rawTarget{rt}, targetRules{base: builtinTiming(), localOnly: false}, nil)
			if len(errs) == 0 {
				t.Fatal("accepted")
			}
			assertHeaderRejected(t, errors.Join(errs...).Error(), tt.want, tt.headers)
		})
	}
}

func assertHeaderRejected(t *testing.T, msg string, want []string, headers map[string]string) {
	t.Helper()
	if !strings.Contains(msg, "targets[0].http_headers: target nas:") {
		t.Fatalf("prefix: %s", msg)
	}
	for _, part := range want {
		if !strings.Contains(msg, part) {
			t.Errorf("missing %q in %s", part, msg)
		}
	}
	for _, value := range headers {
		if value != "" && value != redactedHeaderValue && strings.Contains(msg, value) {
			t.Fatalf("error contains the header value: %s", msg)
		}
	}
}

func mustHTTP(t *testing.T, s string) httpCheck {
	t.Helper()
	c, err := parseCheck(s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	h, ok := c.(httpCheck)
	if !ok {
		t.Fatalf("%T", c)
	}
	return h
}

func assertLegacyRejects(t *testing.T, s string) {
	t.Helper()
	if err := legacyHTTPParse(s); err == nil {
		t.Fatalf("legacy parser accepted %q", s)
	}
}

// legacyHTTPParse is the pre-options algorithm: cut on the first pipe, then
// require an http or https URL with a host.
func legacyHTTPParse(s string) error {
	rest := strings.TrimPrefix(s, "http:")
	urlPart, _, _ := strings.Cut(rest, "|")
	u, err := url.Parse(urlPart)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid HTTP URL %q", urlPart)
	}
	return nil
}

func testTarget(addr string, headers []httpHeader) *Target {
	return &Target{
		Name: "", Addr: addr, Site: "", Severity: "", Route: "", Parent: "",
		InsecureTLS: false, HTTPHeaders: headers,
		Interval: 0, Timeout: 0, FailThreshold: 0, RecoverThreshold: 0,
		FlapLimit: 0, FlapWindow: 0, Network: "", Checks: nil,
		Implicit: false, Dynamic: false, StableID: "", NodeID: 0,
	}
}
