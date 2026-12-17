package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func pdSinkCfg() SinkConfig {
	sc := testSink("pd")
	sc.Type = sinkPagerDuty
	sc.Region = pagerDutyRegionUS
	sc.Events = []EventType{EventDown, EventRecovered}
	sc.RoutingKey = secretRef{Env: "TW_PD_KEY", File: "", Setec: "", src: nil}
	return sc
}

func writeKeyFile(t *testing.T, value string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func pdReady(t *testing.T, rc *receiver, sc SinkConfig, dir string) *notifyHarness {
	t.Helper()
	h := realSinkHarness(t, harnessOpts{
		sinks: []SinkConfig{sc}, stateDir: dir, tags: nil, intake: 0, scripts: nil, clock: nil,
	})
	pd, ok := h.n.sinks[sc.Name].(*pagerDutySink)
	if !ok {
		t.Fatalf("sink type %T", h.n.sinks[sc.Name])
	}
	pd.endpoint = rc.srv.URL
	return h
}

func decodePD(t *testing.T, raw []byte) pdRequest {
	t.Helper()
	var req pdRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func pagerDutyTestSink(rc *receiver) func(SinkConfig, CollectorInfo, netEnv) (sink, error) {
	return func(sc SinkConfig, col CollectorInfo, env netEnv) (sink, error) {
		s, err := newSinkWithEnv(sc, col, env)
		if err != nil {
			return nil, err
		}
		pd, ok := s.(*pagerDutySink)
		if !ok {
			return s, nil
		}
		pd.endpoint = rc.srv.URL
		return pd, nil
	}
}

func pdDown() Event {
	return newDownEvent("evt_D1", goldenCollector(), goldenTransition())
}

func TestPagerDutyGolden(t *testing.T) {
	t.Parallel()
	tr := goldenTransition()
	down := pdDown()
	inc := &incident{
		ID: down.ID, Status: incidentOpen, Target: targetDefOf(nasTarget()), Down: down,
		DownSince: tr.At, Recovery: nil, Sinks: nil,
	}
	recAt := tr.At.Add(12 * time.Minute)
	warn := tr
	warn.Target.Severity = SeverityWarn
	warn.Layer = layerLAN
	longErr := tr
	longErr.Err = errors.New(strings.Repeat("e", 301))
	longCheck := tr
	longCheck.Check = strings.Repeat("c", 250)
	router := tr
	router.Target = Target{
		Dynamic: false, Name: "nyc-router", Addr: "100.64.0.9", Site: "nyc", Severity: SeverityPage,
		Implicit: true, Parent: "", InsecureTLS: false, HTTPHeaders: nil, Interval: 0, Timeout: 0, FailThreshold: 0,
		RecoverThreshold: 0, FlapLimit: 0, FlapWindow: 0, Network: "", Checks: nil, StableID: "",
		NodeID: 0, Route: "",
	}
	router.Layer = layerUnrouted
	deps := make([]string, 0, 14)
	for i := 1; i <= 14; i++ {
		deps = append(deps, fmt.Sprintf("dep-%02d", i))
	}
	router.Dependents = deps

	cases := []struct {
		name      string
		ev        Event
		statusURL string
	}{
		{name: "down", ev: down, statusURL: ""},
		{name: "warn", ev: newDownEvent("evt_W1", goldenCollector(), warn), statusURL: ""},
		{name: "router-14-deps", ev: newDownEvent("evt_R14", goldenCollector(), router), statusURL: ""},
		{name: "recovered", ev: newRecoveredEvent("evt_C1", goldenCollector(), inc, recAt, nil, ""), statusURL: ""},
		{
			name: "recovered-removed", statusURL: "",
			ev: newRecoveredEvent("evt_C2", goldenCollector(), inc, recAt, nil, reasonRemoved),
		},
		{
			name: "recovered-escalated", statusURL: "",
			ev: newRecoveredEvent("evt_C3", goldenCollector(), inc, recAt, nil, reasonEscalated),
		},
		{name: "long-error", ev: newDownEvent("evt_E1", goldenCollector(), longErr), statusURL: ""},
		{name: "long-check", ev: newDownEvent("evt_L1", goldenCollector(), longCheck), statusURL: ""},
		{name: "status-link", ev: down, statusURL: "https://monitor-nyc.example.ts.net:9109/"},
		{name: "test", ev: newTestEvent("evt_T1", goldenCollector(), tr.At), statusURL: ""},
		{
			name: "collector-impaired", ev: collectorImpairedSample(),
			statusURL: "https://monitor-nyc.example.ts.net:9109/",
		},
		{name: "collector-recovered", ev: collectorRecoveredSample(), statusURL: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sc := pdSinkCfg()
			sc.StatusURL = tc.statusURL
			s := newPagerDutySink(sc, goldenCollector(), nil)
			raw, err := s.Render([]Event{tc.ev}, tc.ev.ID)
			if err != nil {
				t.Fatal(err)
			}
			if bytesContain(raw, "routing_key") {
				t.Fatalf("rendered body has a routing key: %s", raw)
			}
			assertGolden(t, filepath.Join("testdata", "pagerduty", tc.name+".json"), raw)
		})
	}
}

func TestPagerDutyCollectorImpairment(t *testing.T) {
	t.Parallel()
	impaired := collectorImpairedSample()
	sc := pdSinkCfg()
	sc.StatusURL = "https://monitor-nyc.example.ts.net:9109/"
	s := newPagerDutySink(sc, goldenCollector(), nil)
	raw, err := s.Render([]Event{impaired}, impaired.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := decodePD(t, raw)
	if req.EventAction != pdActionTrigger || req.DedupKey != "tail-watch-collector:monitor-nyc" {
		t.Fatalf("trigger action %s key %s", req.EventAction, req.DedupKey)
	}
	if req.Payload == nil || req.Payload.Source != "monitor-nyc" || req.Payload.Component != pdComponentTailscaled ||
		req.Payload.Severity != pdSeverityCritical {
		t.Fatalf("payload %+v", req.Payload)
	}
	if !strings.Contains(req.Payload.Summary, "monitor-nyc") || !strings.Contains(req.Payload.Summary, impaired.Error) {
		t.Fatalf("summary %q", req.Payload.Summary)
	}
	if req.Payload.CustomDetails.Tailscaled == nil || req.Payload.CustomDetails.Tailscaled.State != "NeedsLogin" ||
		len(req.Payload.CustomDetails.Tailscaled.Warnings) != 1 {
		t.Fatalf("tailscaled %+v", req.Payload.CustomDetails.Tailscaled)
	}
	if len(req.Links) != 1 || req.Links[0].Href != "https://monitor-nyc.example.ts.net:9109" {
		t.Fatalf("links %+v", req.Links)
	}

	many := impaired
	many.Dependents = depsPtr(numberedDeps(14))
	raw, err = s.Render([]Event{many}, many.ID)
	if err != nil {
		t.Fatal(err)
	}
	details := decodePD(t, raw).Payload.CustomDetails
	if details.Since == "" || details.EventID != many.ID || details.Collector != "monitor-nyc" ||
		len(details.Dependents) != 14 || details.Tailscaled == nil {
		t.Fatalf("14 dependents %+v", details)
	}

	recovered := collectorRecoveredSample()
	raw, err = s.Render([]Event{recovered}, recovered.ID)
	if err != nil {
		t.Fatal(err)
	}
	req = decodePD(t, raw)
	if req.EventAction != pdActionResolve || req.DedupKey != "tail-watch-collector:monitor-nyc" || req.Payload != nil {
		t.Fatalf("resolve %+v", req)
	}

	empty := impaired
	empty.Collector.Name = ""
	raw, err = newPagerDutySink(
		pdSinkCfg(),
		CollectorInfo{Name: "", TailscaleIP: ""},
		nil,
	).Render([]Event{empty}, empty.ID)
	if err != nil {
		t.Fatal(err)
	}
	req = decodePD(t, raw)
	if req.DedupKey != "tail-watch-collector:tail-watch" || req.Payload.Source != "tail-watch" {
		t.Fatalf("empty collector %+v source %s", req.DedupKey, req.Payload.Source)
	}
}

func TestPagerDutyCollectorDedupKeyDoesNotCollide(t *testing.T) {
	t.Parallel()
	tr := goldenTransition()
	target := nasTarget()
	target.Name = "tail-watch-collector"
	tr.Target = target
	tr.Check = "icmp"
	down := newDownEvent("evt_collide", goldenCollector(), tr)

	col := CollectorInfo{Name: "icmp", TailscaleIP: ""}
	impaired := newCollectorImpairedEvent(
		"evt_imp",
		col,
		collectorSince().Add(time.Minute),
		collectorSince(),
		"tailscaled state NeedsLogin",
		"NeedsLogin",
		nil,
		nil,
	)
	s := newPagerDutySink(pdSinkCfg(), col, nil)
	targetKey := s.triggerRequest(down).DedupKey
	collectorKey := s.collectorTrigger(impaired).DedupKey
	if targetKey == collectorKey {
		t.Fatalf("dedup keys collide at %q", targetKey)
	}
}

func TestPagerDutyCollectorDedupKeyLongName(t *testing.T) {
	t.Parallel()
	exactName := strings.Repeat("n", pdMaxDedup-len(pdCollectorPrefix))
	if got := pagerDutyCollectorDedupKey(exactName); got != pdCollectorPrefix+exactName || len(got) != pdMaxDedup {
		t.Fatalf("exact key len %d %q", len(got), got)
	}
	long := "x" + exactName
	sum := sha256.Sum256([]byte(long))
	want := pdCollectorPrefix + hex.EncodeToString(sum[:])[:pdDedupHashHex]
	if got := pagerDutyCollectorDedupKey(long); got != want || len(got) > pdMaxDedup {
		t.Fatalf("long key %q want %q", got, want)
	}
	col := CollectorInfo{Name: long, TailscaleIP: ""}
	since := collectorSince()
	impaired := newCollectorImpairedEvent(
		"evt_long", col, since.Add(time.Minute), since, "tailscaled state NeedsLogin", "NeedsLogin", nil, nil,
	)
	recovered := newCollectorRecoveredEvent(
		"evt_long_r", col, since.Add(2*time.Minute), since, "tailscaled state NeedsLogin", "NeedsLogin", nil, nil,
	)
	s := newPagerDutySink(pdSinkCfg(), col, nil)
	trig := s.collectorTrigger(impaired).DedupKey
	res := collectorResolve(recovered).DedupKey
	if trig != want || res != want {
		t.Fatalf("trigger %q resolve %q want %q", trig, res, want)
	}
}

func bytesContain(raw []byte, needle string) bool {
	return strings.Contains(string(raw), needle)
}

func TestPagerDutySummaryAndErrorCuts(t *testing.T) {
	t.Parallel()
	s := newPagerDutySink(pdSinkCfg(), goldenCollector(), nil)
	long := goldenTransition()
	long.Err = errors.New(strings.Repeat("e", 301))
	raw, err := s.Render([]Event{newDownEvent("evt_E1", goldenCollector(), long)}, "evt_E1")
	if err != nil {
		t.Fatal(err)
	}
	req := decodePD(t, raw)
	wantErr := strings.Repeat("e", pdMaxErrorLen) + pdEllipsis
	if req.Payload.CustomDetails.Error != wantErr {
		t.Fatalf("error cut %q", req.Payload.CustomDetails.Error)
	}
	if strings.Contains(req.Payload.CustomDetails.Error, strings.Repeat("e", 301)) {
		t.Fatal("custom_details kept the 301st byte")
	}
	huge := goldenTransition()
	huge.Err = errors.New(strings.Repeat("e", 2000))
	raw, err = s.Render([]Event{newDownEvent("evt_H1", goldenCollector(), huge)}, "evt_H1")
	if err != nil {
		t.Fatal(err)
	}
	req = decodePD(t, raw)
	if len(req.Payload.Summary) != pdMaxSummary || !strings.HasSuffix(req.Payload.Summary, pdEllipsis) {
		t.Fatalf("summary len %d suffix %q", len(req.Payload.Summary), req.Payload.Summary)
	}
	for pad := range 4 {
		wide := goldenTransition()
		wide.Err = errors.New(strings.Repeat("e", pad) + strings.Repeat("é", 1000))
		raw, err = s.Render([]Event{newDownEvent("evt_W1", goldenCollector(), wide)}, "evt_W1")
		if err != nil {
			t.Fatal(err)
		}
		sum := decodePD(t, raw).Payload.Summary
		if !utf8.ValidString(sum) || len(sum) > pdMaxSummary || !strings.HasSuffix(sum, "é"+pdEllipsis) {
			t.Fatalf("pad %d: summary len %d valid %v tail %q", pad, len(sum), utf8.ValidString(sum), sum[len(sum)-8:])
		}
	}
}

func TestPagerDutyDedupKey(t *testing.T) {
	t.Parallel()
	exactCheck := strings.Repeat("c", 253)
	overCheck := strings.Repeat("c", 254)
	sum := sha256.Sum256([]byte(overCheck))
	hash := hex.EncodeToString(sum[:])[:pdDedupHashHex]
	longTarget := strings.Repeat("t", 250)
	whole := sha256.Sum256([]byte(longTarget + "/tcp:443"))
	tests := []struct {
		name, target, check, want string
	}{
		{name: "short", target: "nyc-nas", check: "tcp:445", want: "nyc-nas/tcp:445"},
		{name: "exact", target: "n", check: exactCheck, want: "n/" + exactCheck},
		{name: "over", target: "n", check: overCheck, want: "n/" + hash},
		{name: "long target", target: longTarget, check: "tcp:443", want: hex.EncodeToString(whole[:])},
	}
	for _, tc := range tests {
		got := pagerDutyDedupKey(tc.target, tc.check)
		if got != tc.want {
			t.Fatalf("%s: got %q want %q", tc.name, got, tc.want)
		}
		if len(got) > pdMaxDedup {
			t.Fatalf("%s key longer than %d: %q", tc.name, pdMaxDedup, got)
		}
	}
	if len(pagerDutyDedupKey("n", exactCheck)) != pdMaxDedup {
		t.Fatalf("exact key len %d", len(pagerDutyDedupKey("n", exactCheck)))
	}
	down := pdDown()
	inc := &incident{
		ID: down.ID, Status: incidentOpen, Target: targetDefOf(nasTarget()), Down: down,
		DownSince: down.Time.Time(), Recovery: nil, Sinks: nil,
	}
	rec := newRecoveredEvent("evt_R", goldenCollector(), inc, down.Time.Time(), nil, reasonRemoved)
	if pagerDutyDedupKey(down.Target.Name, down.Check) != pagerDutyDedupKey(rec.Target.Name, rec.Check) {
		t.Fatal("recovery dedup key differs from its down")
	}
}

func TestPagerDutyAcceptedCarriesKey(t *testing.T) {
	rc := newReceiver(t, http.StatusAccepted)
	t.Setenv("TW_PD_KEY", "pd-key-do-not-print")
	sc := pdSinkCfg()
	h := pdReady(t, rc, sc, "")
	h.start(t)
	h.n.ObserveTransition(downTransition(1, h.clock.Now()))
	eventually(t, func() bool {
		return testutil.ToFloat64(h.n.m.sentC.WithLabelValues("pd", "target.down")) == 1
	})
	req := rc.request(0)
	if got := req.Header.Get(headerContentType); got != contentTypeJSON {
		t.Fatalf("Content-Type %q", got)
	}
	if got := req.Header.Get(headerUserAgent); !strings.HasPrefix(got, "tail-watch/") {
		t.Fatalf("User-Agent %q", got)
	}
	if got := req.Header.Get(signatureHeader); got != "" {
		t.Fatalf("signature %q", got)
	}
	body := decodePD(t, req.Body)
	if body.RoutingKey != "pd-key-do-not-print" || body.EventAction != pdActionTrigger {
		t.Fatalf("body %+v", body)
	}
	if _, isMention := any(h.n.sinks[sc.Name]).(mentionRenderer); isMention {
		t.Fatal("pagerduty implements mentionRenderer")
	}
}

func TestPagerDutyBadRequestIsPermanent(t *testing.T) {
	rc := newReceiver(t, http.StatusBadRequest)
	t.Setenv("TW_PD_KEY", "pd-key-do-not-print")
	h := pdReady(t, rc, pdSinkCfg(), "")
	h.start(t)
	h.n.ObserveTransition(downTransition(1, h.clock.Now()))
	eventually(t, func() bool {
		return testutil.ToFloat64(h.n.m.droppedC.WithLabelValues("pd", reasonPermanent)) == 1
	})
	time.Sleep(20 * time.Millisecond)
	if rc.count() != 1 {
		t.Fatalf("a 400 must not be retried, got %d", rc.count())
	}
}

func TestPagerDutyServerErrorRetries(t *testing.T) {
	rc := newReceiver(t, http.StatusServiceUnavailable, http.StatusAccepted)
	t.Setenv("TW_PD_KEY", "pd-key-do-not-print")
	h := pdReady(t, rc, pdSinkCfg(), "")
	h.start(t)
	before := h.clock.timers.Load()
	h.n.ObserveTransition(downTransition(1, h.clock.Now()))
	eventually(t, func() bool { return rc.count() == 1 })
	h.clock.waitTimers(t, before)
	h.clock.Advance(time.Second)
	eventually(t, func() bool { return rc.count() == 2 })
	if string(rc.request(0).Body) != string(rc.request(1).Body) {
		t.Fatal("retry changed the body")
	}
}

func TestPagerDutyRetryAfter(t *testing.T) {
	rc := newReceiver(t, http.StatusTooManyRequests, http.StatusAccepted)
	rc.extra[1] = func(w http.ResponseWriter) { w.Header().Set("Retry-After", "2") }
	t.Setenv("TW_PD_KEY", "pd-key-do-not-print")
	h := pdReady(t, rc, pdSinkCfg(), "")
	h.start(t)
	before := h.clock.timers.Load()
	h.n.ObserveTransition(downTransition(1, h.clock.Now()))
	eventually(t, func() bool { return rc.count() == 1 })
	h.clock.waitTimers(t, before)
	h.clock.Advance(time.Second + 500*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if rc.count() != 1 {
		t.Fatal("resent before Retry-After: 2")
	}
	h.clock.Advance(500 * time.Millisecond)
	eventually(t, func() bool { return rc.count() == 2 })
	if string(rc.request(0).Body) != string(rc.request(1).Body) {
		t.Fatal("retry changed the body")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPagerDutyEUEndpoint(t *testing.T) {
	t.Parallel()
	sc := pdSinkCfg()
	sc.Region = pagerDutyRegionEU
	sc.RoutingKey = secretRef{Env: "", File: writeKeyFile(t, "eu-key"), Setec: "", src: nil}
	s, err := newSinkWithEnv(sc, goldenCollector(), nil)
	if err != nil {
		t.Fatal(err)
	}
	pd := s.(*pagerDutySink)
	var got string
	pd.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = r.URL.String()
		return &http.Response{
			StatusCode: http.StatusAccepted,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     make(http.Header),
			Request:    r,
		}, nil
	})
	raw, err := pd.Render([]Event{pdDown()}, "evt_D1")
	if err != nil {
		t.Fatal(err)
	}
	res := pd.Send(context.Background(), raw, sendMeta{ID: "evt_D1", At: goldenTransition().At})
	if res.Class != resultOK || got != pdEndpointEU {
		t.Fatalf("status %d url %q err %v", res.Status, got, res.Err)
	}
}

func TestPagerDutyKeyStaysOffDisk(t *testing.T) {
	const secret = "pd-key-do-not-print"
	rc := newReceiver(t, http.StatusServiceUnavailable)
	dir := filepath.Join(t.TempDir(), "state")
	t.Setenv("TW_PD_KEY", secret)
	sc := pdSinkCfg()
	sc.Queue = queueDisk
	h := pdReady(t, rc, sc, dir)
	h.start(t)
	h.n.ObserveTransition(downTransition(1, h.clock.Now()))
	eventually(t, func() bool { return rc.count() >= 1 })
	raw, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("notification-state.json contains the routing key")
	}
	if !strings.Contains(string(rc.request(0).Body), secret) {
		t.Fatal("request omitted the routing key")
	}
}

func TestPagerDutyRotatedKey(t *testing.T) {
	t.Parallel()
	path := writeKeyFile(t, "key-one\n")
	rc := newReceiver(t, http.StatusServiceUnavailable, http.StatusAccepted)
	rc.extra[1] = func(http.ResponseWriter) {
		if err := os.WriteFile(path, []byte("key-two\n"), 0o600); err != nil {
			t.Errorf("rewrite key: %v", err)
		}
	}
	sc := pdSinkCfg()
	sc.RoutingKey = secretRef{Env: "", File: path, Setec: "", src: nil}
	h := pdReady(t, rc, sc, "")
	h.start(t)
	before := h.clock.timers.Load()
	h.n.ObserveTransition(downTransition(1, h.clock.Now()))
	eventually(t, func() bool { return rc.count() == 1 })
	h.clock.waitTimers(t, before)
	h.clock.Advance(time.Second)
	eventually(t, func() bool { return rc.count() == 2 })
	if decodePD(t, rc.request(0).Body).RoutingKey != "key-one" {
		t.Fatalf("first key %q", decodePD(t, rc.request(0).Body).RoutingKey)
	}
	if decodePD(t, rc.request(1).Body).RoutingKey != "key-two" {
		t.Fatalf("second key %q", decodePD(t, rc.request(1).Body).RoutingKey)
	}
}

func TestPagerDutyEmptyKeyRetries(t *testing.T) {
	const secret = "pd-key-do-not-print"
	t.Setenv("TW_PD_EMPTY", secret)
	t.Setenv("TW_PD_EMPTY", "")
	sc := pdSinkCfg()
	sc.Name = "ops-pagerduty"
	sc.RoutingKey = secretRef{Env: "TW_PD_EMPTY", File: "", Setec: "", src: nil}
	s := newPagerDutySink(sc, goldenCollector(), newSinkClient(nil))
	res := s.Send(context.Background(), mustRender(t, s, pdDown()), sendMeta{ID: "evt_D1", At: goldenTransition().At})
	if res.Class != resultRetry || res.Err == nil {
		t.Fatalf("result %+v", res)
	}
	msg := res.Err.Error()
	if !strings.Contains(msg, "ops-pagerduty") || !strings.Contains(msg, "TW_PD_EMPTY") ||
		strings.Contains(msg, secret) {
		t.Fatalf("error %q", msg)
	}
}

func TestPagerDutyTransportErrorOmitsKey(t *testing.T) {
	t.Parallel()
	const secret = "pd-key-do-not-print"
	sc := pdSinkCfg()
	sc.RoutingKey = secretRef{Env: "", File: writeKeyFile(t, secret), Setec: "", src: nil}
	s := newPagerDutySink(sc, goldenCollector(), newSinkClient(nil))
	s.endpoint = "http://127.0.0.1:1/v2/enqueue"
	res := s.Send(context.Background(), mustRender(t, s, pdDown()), sendMeta{ID: "evt_D1", At: goldenTransition().At})
	if res.Class != resultRetry || res.Err == nil {
		t.Fatalf("result %+v", res)
	}
	msg := res.Err.Error()
	if !strings.Contains(msg, "http://127.0.0.1:1") || strings.Contains(msg, secret) {
		t.Fatalf("error %q", msg)
	}
}

func mustRender(t *testing.T, s *pagerDutySink, ev Event) []byte {
	t.Helper()
	raw, err := s.Render([]Event{ev}, ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPagerDutyOneEventPerRequest(t *testing.T) {
	rc := newReceiver(t, http.StatusAccepted)
	t.Setenv("TW_PD_KEY", "pd-key-do-not-print")
	sc := pdSinkCfg()
	sc.Batch = true
	if sc.groupsMessages() || sc.messageSink() {
		t.Fatal("pagerduty must not group")
	}
	h := pdReady(t, rc, sc, "")
	h.n.mu.Lock()
	for i := range 5 {
		tr := goldenTransition()
		tr.Target.Name = fmt.Sprintf("host-%d", i)
		h.n.enqueueLocked(newDownEvent(fmt.Sprintf("evt_%d", i), goldenCollector(), tr))
	}
	h.n.mu.Unlock()
	h.start(t)
	eventually(t, func() bool { return rc.count() == 5 })
	for i := range 5 {
		body := decodePD(t, rc.request(i).Body)
		if body.Payload == nil || body.Payload.Source != fmt.Sprintf("host-%d", i) {
			t.Fatalf("request %d source %+v", i, body.Payload)
		}
	}
}

func TestPagerDutyDownThenResolve(t *testing.T) {
	rc := newReceiver(t, http.StatusAccepted, http.StatusAccepted)
	t.Setenv("TW_PD_KEY", "pd-key-do-not-print")
	h := pdReady(t, rc, pdSinkCfg(), "")
	h.start(t)
	h.n.ObserveTransition(downTransition(1, h.clock.Now()))
	eventually(t, func() bool { return rc.count() == 1 })
	h.n.ObserveTransition(upTransition(2, h.clock.Now()))
	eventually(t, func() bool { return rc.count() == 2 })
	down := decodePD(t, rc.request(0).Body)
	rec := decodePD(t, rc.request(1).Body)
	if down.EventAction != pdActionTrigger || rec.EventAction != pdActionResolve || down.DedupKey != rec.DedupKey {
		t.Fatalf("down %+v recovered %+v", down, rec)
	}
	if down.DedupKey != "nyc-nas/tcp:445" || rec.Payload != nil {
		t.Fatalf("dedup %q payload %v", rec.DedupKey, rec.Payload)
	}
}

// An escalation reaches PagerDuty as a resolve of the warn alert and then a
// trigger of the page, so the warn alert does not stay open. When the same
// check escalates, the resolve comes first and the trigger opens a new alert.
func TestPagerDutyEscalation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pageCheck string
		pageErr   error
	}{
		{name: "other check", pageCheck: pageTier, pageErr: expiringLeaf()},
		{name: "same check", pageCheck: warnTier, pageErr: errors.New("dial tcp 100.64.0.7:443: connection refused")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := newReceiver(t, http.StatusAccepted, http.StatusAccepted, http.StatusAccepted)
			t.Setenv("TW_PD_KEY", "pd-key-do-not-print")
			h := pdReady(t, rc, pdSinkCfg(), "")
			h.start(t)
			now := h.clock.Now()
			h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
			page := tieredTransition(t, 2, StateDown, tc.pageCheck, now)
			page.Err = tc.pageErr
			h.n.ObserveTransition(page)
			eventually(t, func() bool { return rc.count() == 3 })

			warn, closed, paged := decodePD(t, rc.request(0).Body), decodePD(t, rc.request(1).Body),
				decodePD(t, rc.request(2).Body)
			warnKey, pageKey := pagerDutyDedupKey("nyc-nas", warnTier), pagerDutyDedupKey("nyc-nas", tc.pageCheck)
			if warn.EventAction != pdActionTrigger || warn.DedupKey != warnKey ||
				warn.Payload == nil || warn.Payload.Severity != pdSeverityWarning {
				t.Fatalf("warn %+v", warn)
			}
			if closed.EventAction != pdActionResolve || closed.DedupKey != warnKey {
				t.Fatalf("escalated close %+v", closed)
			}
			if paged.EventAction != pdActionTrigger || paged.DedupKey != pageKey ||
				paged.Payload == nil || paged.Payload.Severity != pdSeverityCritical {
				t.Fatalf("page %+v", paged)
			}
		})
	}
}

func TestPagerDutyDroppedDownSendsNoResolve(t *testing.T) {
	rc := newReceiver(t, http.StatusAccepted)
	t.Setenv("TW_PD_KEY", "pd-key-do-not-print")
	sc := pdSinkCfg()
	h := pdReady(t, rc, sc, "")
	ev := pdDown()
	h.n.mu.Lock()
	inc := h.n.b.openIncident(ev, targetDefOf(nasTarget()), ev.Time.Time(), []string{sc.Name}, "")
	down := h.n.b.queues[sc.Name].Peek(1)[0]
	h.n.b.queues[sc.Name].Remove(down.Seq)
	h.n.b.dropItem(sc.Name, down, reasonQueueFull)
	rec := newRecoveredEvent("evt_R1", goldenCollector(), inc, ev.Time.Time().Add(time.Minute), nil, "")
	h.n.b.closeIncident(inc, rec)
	h.n.commitLocked()
	h.n.mu.Unlock()
	h.start(t)
	time.Sleep(50 * time.Millisecond)
	if rc.count() != 0 {
		t.Fatalf("dropped down queued %d requests", rc.count())
	}
}

func TestPagerDutyNotifyTestSend(t *testing.T) {
	t.Parallel()
	ev := newTestEvent("evt_T1", goldenCollector(), goldenTransition().At)
	newSink := func(t *testing.T) *pagerDutySink {
		t.Helper()
		sc := pdSinkCfg()
		sc.RoutingKey = secretRef{Env: "", File: writeKeyFile(t, "pd-key"), Setec: "", src: nil}
		return newPagerDutySink(sc, goldenCollector(), newSinkClient(nil))
	}
	meta := sendMeta{ID: ev.ID, At: goldenTransition().At}

	accepted := newSink(t)
	rc := newReceiver(t, http.StatusAccepted, http.StatusAccepted)
	accepted.endpoint = rc.srv.URL
	res := accepted.Send(context.Background(), mustRender(t, accepted, ev), meta)
	if res.Class != resultOK || res.Status != http.StatusAccepted || rc.count() != 2 {
		t.Fatalf("accepted: result %+v requests %d", res, rc.count())
	}
	trigger := decodePD(t, rc.request(0).Body)
	resolve := decodePD(t, rc.request(1).Body)
	if trigger.EventAction != pdActionTrigger || trigger.DedupKey != "tail-watch-test/monitor-nyc" ||
		trigger.Payload == nil || trigger.Payload.Severity != pdSeverityInfo {
		t.Fatalf("trigger %+v", trigger)
	}
	if resolve.EventAction != pdActionResolve || resolve.DedupKey != trigger.DedupKey || resolve.Payload != nil {
		t.Fatalf("resolve %+v", resolve)
	}

	rejected := newSink(t)
	bad := newReceiver(t, http.StatusBadRequest)
	rejected.endpoint = bad.srv.URL
	res = rejected.Send(context.Background(), mustRender(t, rejected, ev), meta)
	if res.Status != http.StatusBadRequest || bad.count() != 1 {
		t.Fatalf("trigger rejected: result %+v requests %d", res, bad.count())
	}

	resolveFail := newSink(t)
	both := newReceiver(t, http.StatusAccepted, http.StatusBadRequest)
	resolveFail.endpoint = both.srv.URL
	res = resolveFail.Send(context.Background(), mustRender(t, resolveFail, ev), meta)
	if res.Class != resultPermanent || res.Status != 0 || both.count() != 2 {
		t.Fatalf("resolve rejected: result %+v requests %d", res, both.count())
	}
	if res.Err == nil || !strings.Contains(res.Err.Error(), "resolve") ||
		!strings.Contains(res.Err.Error(), "tail-watch-test/monitor-nyc") {
		t.Fatalf("error %v", res.Err)
	}
}

func TestPagerDutyTargetNamedLikeTestKeyIsNotResolved(t *testing.T) {
	rc := newReceiver(t, http.StatusAccepted, http.StatusAccepted)
	t.Setenv("TW_PD_KEY", "pd-key-do-not-print")
	s := newPagerDutySink(pdSinkCfg(), goldenCollector(), rc.srv.Client())
	s.endpoint = rc.srv.URL
	ev := pdDown()
	target := *ev.Target
	target.Name = "tail-watch-test"
	ev.Target = &target
	res := s.Send(context.Background(), mustRender(t, s, ev), sendMeta{ID: ev.ID, At: time.Now()})
	if res.Class != resultOK {
		t.Fatalf("send: %s", res.String())
	}
	if rc.count() != 1 {
		t.Fatalf("%d requests, want only the trigger", rc.count())
	}
}
