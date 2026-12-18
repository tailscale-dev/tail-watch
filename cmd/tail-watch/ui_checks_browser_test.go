package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

func choose(t *testing.T, sel playwright.Locator, value string) {
	t.Helper()
	values := []string{value}
	if _, err := sel.SelectOption(playwright.SelectOptionValues{
		ValuesOrLabels: nil, Values: &values, Indexes: nil, Labels: nil, Elements: nil,
	}); err != nil {
		t.Fatal(err)
	}
}

func checkRowLoc(page playwright.Page, i int) playwright.Locator {
	return page.Locator(".check-row").Nth(i)
}

func countOf(t *testing.T, loc playwright.Locator) int {
	t.Helper()
	n, err := loc.Count()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// addCheck appends a row of the given type and returns its index.
func addCheck(t *testing.T, page playwright.Page, kind string) int {
	t.Helper()
	if err := page.Locator("#add-check").Click(); err != nil {
		t.Fatal(err)
	}
	i := countOf(t, page.Locator(".check-row")) - 1
	if kind != "icmp" {
		choose(t, checkRowLoc(page, i).Locator(".check-type"), kind)
	}
	return i
}

func fillRow(t *testing.T, page playwright.Page, i int, field, value string) {
	t.Helper()
	if err := checkRowLoc(page, i).Locator(".check-" + field).Fill(value); err != nil {
		t.Fatal(err)
	}
}

func startAdd(t *testing.T, page playwright.Page, name, addr string) {
	t.Helper()
	if err := page.Locator("#add").Click(); err != nil {
		t.Fatal(err)
	}
	fill(t, page, "#f-name", name)
	fill(t, page, "#f-addr", addr)
}

func save(t *testing.T, page playwright.Page) {
	t.Helper()
	if err := page.Locator("#save").Click(); err != nil {
		t.Fatal(err)
	}
}

// stubProbe answers POST /api/v1/probe with body as the results list, so a
// save is gated on a scripted probe instead of real network checks. body is
// a pointer so a test can change the answer between saves.
func stubProbe(t *testing.T, page playwright.Page, body *string) {
	t.Helper()
	if err := page.Route("**/api/v1/probe", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status:      new(200),
			ContentType: new("application/json"),
			Body:        `{"results":` + *body + `}`,
			Headers:     nil,
			Path:        nil,
			Response:    nil,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

const probeOK = `[{"check":"icmp","ok":true,"latency_ms":1}]`

// savedChecks reads a monitor's stored checks from the API, or nil if absent.
func savedChecks(t *testing.T, page playwright.Page, name string) []string {
	t.Helper()
	raw, err := page.Evaluate(`fetch("/api/v1/targets").then((r) => r.text())`)
	if err != nil {
		t.Fatal(err)
	}
	var list []struct {
		Name   string   `json:"name"`
		Checks []string `json:"checks"`
	}
	if err = json.Unmarshal([]byte(raw.(string)), &list); err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		if m.Name == name {
			return m.Checks
		}
	}
	return nil
}

func wantSaved(t *testing.T, page playwright.Page, name string, want ...string) {
	t.Helper()
	if err := page.Locator("#banner").WaitFor(); err != nil {
		t.Fatal(err)
	}
	if got := savedChecks(t, page, name); !slices.Equal(got, want) {
		t.Errorf("checks of %s = %v, want %v", name, got, want)
	}
}

func fieldError(t *testing.T, page playwright.Page) string {
	t.Helper()
	loc := page.Locator(`.field[data-field="checks"] > .error`)
	if err := loc.WaitFor(); err != nil {
		t.Fatal(err)
	}
	txt, err := loc.TextContent()
	if err != nil {
		t.Fatal(err)
	}
	return txt
}

func TestUIBrowserChecksStartEmpty(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	if err := page.Locator("#add").Click(); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, page.Locator(".check-row")); n != 0 {
		t.Errorf("%d check rows on a new form", n)
	}
	if visible, _ := page.Locator("#add-check").IsVisible(); !visible {
		t.Error("Add check is not visible")
	}
}

func TestUIBrowserEmptyChecksFailThenCheckSucceeds(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "lab-nas", "lab-nas")

	save(t, page)
	if msg := fieldError(t, page); !strings.Contains(msg, "checks must not be empty") {
		t.Errorf("empty save error = %q", msg)
	}
	if got := savedChecks(t, page, "lab-nas"); got != nil {
		t.Fatalf("empty save created a monitor with checks %v", got)
	}

	probe := probeOK
	stubProbe(t, page, &probe)
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "445")
	save(t, page)
	wantSaved(t, page, "lab-nas", "tcp:445")
}

func TestUIBrowserRemoveCheckRow(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "lab-nas", "lab-nas")
	addCheck(t, page, "icmp")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "445")

	if err := page.Locator(`button[aria-label="Remove check 1"]`).Click(); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, page.Locator(".check-row")); n != 1 {
		t.Fatalf("%d rows after removing one of two", n)
	}
	save(t, page)
	wantSaved(t, page, "lab-nas", "tcp:445")
}

func TestUIBrowserIncompleteRowReportedOnItsRow(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "lab-nas", "lab-nas")
	addCheck(t, page, "icmp")
	addCheck(t, page, "tcp")
	save(t, page)

	if err := checkRowLoc(page, 1).Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	msg, _ := checkRowLoc(page, 1).Locator(".check-error").TextContent()
	if !strings.Contains(msg, "invalid TCP port") {
		t.Errorf("row 2 error = %q", msg)
	}
	if n := countOf(t, page.Locator(".check-row.invalid")); n != 1 {
		t.Errorf("%d rows marked invalid, want 1", n)
	}
	if cls, _ := checkRowLoc(page, 0).GetAttribute("class"); strings.Contains(cls, "invalid") {
		t.Error("the ICMP row is marked invalid")
	}
	if got := savedChecks(t, page, "lab-nas"); got != nil {
		t.Errorf("rejected save created %v", got)
	}
}

func TestUIBrowserHTTPRowBuildsURLFromAddress(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, addr string
		scheme     string
		port, path string
		text       string
		want       string
	}{
		{"full", "10.20.0.50", "https", "5001", "/", "DSM", "http:https://10.20.0.50:5001/|DSM"},
		{"ipv6", "fd7a:115c:a1e0::1", "http", "", "/", "", "http:http://[fd7a:115c:a1e0::1]/"},
		{"path without slash", "10.20.0.50", "http", "", "status", "", "http:http://10.20.0.50/status"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			page := uiPage(t, uiPeers())
			probe := probeOK
			stubProbe(t, page, &probe)
			startAdd(t, page, "web", tc.addr)
			i := addCheck(t, page, "http")
			row := checkRowLoc(page, i)
			choose(t, row.Locator(".check-scheme"), tc.scheme)
			fillRow(t, page, i, "port", tc.port)
			fillRow(t, page, i, "path", tc.path)
			fillRow(t, page, i, "text", tc.text)
			save(t, page)
			wantSaved(t, page, "web", tc.want)
		})
	}
}

func TestUIBrowserHTTPHostFollowsAddressChange(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "web", "nas")
	addCheck(t, page, "http")
	fill(t, page, "#f-addr", "nas2")
	save(t, page)
	wantSaved(t, page, "web", "http:http://nas2/")
}

func TestUIBrowserEditShowsRowsAndKeepsThem(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "web", "10.20.0.50")
	addCheck(t, page, "icmp")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "445")
	j := addCheck(t, page, "http")
	choose(t, checkRowLoc(page, j).Locator(".check-scheme"), "https")
	fillRow(t, page, j, "port", "5001")
	fillRow(t, page, j, "text", "DSM")
	save(t, page)
	wantSaved(t, page, "web", "icmp", "tcp:445", "http:https://10.20.0.50:5001/|DSM")

	if err := page.Locator(`button[aria-label="Edit web"]`).Click(); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, page.Locator(".check-row")); n != 3 {
		t.Fatalf("%d rows on edit, want 3", n)
	}
	for i, want := range []string{"icmp", "tcp", "http"} {
		got, err := checkRowLoc(page, i).Locator(".check-type").InputValue()
		if err != nil || got != want {
			t.Errorf("row %d type = %q (%v), want %q", i+1, got, err, want)
		}
	}
	if got, _ := checkRowLoc(page, 1).Locator(".check-port").InputValue(); got != "445" {
		t.Errorf("TCP port = %q", got)
	}
	if got, _ := checkRowLoc(page, 2).Locator(".check-scheme").InputValue(); got != "https" {
		t.Errorf("HTTP scheme = %q", got)
	}
	if got, _ := checkRowLoc(page, 2).Locator(".check-text").InputValue(); got != "DSM" {
		t.Errorf("HTTP text = %q", got)
	}
}

// A stored check the rows cannot express comes from a hand-edited
// targets.json, which the API would refuse to create, so the list is stubbed.
func TestUIBrowserCustomRowKeepsUnparseableCheck(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	stored := `[{"name":"old","addr":"nas.lab","site":"","severity":"page","parent":"","insecure_tls":false,
"interval":"30s","timeout":"5s","fail_threshold":3,"recover_threshold":2,"flap_limit":4,"flap_window":"15m0s",
"network":"tailnet","checks":["snmp:1","http:http://other.lab/"],"source":"ui","readonly":false,"state":"UP",
"definition":{"name":"old","addr":"nas.lab","checks":["snmp:1","http:http://other.lab/"]}}]`
	if err := page.Route("**/api/v1/targets", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status: new(200), ContentType: new("application/json"), Body: stored,
			Headers: nil, Path: nil, Response: nil,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	if err := page.Locator(`button[aria-label="Edit old"]`).Click(); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"snmp:1", "http:http://other.lab/"} {
		row := checkRowLoc(page, i)
		if typ, _ := row.Locator(".check-type").InputValue(); typ != "custom" {
			t.Errorf("row %d type = %q, want custom", i+1, typ)
		}
		if raw, _ := row.Locator(".check-raw").InputValue(); raw != want {
			t.Errorf("row %d raw = %q, want %q", i+1, raw, want)
		}
	}
	if err := page.Locator("#check").Click(); err != nil {
		t.Fatal(err)
	}
	if err := checkRowLoc(page, 0).Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	msg, _ := checkRowLoc(page, 0).Locator(".check-error").TextContent()
	if !strings.Contains(msg, "unknown check type") {
		t.Errorf("row 1 error = %q", msg)
	}
}

// An edited tls:443 is a TLS certificate row with its port, not a custom string.
func TestUIBrowserTLS(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	stored := `[{"name":"old","addr":"nas.lab","site":"","severity":"page","parent":"","insecure_tls":false,
"interval":"30s","timeout":"5s","fail_threshold":3,"recover_threshold":2,"flap_limit":4,"flap_window":"15m0s",
"network":"tailnet","checks":["tls:443"],"source":"ui","readonly":false,"state":"UP",
"definition":{"name":"old","addr":"nas.lab","checks":["tls:443"]}}]`
	if err := page.Route("**/api/v1/targets", func(r playwright.Route) {
		_ = r.Fulfill(playwright.RouteFulfillOptions{
			Status: new(200), ContentType: new("application/json"), Body: stored,
			Headers: nil, Path: nil, Response: nil,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	if err := page.Locator(`button[aria-label="Edit old"]`).Click(); err != nil {
		t.Fatal(err)
	}
	row := checkRowLoc(page, 0)
	if typ, err := row.Locator(".check-type").InputValue(); err != nil || typ != "tls" {
		t.Fatalf("type = %q (%v), want tls", typ, err)
	}
	if port, err := row.Locator(".check-port").InputValue(); err != nil || port != "443" {
		t.Fatalf("port = %q (%v), want 443", port, err)
	}
}

func TestUIBrowserCheckRowsAreNamedForAssistiveTech(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "lab-nas", "lab-nas")
	addCheck(t, page, "tcp")
	for _, label := range []string{"Check 1", "Check 1 type", "Check 1 port", "Remove check 1"} {
		if n := countOf(
			t,
			page.GetByLabel(label, playwright.PageGetByLabelOptions{Exact: new(true)}),
		); n != 1 {
			t.Errorf("%d elements labelled %q, want 1", n, label)
		}
	}
}

func TestUIBrowserDuplicateRowReportedOnSecondRow(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "lab-nas", "lab-nas")
	addCheck(t, page, "icmp")
	addCheck(t, page, "icmp")
	save(t, page)

	if err := checkRowLoc(page, 1).Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	if msg, _ := checkRowLoc(page, 1).Locator(".check-error").TextContent(); !strings.Contains(msg, "duplicate check") {
		t.Errorf("row 2 error = %q", msg)
	}
	if n := countOf(t, page.Locator(".check-row.invalid")); n != 1 {
		t.Errorf("%d rows marked invalid, want 1", n)
	}
}

// probeTCPRefused is a probe answer whose only check was refused.
const probeTCPRefused = `[{"check":"tcp:443","ok":false,"latency_ms":3,` +
	`"error":"dial tcp 10.0.0.9:443: connect: connection refused"}]`

// probeDialogWait waits for the probe confirmation dialog to open.
func probeDialogWait(t *testing.T, page playwright.Page) {
	t.Helper()
	if err := page.Locator("#probe-confirm[open]").WaitFor(); err != nil {
		t.Fatal(err)
	}
}

func TestUIBrowserProbeGateSavesOnPass(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	var consoleErrs []string
	page.OnConsole(func(m playwright.ConsoleMessage) {
		if m.Type() == "error" {
			consoleErrs = append(consoleErrs, m.Text())
		}
	})
	if _, err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "lab-nas", "lab-nas")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "445")
	save(t, page)
	wantSaved(t, page, "lab-nas", "tcp:445")
	if n := countOf(t, page.Locator("#probe-confirm[open]")); n != 0 {
		t.Error("the confirmation opened for a passing probe")
	}
	if len(consoleErrs) > 0 {
		t.Errorf("console errors: %v", consoleErrs)
	}
}

func TestUIBrowserProbeGateConfirmSavesAnyway(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeTCPRefused
	stubProbe(t, page, &probe)
	startAdd(t, page, "lab-nas", "10.0.0.9")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "443")
	save(t, page)

	probeDialogWait(t, page)
	listed, listErr := page.Locator("#probe-failures").TextContent()
	if listErr != nil {
		t.Fatal(listErr)
	}
	if !strings.Contains(listed, "tcp:443") || !strings.Contains(listed, "connection refused") {
		t.Errorf("failures = %q", listed)
	}
	if got := savedChecks(t, page, "lab-nas"); got != nil {
		t.Fatalf("an unconfirmed save created %v", got)
	}
	if err := page.Locator("#probe-confirm-yes").Click(); err != nil {
		t.Fatal(err)
	}
	wantSaved(t, page, "lab-nas", "tcp:443")
}

func TestUIBrowserProbeGateDeclineKeepsForm(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeTCPRefused
	stubProbe(t, page, &probe)
	startAdd(t, page, "lab-nas", "10.0.0.9")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "443")
	save(t, page)

	probeDialogWait(t, page)
	if err := page.Locator("#probe-confirm-no").Click(); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, page.Locator("#probe-confirm[open]")); n != 0 {
		t.Fatal("the confirmation stayed open after declining")
	}
	wantField(t, page, "#f-name", "lab-nas")
	wantField(t, page, "#f-addr", "10.0.0.9")
	if got, _ := checkRowLoc(page, 0).Locator(".check-port").InputValue(); got != "443" {
		t.Errorf("TCP port = %q, want 443", got)
	}
	if n := countOf(t, page.Locator(".check-row.invalid")); n != 1 {
		t.Fatalf("%d rows marked invalid, want 1", n)
	}
	if msg, _ := checkRowLoc(
		page,
		0,
	).Locator(".check-error").
		TextContent(); !strings.Contains(
		msg,
		"connection refused",
	) {
		t.Errorf("row error = %q", msg)
	}
	if got := savedChecks(t, page, "lab-nas"); got != nil {
		t.Fatalf("a declined save created %v", got)
	}
}

func TestUIBrowserProbeGateEditIsGated(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "lab-nas", "10.0.0.9")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "445")
	save(t, page)
	wantSaved(t, page, "lab-nas", "tcp:445")

	if err := page.Locator(`button[aria-label="Edit lab-nas"]`).Click(); err != nil {
		t.Fatal(err)
	}
	fillRow(t, page, 0, "port", "443")
	probe = probeTCPRefused
	save(t, page)

	probeDialogWait(t, page)
	if err := page.Locator("#probe-confirm-yes").Click(); err != nil {
		t.Fatal(err)
	}
	wantSaved(t, page, "lab-nas", "tcp:443")
}

func TestUIBrowserCheckShowsProbeResults(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := `[{"check":"icmp","ok":true,"latency_ms":12},` +
		`{"check":"tcp:443","ok":false,"latency_ms":3,"error":"connection refused"}]`
	stubProbe(t, page, &probe)
	startAdd(t, page, "lab-nas", "10.0.0.9")
	addCheck(t, page, "icmp")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "443")

	if err := page.Locator("#check").Click(); err != nil {
		t.Fatal(err)
	}
	result := page.Locator("#check-result")
	if err := result.WaitFor(); err != nil {
		t.Fatal(err)
	}
	text, err := result.TextContent()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "icmp: ok (12 ms)") {
		t.Errorf("passing check missing its latency: %q", text)
	}
	if !strings.Contains(text, "tcp:443: failed (connection refused)") {
		t.Errorf("failing check missing its error: %q", text)
	}
	for line, want := range map[string]string{"icmp: ok": "ok", "tcp:443: failed": "failed"} {
		loc := result.Locator("span", playwright.LocatorLocatorOptions{
			Has: nil, HasNot: nil, HasNotText: nil, HasText: line,
		})
		if cls, _ := loc.GetAttribute("class"); cls != want {
			t.Errorf("%q line class = %q, want %q", line, cls, want)
		}
	}
	if got := savedChecks(t, page, "lab-nas"); got != nil {
		t.Fatalf("the check control saved %v", got)
	}
}

// recordTargetWrites counts the create and replace requests the page sends.
func recordTargetWrites(page playwright.Page) *atomic.Int32 {
	var n atomic.Int32
	page.OnRequest(func(r playwright.Request) {
		if strings.Contains(r.URL(), "/api/v1/targets") && r.Method() != http.MethodGet {
			n.Add(1)
		}
	})
	return &n
}

func TestUIBrowserProbeUnreachableSavesNothing(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	if err := page.Route("**/api/v1/probe", func(r playwright.Route) { _ = r.Abort() }); err != nil {
		t.Fatal(err)
	}
	writes := recordTargetWrites(page)
	startAdd(t, page, "lab-nas", "10.0.0.9")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "443")
	save(t, page)

	formError := page.Locator("#form-error")
	if err := formError.WaitFor(); err != nil {
		t.Fatal(err)
	}
	if msg, _ := formError.TextContent(); !strings.Contains(msg, "Could not reach the collector") {
		t.Errorf("form error = %q", msg)
	}
	if n := countOf(t, page.Locator("#probe-confirm[open]")); n != 0 {
		t.Error("the confirmation opened for a failed probe request")
	}
	if n := writes.Load(); n != 0 {
		t.Errorf("%d target writes after a failed probe request, want 0", n)
	}
}

// The probe is not stubbed: the real handler answers 422 before any check runs.
func TestUIBrowserProbeInvalidShowsRowError(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	writes := recordTargetWrites(page)
	probed := make(chan int, 1)
	page.OnResponse(func(r playwright.Response) {
		if strings.HasSuffix(r.URL(), "/api/v1/probe") {
			select {
			case probed <- r.Status():
			default:
			}
		}
	})
	startAdd(t, page, "lab-nas", "10.0.0.9")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "70000")
	save(t, page)

	select {
	case status := <-probed:
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("probe status = %d, want 422", status)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no probe response")
	}
	row := checkRowLoc(page, i)
	if err := row.Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	if msg, _ := row.Locator(".check-error").TextContent(); !strings.Contains(msg, "invalid TCP port") {
		t.Errorf("row error = %q", msg)
	}
	if n := countOf(t, page.Locator("#probe-confirm[open]")); n != 0 {
		t.Error("the confirmation opened for an invalid definition")
	}
	if n := writes.Load(); n != 0 {
		t.Errorf("%d target writes after a 422 probe, want 0", n)
	}
}

func TestUIBrowserProbeEscapeDeclines(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeTCPRefused
	stubProbe(t, page, &probe)
	startAdd(t, page, "lab-nas", "10.0.0.9")
	i := addCheck(t, page, "tcp")
	fillRow(t, page, i, "port", "443")
	save(t, page)

	probeDialogWait(t, page)
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatal(err)
	}
	if err := page.Locator(".check-row.invalid").WaitFor(); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, page.Locator("#probe-confirm[open]")); n != 0 {
		t.Fatal("the confirmation stayed open after Escape")
	}
	msg, _ := checkRowLoc(page, i).Locator(".check-error").TextContent()
	if !strings.Contains(msg, "connection refused") {
		t.Errorf("row error = %q", msg)
	}
	if got := savedChecks(t, page, "lab-nas"); got != nil {
		t.Fatalf("an escaped confirmation created %v", got)
	}
}

// A TLS row with a window and a severity saves the tiered check string.
func TestUIBrowserTLSWindowAndSeverity(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, window, severity, want string
	}{
		{"default", "", "", "tls:443"},
		{"window", "14d", "", "tls:443|14d"},
		{"window and severity", "3d", "page", "tls:443|3d|page"},
		{"severity alone keeps the default window", "", "warn", "tls:443|7d|warn"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			page := uiPage(t, uiPeers())
			probe := probeOK
			stubProbe(t, page, &probe)
			startAdd(t, page, "web", "10.20.0.50")
			i := addCheck(t, page, "tls")
			fillRow(t, page, i, "port", "443")
			fillRow(t, page, i, "window", tc.window)
			choose(t, checkRowLoc(page, i).Locator(".check-severity"), tc.severity)
			save(t, page)
			wantSaved(t, page, "web", tc.want)
		})
	}
}

// Editing a monitor with tiered TLS checks shows each tier in its fields and
// saves the same strings back.
func TestUIBrowserTLSTiersEditRoundTrip(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "web", "10.20.0.50")
	for _, tier := range [][2]string{{"14d", "warn"}, {"3d", "page"}} {
		i := addCheck(t, page, "tls")
		fillRow(t, page, i, "port", "443")
		fillRow(t, page, i, "window", tier[0])
		choose(t, checkRowLoc(page, i).Locator(".check-severity"), tier[1])
	}
	save(t, page)
	wantSaved(t, page, "web", "tls:443|14d|warn", "tls:443|3d|page")

	if err := page.Locator(`button[aria-label="Edit web"]`).Click(); err != nil {
		t.Fatal(err)
	}
	for i, want := range [][2]string{{"14d", "warn"}, {"3d", "page"}} {
		row := checkRowLoc(page, i)
		if typ, _ := row.Locator(".check-type").InputValue(); typ != "tls" {
			t.Fatalf("row %d type = %q, want tls", i, typ)
		}
		if w, _ := row.Locator(".check-window").InputValue(); w != want[0] {
			t.Errorf("row %d window = %q, want %q", i, w, want[0])
		}
		if s, _ := row.Locator(".check-severity").InputValue(); s != want[1] {
			t.Errorf("row %d severity = %q, want %q", i, s, want[1])
		}
	}
	choose(t, checkRowLoc(page, 1).Locator(".check-severity"), "warn")
	save(t, page)
	want := []string{"tls:443|14d|warn", "tls:443|3d|warn"}
	eventually(t, func() bool { return slices.Equal(savedChecks(t, page, "web"), want) })
}

// A window the collector rejects is reported on its row.
func TestUIBrowserTLSBadWindowReportedOnItsRow(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "web", "10.20.0.50")
	addCheck(t, page, "icmp")
	i := addCheck(t, page, "tls")
	fillRow(t, page, i, "port", "443")
	fillRow(t, page, i, "window", "2w")
	save(t, page)
	row := checkRowLoc(page, i)
	if err := row.Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	if msg, _ := row.Locator(".check-error").TextContent(); !strings.Contains(msg, "invalid TLS window") {
		t.Errorf("row error = %q", msg)
	}
	if got := savedChecks(t, page, "web"); got != nil {
		t.Errorf("rejected save created %v", got)
	}
}

func TestUIBrowserTLSEquivalentRowsRejected(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "web", "10.20.0.50")
	addCheck(t, page, "icmp")
	first := addCheck(t, page, "tls")
	fillRow(t, page, first, "port", "443")
	second := addCheck(t, page, "tls")
	fillRow(t, page, second, "port", "443")
	fillRow(t, page, second, "window", "7d")
	save(t, page)
	row := checkRowLoc(page, second)
	if err := row.Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	msg, _ := row.Locator(".check-error").TextContent()
	if !strings.Contains(msg, `duplicate check "tls:443|7d": it probes the same as "tls:443"`) {
		t.Errorf("row error = %q", msg)
	}
	if n := countOf(t, page.Locator(".check-row.invalid")); n != 1 {
		t.Errorf("%d rows marked invalid, want 1", n)
	}
	if got := savedChecks(t, page, "web"); got != nil {
		t.Errorf("rejected save created %v", got)
	}
}

// A Node key expiry row saves bare, windowed, and tiered check strings.
func TestUIBrowserKeyExpiryWindowAndSeverity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, window, severity, want string
	}{
		{"default", "", "", "key-expiry"},
		{"window", "14d", "", "key-expiry:14d"},
		{"window and severity", "3d", "page", "key-expiry:3d|page"},
		{"severity alone keeps the default window", "", "warn", "key-expiry:7d|warn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			page := uiPage(t, uiPeers())
			probe := probeOK
			stubProbe(t, page, &probe)
			startAdd(t, page, "router", "nyc-router")
			i := addCheck(t, page, "key-expiry")
			fillRow(t, page, i, "window", tc.window)
			choose(t, checkRowLoc(page, i).Locator(".check-severity"), tc.severity)
			save(t, page)
			wantSaved(t, page, "router", tc.want)
		})
	}
}

// Editing a monitor with tiered Node key expiry checks shows each tier and
// saves the updated strings back.
func TestUIBrowserKeyExpiryEditRoundTrip(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "router", "nyc-router")
	for _, tier := range [][2]string{{"14d", "warn"}, {"3d", "page"}} {
		i := addCheck(t, page, "key-expiry")
		fillRow(t, page, i, "window", tier[0])
		choose(t, checkRowLoc(page, i).Locator(".check-severity"), tier[1])
	}
	save(t, page)
	wantSaved(t, page, "router", "key-expiry:14d|warn", "key-expiry:3d|page")

	if err := page.Locator(`button[aria-label="Edit router"]`).Click(); err != nil {
		t.Fatal(err)
	}
	for i, want := range [][2]string{{"14d", "warn"}, {"3d", "page"}} {
		row := checkRowLoc(page, i)
		if typ, _ := row.Locator(".check-type").InputValue(); typ != "key-expiry" {
			t.Fatalf("row %d type = %q, want key-expiry", i, typ)
		}
		if w, _ := row.Locator(".check-window").InputValue(); w != want[0] {
			t.Errorf("row %d window = %q, want %q", i, w, want[0])
		}
		if s, _ := row.Locator(".check-severity").InputValue(); s != want[1] {
			t.Errorf("row %d severity = %q, want %q", i, s, want[1])
		}
	}
	choose(t, checkRowLoc(page, 1).Locator(".check-severity"), "warn")
	save(t, page)
	want := []string{"key-expiry:14d|warn", "key-expiry:3d|warn"}
	eventually(t, func() bool { return slices.Equal(savedChecks(t, page, "router"), want) })
}

// Bad windows and equivalent key-expiry probes report errors on the offending row.
func TestUIBrowserKeyExpiryErrors(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "router", "nyc-router")
	addCheck(t, page, "key-expiry")
	second := addCheck(t, page, "key-expiry")
	fillRow(t, page, second, "window", "2w")
	save(t, page)
	row := checkRowLoc(page, second)
	if err := row.Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	if msg, _ := row.Locator(".check-error").TextContent(); !strings.Contains(msg, "invalid key-expiry window") {
		t.Errorf("row error = %q", msg)
	}
	fillRow(t, page, second, "window", "7d")
	save(t, page)
	if err := row.Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	msg, _ := row.Locator(".check-error").TextContent()
	wantDup := `duplicate check "key-expiry:7d": it probes the same as "key-expiry"`
	if !strings.Contains(msg, wantDup) {
		t.Errorf("dup row error = %q, want %q", msg, wantDup)
	}
}

func TestUIBrowserKeyExpiryNonTailscaleIPRejected(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "nas", "10.20.0.50")
	i := addCheck(t, page, "key-expiry")
	save(t, page)
	row := checkRowLoc(page, i)
	if err := row.Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	if msg, _ := row.Locator(".check-error").TextContent(); !strings.Contains(msg, "non-Tailscale IP") {
		t.Errorf("row error = %q, want non-Tailscale IP", msg)
	}
}

func TestUIBrowserHTTPStatusAndMethod(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "web", "10.20.0.50")
	i := addCheck(t, page, "http")
	choose(t, checkRowLoc(page, i).Locator(".check-scheme"), "https")
	fillRow(t, page, i, "path", "/admin")
	fillRow(t, page, i, "status", "302,401")
	choose(t, checkRowLoc(page, i).Locator(".check-method"), "HEAD")
	save(t, page)
	wantSaved(t, page, "web", "http:status=302,401 method=HEAD https://10.20.0.50/admin")
}

func TestUIBrowserHTTPEditRoundTrip(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "web", "10.20.0.50")
	i := addCheck(t, page, "http")
	ph, phErr := checkRowLoc(page, i).Locator(".check-status").GetAttribute("placeholder")
	if phErr != nil || ph != "2xx,302" {
		t.Errorf("status placeholder = %q (%v)", ph, phErr)
	}
	hint, hintErr := page.Locator(`[data-field="checks"] > .hint`).TextContent()
	if hintErr != nil || !strings.Contains(hint, "accept any status from 200 through 399") {
		t.Errorf("checks hint = %q (%v)", hint, hintErr)
	}
	choose(t, checkRowLoc(page, i).Locator(".check-scheme"), "https")
	fillRow(t, page, i, "path", "/admin")
	fillRow(t, page, i, "status", "401")
	choose(t, checkRowLoc(page, i).Locator(".check-method"), "HEAD")
	save(t, page)
	want := "http:status=401 method=HEAD https://10.20.0.50/admin"
	wantSaved(t, page, "web", want)

	if err := page.Locator(`button[aria-label="Edit web"]`).Click(); err != nil {
		t.Fatal(err)
	}
	row := checkRowLoc(page, 0)
	if status, _ := row.Locator(".check-status").InputValue(); status != "401" {
		t.Errorf("status = %q", status)
	}
	if method, _ := row.Locator(".check-method").InputValue(); method != "HEAD" {
		t.Errorf("method = %q", method)
	}
	if scheme, _ := row.Locator(".check-scheme").InputValue(); scheme != "https" {
		t.Errorf("scheme = %q", scheme)
	}
	if path, _ := row.Locator(".check-path").InputValue(); path != "/admin" {
		t.Errorf("path = %q", path)
	}
	save(t, page)
	wantSaved(t, page, "web", want)
}

func TestUIBrowserHTTPHeadersRoundTrip(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "web", "10.20.0.50")
	addCheck(t, page, "http")
	fill(t, page, "#f-http_headers", "X-Tail-Watch-Probe: demo\nAccept: text/html")
	save(t, page)
	wantSaved(t, page, "web", "http:http://10.20.0.50/")

	raw, err := page.Evaluate(`fetch("/api/v1/targets").then((r) => r.text())`)
	if err != nil {
		t.Fatal(err)
	}
	var list []struct {
		Name        string            `json:"name"`
		HTTPHeaders map[string]string `json:"http_headers"`
	}
	if err = json.Unmarshal([]byte(raw.(string)), &list); err != nil {
		t.Fatal(err)
	}
	var headers map[string]string
	for _, m := range list {
		if m.Name == "web" {
			headers = m.HTTPHeaders
		}
	}
	if headers["Accept"] != "text/html" || headers["X-Tail-Watch-Probe"] != "demo" {
		t.Fatalf("headers %v", headers)
	}

	if err = page.Locator(`button[aria-label="Edit web"]`).Click(); err != nil {
		t.Fatal(err)
	}
	got, err := page.Locator("#f-http_headers").InputValue()
	if err != nil {
		t.Fatal(err)
	}
	if got != "Accept: text/html\nX-Tail-Watch-Probe: demo" {
		t.Errorf("textarea = %q", got)
	}
}

func TestUIBrowserHTTPHeadWithText(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "web", "10.20.0.50")
	i := addCheck(t, page, "http")
	choose(t, checkRowLoc(page, i).Locator(".check-method"), "HEAD")
	fillRow(t, page, i, "text", "ok")
	save(t, page)
	row := checkRowLoc(page, i)
	if err := row.Locator(".check-error").WaitFor(); err != nil {
		t.Fatal(err)
	}
	msg, _ := row.Locator(".check-error").TextContent()
	if !strings.Contains(msg, "body text cannot be used with HEAD") {
		t.Errorf("row error = %q", msg)
	}
	if got := savedChecks(t, page, "web"); got != nil {
		t.Fatalf("saved %v", got)
	}
}

func TestUIBrowserMalformedHTTPHeaderSendsNothing(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "web", "10.20.0.50")
	addCheck(t, page, "http")
	fill(t, page, "#f-http_headers", "Not a header")
	writes := recordTargetWrites(page)
	var probes atomic.Int32
	page.OnRequest(func(r playwright.Request) {
		if r.Method() != http.MethodGet && strings.HasSuffix(r.URL(), "/api/v1/probe") {
			probes.Add(1)
		}
	})
	save(t, page)
	loc := page.Locator(`.field[data-field="http_headers"] > .error`)
	if err := loc.WaitFor(); err != nil {
		t.Fatal(err)
	}
	if msg, _ := loc.TextContent(); !strings.Contains(msg, "line 1") {
		t.Errorf("field error = %q", msg)
	}
	if n := writes.Load(); n != 0 {
		t.Errorf("%d target writes", n)
	}
	if n := probes.Load(); n != 0 {
		t.Errorf("%d probe requests", n)
	}
	if got := savedChecks(t, page, "web"); got != nil {
		t.Fatalf("saved %v", got)
	}
}

func TestUIBrowserHTTPHeaderRejectedByServer(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	startAdd(t, page, "web", "10.20.0.50")
	addCheck(t, page, "http")
	fill(t, page, "#f-http_headers", "Authorization: Bearer abc")
	writes := recordTargetWrites(page)
	save(t, page)
	loc := page.Locator(`.field[data-field="http_headers"] > .error`)
	if err := loc.WaitFor(); err != nil {
		t.Fatal(err)
	}
	msg, _ := loc.TextContent()
	if !strings.Contains(msg, "Authorization") || strings.Contains(msg, "Bearer abc") {
		t.Errorf("field error = %q", msg)
	}
	if n := writes.Load(); n != 0 {
		t.Errorf("%d target writes", n)
	}
	if got := savedChecks(t, page, "web"); got != nil {
		t.Fatalf("saved %v", got)
	}
}

func TestUIBrowserDNSRows(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "nyc-dns", "10.20.0.53")

	plain := addCheck(t, page, "dns")
	fillRow(t, page, plain, "name", "nas.corp.example")

	typed := addCheck(t, page, "dns")
	fillRow(t, page, typed, "name", "nas.corp.example")
	fillRow(t, page, typed, "expect", "10.20.0.50")

	aaaa := addCheck(t, page, "dns")
	fillRow(t, page, aaaa, "name", "nas.corp.example")
	choose(t, checkRowLoc(page, aaaa).Locator(".check-rrtype"), "AAAA")

	save(t, page)
	wantSaved(
		t, page, "nyc-dns",
		"dns:nas.corp.example",
		"dns:nas.corp.example|A|10.20.0.50",
		"dns:nas.corp.example|AAAA",
	)
}

func TestUIBrowserDNSEditRoundTrip(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	startAdd(t, page, "nyc-dns", "10.20.0.53")
	i := addCheck(t, page, "dns")
	fillRow(t, page, i, "name", "nas.corp.example")
	choose(t, checkRowLoc(page, i).Locator(".check-rrtype"), "AAAA")
	fillRow(t, page, i, "expect", "fd00::50")
	save(t, page)
	wantSaved(t, page, "nyc-dns", "dns:nas.corp.example|AAAA|fd00::50")

	if err := page.Locator(`button[aria-label="Edit nyc-dns"]`).Click(); err != nil {
		t.Fatal(err)
	}
	row := checkRowLoc(page, 0)
	if typ, _ := row.Locator(".check-type").InputValue(); typ != "dns" {
		t.Fatalf("type = %q, want dns", typ)
	}
	if name, _ := row.Locator(".check-name").InputValue(); name != "nas.corp.example" {
		t.Errorf("name = %q", name)
	}
	if rr, _ := row.Locator(".check-rrtype").InputValue(); rr != "AAAA" {
		t.Errorf("type = %q, want AAAA", rr)
	}
	if expect, _ := row.Locator(".check-expect").InputValue(); expect != "fd00::50" {
		t.Errorf("expect = %q", expect)
	}
	save(t, page)
	eventually(t, func() bool {
		return slices.Equal(savedChecks(t, page, "nyc-dns"), []string{"dns:nas.corp.example|AAAA|fd00::50"})
	})
}

func TestUIBrowserDNSCustomRows(t *testing.T) {
	t.Parallel()
	page := uiPage(t, uiPeers())
	probe := probeOK
	stubProbe(t, page, &probe)
	raw, err := page.Evaluate(`async () => {
		const res = await fetch("/api/v1/targets", {
			method: "POST",
			headers: {"Content-Type": "application/json"},
			body: JSON.stringify({
				name: "nyc-dns",
				addr: "10.20.0.53",
				checks: ["dns:nas.corp.example|aaaa", "dns:nas.corp.example|A"],
				interval: "15s",
				timeout: "3s",
			}),
		});
		return res.status + " " + await res.text();
	}`)
	if err != nil {
		t.Fatal(err)
	}
	status, _ := raw.(string)
	if !strings.HasPrefix(status, "201") {
		t.Fatalf("seed = %q", status)
	}
	if _, err = page.Reload(); err != nil {
		t.Fatal(err)
	}
	if err = page.Locator(`button[aria-label="Edit nyc-dns"]`).Click(); err != nil {
		t.Fatal(err)
	}
	want := []string{"dns:nas.corp.example|aaaa", "dns:nas.corp.example|A"}
	for i, text := range want {
		row := checkRowLoc(page, i)
		if typ, _ := row.Locator(".check-type").InputValue(); typ != "custom" {
			t.Fatalf("row %d type = %q, want custom", i, typ)
		}
		if got, _ := row.Locator(".check-raw").InputValue(); got != text {
			t.Errorf("row %d custom text = %q", i, got)
		}
	}
	save(t, page)
	eventually(t, func() bool {
		return slices.Equal(savedChecks(t, page, "nyc-dns"), want)
	})
}
