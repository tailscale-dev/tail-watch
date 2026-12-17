package main

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func checkRow(typ string, overrides map[string]string) map[string]string {
	row := map[string]string{
		"type": typ, "scheme": "http", "port": "", "path": "/", "text": "", "raw": "",
		"window": "", "severity": "", "status": "", "method": "GET",
		"name": "", "rrtype": "A", "expect": "",
	}
	maps.Copy(row, overrides)
	return row
}

// runAppJSBlock evaluates one pure block of app.js, from startMark up to but
// not including endMark, followed by tail. It skips when neither bun nor node
// is installed.
func runAppJSBlock(t *testing.T, startMark, endMark, tail string) []byte {
	t.Helper()
	runtime, err := exec.LookPath("bun")
	if err != nil {
		if runtime, err = exec.LookPath("node"); err != nil {
			t.Skip("neither bun nor node is installed")
		}
	}
	src, err := os.ReadFile("ui/app.js")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	start := strings.Index(text, startMark)
	end := strings.Index(text, endMark)
	if start < 0 || end < start {
		t.Fatalf("block %q not found in app.js", startMark)
	}
	out, err := exec.CommandContext(t.Context(), runtime, "-e", text[start:end]+"\n"+tail+"\n").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return out
}

// runCheckConversion evaluates the check conversion block of app.js followed
// by tail under bun or node and returns what tail printed.
func runCheckConversion(t *testing.T, tail string) []byte {
	t.Helper()
	return runAppJSBlock(t, "// --- check conversion", "// --- end check conversion ---", tail)
}

type testCase struct {
	Fn   string            `json:"fn"`
	Addr string            `json:"addr"`
	Row  map[string]string `json:"row,omitempty"`
	S    string            `json:"s,omitempty"`
	want any
}

func toCase(addr string, row map[string]string, want string) testCase {
	return testCase{Fn: "to", Addr: addr, Row: row, S: "", want: want}
}

func fromCase(addr, s string, want map[string]string) testCase {
	return testCase{Fn: "from", Addr: addr, Row: nil, S: s, want: want}
}

// TestUICheckConversion runs checkToString and checkFromString from app.js
// under bun or node, so the row-to-string rules are checked without a browser.
func TestUICheckConversion(t *testing.T) {
	t.Parallel()
	tests := []testCase{
		toCase("", checkRow("icmp", nil), "icmp"),
		toCase("", checkRow("tsping", nil), "tsping"),
		toCase("", checkRow("tcp", map[string]string{"port": " 445 "}), "tcp:445"),
		toCase("", checkRow("tls", map[string]string{"port": " 443 "}), "tls:443"),
		toCase("", checkRow("tls", map[string]string{"port": "443", "window": " 14d "}), "tls:443|14d"),
		toCase(
			"",
			checkRow("tls", map[string]string{"port": "443", "window": "3d", "severity": "page"}),
			"tls:443|3d|page",
		),
		toCase("", checkRow("tls", map[string]string{"port": "443", "severity": "warn"}), "tls:443|7d|warn"),
		toCase("", checkRow("key-expiry", nil), "key-expiry"),
		toCase("", checkRow("key-expiry", map[string]string{"window": " 14d "}), "key-expiry:14d"),
		toCase(
			"",
			checkRow("key-expiry", map[string]string{"window": "3d", "severity": "page"}),
			"key-expiry:3d|page",
		),
		toCase("", checkRow("key-expiry", map[string]string{"severity": "warn"}), "key-expiry:7d|warn"),
		toCase("", checkRow("dns", map[string]string{"name": " nas.corp.example "}), "dns:nas.corp.example"),
		toCase(
			"",
			checkRow("dns", map[string]string{"name": "nas.corp.example", "expect": " 10.20.0.50 "}),
			"dns:nas.corp.example|A|10.20.0.50",
		),
		toCase(
			"",
			checkRow("dns", map[string]string{"name": "nas.corp.example", "rrtype": "AAAA"}),
			"dns:nas.corp.example|AAAA",
		),
		toCase(
			"",
			checkRow("dns", map[string]string{"name": "nas.corp.example", "rrtype": "AAAA", "expect": "fd00::50"}),
			"dns:nas.corp.example|AAAA|fd00::50",
		),
		toCase("", checkRow("tcp", nil), "tcp:"),
		toCase(
			"10.20.0.50",
			checkRow("http", map[string]string{"scheme": "https", "port": "5001", "text": "DSM"}),
			"http:https://10.20.0.50:5001/|DSM",
		),
		toCase("fd7a:115c:a1e0::1", checkRow("http", nil), "http:http://[fd7a:115c:a1e0::1]/"),
		toCase("[fd7a::1]", checkRow("http", nil), "http:http://[fd7a::1]/"),
		toCase("nas2", checkRow("http", map[string]string{"path": "status"}), "http:http://nas2/status"),
		toCase("nas", checkRow("http", map[string]string{"path": ""}), "http:http://nas/"),
		toCase("nas", checkRow("http", map[string]string{"text": "a|b"}), "http:http://nas/|a|b"),
		toCase(
			"10.20.0.50",
			checkRow("http", map[string]string{
				"scheme": "https", "path": "/admin", "status": "302,401", "method": "HEAD",
			}),
			"http:status=302,401 method=HEAD https://10.20.0.50/admin",
		),
		toCase(
			"10.20.0.50",
			checkRow("http", map[string]string{"scheme": "https", "status": "401", "method": "GET"}),
			"http:status=401 https://10.20.0.50/",
		),
		toCase("", checkRow("custom", map[string]string{"raw": " snmp:1 "}), "snmp:1"),

		fromCase("", "icmp", checkRow("icmp", nil)),
		fromCase("", "tsping", checkRow("tsping", nil)),
		fromCase("", "tcp:445", checkRow("tcp", map[string]string{"port": "445"})),
		fromCase("", "tcp:70000", checkRow("tcp", map[string]string{"port": "70000"})),
		fromCase("", "tcp:x", checkRow("custom", map[string]string{"raw": "tcp:x"})),
		fromCase("", "tls:443", checkRow("tls", map[string]string{"port": "443"})),
		fromCase(
			"",
			"tls:443|14d|warn",
			checkRow("tls", map[string]string{"port": "443", "window": "14d", "severity": "warn"}),
		),
		fromCase("", "tls:443|36h", checkRow("tls", map[string]string{"port": "443", "window": "36h"})),
		fromCase("", "tls:443||warn", checkRow("custom", map[string]string{"raw": "tls:443||warn"})),
		fromCase("", "tls:443|2w", checkRow("custom", map[string]string{"raw": "tls:443|2w"})),
		fromCase("", "key-expiry", checkRow("key-expiry", nil)),
		fromCase(
			"",
			"key-expiry:14d|warn",
			checkRow("key-expiry", map[string]string{"window": "14d", "severity": "warn"}),
		),
		fromCase("", "key-expiry:36h", checkRow("key-expiry", map[string]string{"window": "36h"})),
		fromCase("", "key-expiry:|warn", checkRow("custom", map[string]string{"raw": "key-expiry:|warn"})),
		fromCase("", "key-expiry:2w", checkRow("custom", map[string]string{"raw": "key-expiry:2w"})),
		fromCase("", "dns:nas.corp.example", checkRow("dns", map[string]string{"name": "nas.corp.example"})),
		fromCase(
			"",
			"dns:nas.corp.example|A|10.20.0.50",
			checkRow("dns", map[string]string{"name": "nas.corp.example", "expect": "10.20.0.50"}),
		),
		fromCase(
			"",
			"dns:nas.corp.example|AAAA",
			checkRow("dns", map[string]string{"name": "nas.corp.example", "rrtype": "AAAA"}),
		),
		fromCase(
			"",
			"dns:nas.corp.example|AAAA|fd00::50",
			checkRow("dns", map[string]string{"name": "nas.corp.example", "rrtype": "AAAA", "expect": "fd00::50"}),
		),
		fromCase(
			"",
			"dns:nas.corp.example|aaaa",
			checkRow("custom", map[string]string{"raw": "dns:nas.corp.example|aaaa"}),
		),
		fromCase(
			"",
			"dns:nas.corp.example|A",
			checkRow("custom", map[string]string{"raw": "dns:nas.corp.example|A"}),
		),
		fromCase(
			"",
			"dns:nas.corp.example|MX",
			checkRow("custom", map[string]string{"raw": "dns:nas.corp.example|MX"}),
		),
		fromCase("", "snmp:1", checkRow("custom", map[string]string{"raw": "snmp:1"})),
		fromCase(
			"10.20.0.50",
			"http:https://10.20.0.50:5001/|DSM",
			checkRow("http", map[string]string{"scheme": "https", "port": "5001", "text": "DSM"}),
		),
		fromCase("nas", "http:http://nas:80/", checkRow("http", map[string]string{"port": "80"})),
		fromCase("nas", "http:http://NAS./x", checkRow("http", map[string]string{"path": "/x"})),
		fromCase("nas", "http:http://nas", checkRow("http", map[string]string{"path": ""})),
		fromCase("fd7a:115c:a1e0::1", "http:http://[fd7a:115c:a1e0::1]/", checkRow("http", nil)),
		fromCase(
			"nas.lab",
			"http:http://other.lab/",
			checkRow("custom", map[string]string{"raw": "http:http://other.lab/"}),
		),
		fromCase("nas", "http:http://nas/#frag", checkRow("custom", map[string]string{"raw": "http:http://nas/#frag"})),
		fromCase("nas", "ftp:nas", checkRow("custom", map[string]string{"raw": "ftp:nas"})),
		fromCase(
			"10.20.0.50",
			"http:status=401 method=HEAD https://10.20.0.50/admin",
			checkRow("http", map[string]string{"scheme": "https", "path": "/admin", "status": "401", "method": "HEAD"}),
		),
		fromCase(
			"10.20.0.50",
			"http:method=HEAD https://10.20.0.50/",
			checkRow("http", map[string]string{"scheme": "https", "method": "HEAD"}),
		),
		fromCase(
			"h",
			"http:method=HEAD status=401 https://h/",
			checkRow("custom", map[string]string{"raw": "http:method=HEAD status=401 https://h/"}),
		),
		fromCase(
			"h",
			"http:method=GET https://h/",
			checkRow("custom", map[string]string{"raw": "http:method=GET https://h/"}),
		),
	}

	input, err := json.Marshal(tests)
	if err != nil {
		t.Fatal(err)
	}
	out := runCheckConversion(t, "const cases = "+string(input)+
		";\nconsole.log(JSON.stringify(cases.map((c) => c.fn === \"to\" ? checkToString(c.row, c.addr ?? \"\") : checkFromString(c.s, c.addr ?? \"\"))));")
	var got []any
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad output %q: %v", out, err)
	}
	if len(got) != len(tests) {
		t.Fatalf("got %d results, want %d", len(got), len(tests))
	}
	for i, tc := range tests {
		want := tc.want
		if row, ok := want.(map[string]string); ok {
			m := map[string]any{}
			for k, v := range row {
				m[k] = v
			}
			want = m
		}
		if !reflect.DeepEqual(got[i], want) {
			t.Errorf("%s(%q, %q, %v) = %v, want %v", tc.Fn, tc.Addr, tc.S, tc.Row, got[i], want)
		}
	}
}

// Every string a row can express, and every one it cannot, must come back unchanged.
func TestUICheckRoundTrip(t *testing.T) {
	t.Parallel()
	strs := []string{
		"icmp", "tsping", "tcp:445", "tcp:70000", "tls:443", "tls:443|14d", "tls:443|3d|page", "tls:443|2w",
		"key-expiry", "key-expiry:14d", "key-expiry:3d|page", "key-expiry:2w",
		"dns:nas.corp.example", "dns:nas.corp.example|A|10.20.0.50", "dns:nas.corp.example|AAAA",
		"dns:nas.corp.example|AAAA|fd00::50", "dns:nas.corp.example|aaaa", "dns:nas.corp.example|A",
		"snmp:1", "tcp:x",
		"http:https://10.20.0.50:5001/|DSM", "http:http://10.20.0.50/", "http:http://10.20.0.50:80/status?x=1|ok",
		"http:http://other.lab/", "http:http://10.20.0.50/#f",
		"http:status=401 method=HEAD https://10.20.0.50/admin",
		"http:method=HEAD status=401 https://10.20.0.50/",
		"http:method=GET https://10.20.0.50/",
	}
	input, _ := json.Marshal(strs)
	out := runCheckConversion(t, "const s = "+string(input)+
		";\nconsole.log(JSON.stringify(s.map((x) => checkToString(checkFromString(x, \"10.20.0.50\"), \"10.20.0.50\"))));")
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad output %q: %v", out, err)
	}
	for i, want := range strs {
		if got[i] != want {
			t.Errorf("round trip of %q = %q", want, got[i])
		}
	}
}

func TestUIHTTPHeadersText(t *testing.T) {
	t.Parallel()
	out := runAppJSBlock(t, "// --- http headers:", "// --- end http headers ---", `
const cases = [
  headersToText(null),
  headersToText({B: "2", A: "1"}),
  headersFromText("Accept: text/html\n\nX-A: one"),
  headersFromText("no colon"),
  headersFromText("\n: value"),
  headersFromText("  \n"),
  headersFromText("Accept: text/html\naccept: other"),
  headersFromText("Constructor: demo\n__proto__: x"),
];
console.log(JSON.stringify(cases));
`)
	var got []any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad output %q: %v", out, err)
	}
	want := []any{
		"",
		"A: 1\nB: 2",
		map[string]any{"headers": map[string]any{"Accept": "text/html", "X-A": "one"}, "error": ""},
		map[string]any{"headers": nil, "error": "line 1 has no ':'"},
		map[string]any{"headers": nil, "error": "line 2 has an empty header name"},
		map[string]any{"headers": map[string]any{}, "error": ""},
		map[string]any{"headers": nil, "error": "line 2 repeats header accept"},
		map[string]any{"headers": map[string]any{"Constructor": "demo", "__proto__": "x"}, "error": ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}
