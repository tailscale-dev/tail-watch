package main

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestMonitorDegradeListAndOverrides(t *testing.T) {
	t.Parallel()
	env := newAPIEnvFrom(t, `
collector: {state_dir: /unused, ui: true}
targets:
  - name: rtr
    addr: rtr
    checks: [tsping]
`)
	clk := newTestClock()
	dt := newTestDegradeTracker(clk, env.mgr.cfg.Degrade, nil, nil, nil)
	env.mgr.clock = clk
	env.mgr.degrade = dt

	// Create a UI monitor with degrade overrides.
	enabled := true
	thresh := 2
	def := dynT("lab-rtr", "lab-rtr", "tsping")
	def.Degrade = &dynamicDegrade{
		Enabled:      &enabled,
		Threshold:    &thresh,
		LatencyRatio: nil,
		LatencyFloor: "80ms",
	}
	if _, aerr := env.mgr.create(def); aerr != nil {
		t.Fatalf("create failed: %v", aerr)
	}
	gotCfg := dt.configFor("lab-rtr")
	if !gotCfg.Enabled || gotCfg.Threshold != 2 || gotCfg.LatencyFloor != 80*time.Millisecond {
		t.Fatalf("unexpected live degrade config: %+v", gotCfg)
	}

	// Trigger a path_relayed warning and verify GET list view includes it.
	tgt := degradeTestTarget("lab-rtr")
	direct := pathInfo{Kind: pathDirect, Endpoint: "203.0.113.5:41641", DERP: "", Latency: 10 * time.Millisecond}
	derp := pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 42 * time.Millisecond}
	dt.ObserveClassified(classifiedSample(tgt, "tsping", direct, direct.Latency, nil))
	dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, derp.Latency, nil))
	dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, derp.Latency, nil))

	views := env.mgr.list()
	var found *monitorView
	for i := range views {
		if views[i].Name == "lab-rtr" {
			found = &views[i]
		}
		if views[i].Name == "rtr" && len(views[i].Degraded) != 0 {
			t.Fatalf("expected clear target rtr to have no degraded view, got %+v", views[i].Degraded)
		}
	}
	if found == nil || len(found.Degraded) != 1 {
		t.Fatalf("expected 1 degraded view on lab-rtr, got %+v", views)
	}
	dv := found.Degraded[0]
	if dv.Reason != reasonPathRelayed || dv.PathKind != pathDERP || dv.DERPRegion != "nyc" ||
		dv.PreviousKind != pathDirect {
		t.Fatalf("unexpected degraded view: %+v", dv)
	}

	// Invalid override is rejected with 422.
	bad := dynT("bad-rtr", "bad-rtr", "tsping")
	zero := 0
	bad.Degrade = &dynamicDegrade{
		Enabled:      &enabled,
		Threshold:    &zero,
		LatencyRatio: nil,
		LatencyFloor: "",
	}
	if _, aerr := env.mgr.create(bad); aerr == nil || !strings.Contains(aerr.Error(), "degrade.threshold") {
		t.Fatalf("expected degrade.threshold error, got %v", aerr)
	}

	// Deleting the monitor clears its degrade state.
	if aerr := env.mgr.remove("lab-rtr"); aerr != nil {
		t.Fatalf("remove failed: %v", aerr)
	}
	if got := dt.activeOf("lab-rtr"); len(got) != 0 {
		t.Fatalf("expected degraded state cleared after remove, got %+v", got)
	}
}

func TestDegradeMergeDynamicOverrides(t *testing.T) {
	t.Parallel()
	cfg, err := parseConfig([]byte(`
defaults:
  degrade:
    enabled: false
    threshold: 3
targets: []
`))
	if err != nil {
		t.Fatal(err)
	}
	enabled := true
	disabled := false
	thresh := 2
	on := dynT("dyn-on", "10.0.0.10", "tsping")
	on.Degrade = &dynamicDegrade{
		Enabled:      &enabled,
		Threshold:    &thresh,
		LatencyRatio: nil,
		LatencyFloor: "75ms",
	}
	off := dynT("dyn-off", "10.0.0.11", "tsping")
	off.Degrade = &dynamicDegrade{
		Enabled:      &disabled,
		Threshold:    nil,
		LatencyRatio: nil,
		LatencyFloor: "",
	}
	bad := dynT("dyn-bad", "10.0.0.12", "tsping")
	zero := 0
	bad.Degrade = &dynamicDegrade{
		Enabled:      &enabled,
		Threshold:    &zero,
		LatencyRatio: nil,
		LatencyFloor: "",
	}
	cfg.mergeDynamic([]dynamicTarget{on, off, bad}, nil)

	if len(cfg.Targets) != 2 {
		t.Fatalf("expected 2 valid dynamic targets (invalid skipped), got %d", len(cfg.Targets))
	}
	gotOn, ok := cfg.TargetDegrade["dyn-on"]
	if !ok || !gotOn.Enabled || gotOn.Threshold != 2 || gotOn.LatencyFloor != 75*time.Millisecond {
		t.Fatalf("dyn-on degrade override lost on merge: ok=%v %+v", ok, gotOn)
	}
	gotOff, ok := cfg.TargetDegrade["dyn-off"]
	if !ok || gotOff.Enabled {
		t.Fatalf("dyn-off degrade override lost on merge: ok=%v %+v", ok, gotOff)
	}
}

func TestMonitorDegradeReplacePreservesEpisodeAndPrunesRemovedCheck(t *testing.T) {
	t.Parallel()
	env := newAPIEnvFrom(t, `
collector: {state_dir: /unused, ui: true}
targets:
  - name: rtr
    addr: rtr
    checks: [tsping]
`)
	reg := prometheus.NewRegistry()
	clk := newTestClock()
	sink := &collectDegraded{notices: nil}
	dt := newTestDegradeTracker(clk, env.mgr.cfg.Degrade, nil, sink, reg)
	env.mgr.clock = clk
	env.mgr.degrade = dt

	enabled := true
	thresh := 2
	def := dynT("dual-rtr", "10.0.0.20", "tcp:80", "tcp:443")
	def.Degrade = &dynamicDegrade{
		Enabled:      &enabled,
		Threshold:    &thresh,
		LatencyRatio: nil,
		LatencyFloor: "50ms",
	}
	if _, aerr := env.mgr.create(def); aerr != nil {
		t.Fatalf("create failed: %v", aerr)
	}

	tgt := degradeTestTarget("dual-rtr")
	noPath := pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: 0}
	for range 5 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:80", noPath, 20*time.Millisecond, nil))
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 20*time.Millisecond, nil))
	}
	for range 2 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:80", noPath, 90*time.Millisecond, nil))
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 90*time.Millisecond, nil))
	}
	dt.recordEventQueued("dual-rtr", reasonLatencySpike)
	if len(sink.notices) != 2 {
		t.Fatalf("expected 2 initial notices, got %d", len(sink.notices))
	}

	// Replace with the same checks and same degrade config (only site changes).
	def.Site = "sfo"
	if _, aerr := env.mgr.replace("dual-rtr", def); aerr != nil {
		t.Fatalf("replace same checks failed: %v", aerr)
	}
	if got := len(dt.activeOf("dual-rtr")); got != 2 {
		t.Fatalf("replace cleared active episodes: got %d, want 2", got)
	}
	if got := testutil.ToFloat64(dt.eventsTotal.WithLabelValues("dual-rtr", reasonLatencySpike)); got != 1 {
		t.Fatalf("replace reset events counter: got %v, want 1", got)
	}
	// Further slow samples must not emit duplicate warnings.
	for range 2 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:80", noPath, 90*time.Millisecond, nil))
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 90*time.Millisecond, nil))
	}
	if len(sink.notices) != 2 {
		t.Fatalf("replace caused re-emit: got %d notices, want 2", len(sink.notices))
	}

	// Replace dropping tcp:443 clears only tcp:443; tcp:80 stays active.
	def.Checks = []string{"tcp:80"}
	if _, aerr := env.mgr.replace("dual-rtr", def); aerr != nil {
		t.Fatalf("replace drop tcp:443 failed: %v", aerr)
	}
	active := dt.activeOf("dual-rtr")
	if len(active) != 1 || active[0].Check != "tcp:80" {
		t.Fatalf("expected only tcp:80 active after pruning tcp:443, got %+v", active)
	}
	if got := testutil.ToFloat64(dt.degradedGauge.WithLabelValues("dual-rtr", reasonLatencySpike)); got != 1 {
		t.Fatalf("latency gauge cleared while tcp:80 still degraded: got %v", got)
	}

	// Replace dropping tcp:80 as well clears the latency gauge to 0.
	def.Checks = []string{"icmp"}
	if _, aerr := env.mgr.replace("dual-rtr", def); aerr != nil {
		t.Fatalf("replace drop tcp:80 failed: %v", aerr)
	}
	if got := testutil.ToFloat64(dt.degradedGauge.WithLabelValues("dual-rtr", reasonLatencySpike)); got != 0 {
		t.Fatalf("latency gauge did not clear after last degraded check removed: got %v", got)
	}
}
