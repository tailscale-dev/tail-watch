package main

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"tailscale.com/tstest"
)

type collectDegraded struct {
	notices []DegradedNotice
}

func (c *collectDegraded) ObserveDegraded(n DegradedNotice) {
	c.notices = append(c.notices, n)
}

func degradeTestTarget(name string) *Target {
	return &Target{
		Name:             name,
		Addr:             name,
		Site:             "nyc",
		Severity:         SeverityPage,
		Route:            "",
		Parent:           "",
		InsecureTLS:      false,
		HTTPHeaders:      nil,
		Interval:         30 * time.Second,
		Timeout:          5 * time.Second,
		FailThreshold:    3,
		RecoverThreshold: 2,
		FlapLimit:        4,
		FlapWindow:       15 * time.Minute,
		Network:          NetworkTailnet,
		Checks:           nil,
		Implicit:         false,
		Dynamic:          false,
		StableID:         "",
		NodeID:           0,
	}
}

func newTestClock() *tstest.Clock {
	return tstest.NewClock(tstest.ClockOpts{
		Start:            time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		Step:             0,
		TimerChannelSize: 0,
		FollowRealTime:   false,
	})
}

func newTestDegradeTracker(
	clk *tstest.Clock,
	cfg degradeConfig,
	stateOf func(string) (State, bool),
	sink degradedConsumer,
	reg prometheus.Registerer,
) *degradeTracker {
	return newDegradeTracker(degradeTrackerConfig{
		Clock:      clk,
		Log:        nil,
		Defaults:   cfg,
		PerTarget:  nil,
		StateOf:    stateOf,
		GenOf:      nil,
		Sink:       sink,
		Registerer: reg,
	})
}

func classifiedSample(t *Target, check string, p pathInfo, latency time.Duration, err error) Classified {
	r := Result{
		Target:     t,
		Check:      check,
		Kind:       "tsping",
		Start:      time.Time{},
		Generation: 1,
		Latency:    latency,
		Err:        err,
		Ping:       nil,
	}
	return Classified{
		Result: r,
		Layer:  "",
		Parent: "",
		Path:   p,
	}
}

func TestDegradeDisabledByDefault(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	reg := prometheus.NewRegistry()
	sink := &collectDegraded{notices: nil}
	dt := newTestDegradeTracker(clk, builtinDegrade(), nil, sink, reg)
	tgt := degradeTestTarget("rtr")
	direct := pathInfo{Kind: pathDirect, Endpoint: "203.0.113.5:41641", DERP: "", Latency: 10 * time.Millisecond}
	derp := pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 40 * time.Millisecond}
	dt.ObserveClassified(classifiedSample(tgt, "tsping", direct, direct.Latency, nil))
	for range 5 {
		dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, derp.Latency, nil))
	}
	if len(sink.notices) != 0 {
		t.Fatalf("expected no notices when disabled, got %d", len(sink.notices))
	}
}

func TestDegradePathRelayedAndRearm(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	reg := prometheus.NewRegistry()
	sink := &collectDegraded{notices: nil}
	dt := newTestDegradeTracker(clk, degradeConfig{
		Enabled:      true,
		Threshold:    3,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	}, nil, sink, reg)
	tgt := degradeTestTarget("nyc-router")
	direct := pathInfo{Kind: pathDirect, Endpoint: "203.0.113.5:41641", DERP: "", Latency: 10 * time.Millisecond}
	derp := pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 40 * time.Millisecond}

	// Starting on DERP without an established direct path does not warn.
	for range 4 {
		dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, nil))
	}
	if len(sink.notices) != 0 {
		t.Fatalf("starting on DERP should not warn, got %d", len(sink.notices))
	}

	// Establish direct path, then fall back to DERP for threshold samples.
	dt.ObserveClassified(classifiedSample(tgt, "tsping", direct, 0, nil))
	clk.Advance(30 * time.Second)
	dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, nil))
	clk.Advance(30 * time.Second)
	dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, nil))
	if len(sink.notices) != 0 {
		t.Fatalf("expected no notice before threshold, got %d", len(sink.notices))
	}
	clk.Advance(30 * time.Second)
	dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, nil))
	if len(sink.notices) != 1 {
		t.Fatalf("expected 1 notice at threshold, got %d", len(sink.notices))
	}
	n := sink.notices[0]
	if n.Reason != reasonPathRelayed || n.Path.Kind != pathDERP || n.PreviousPath.Kind != pathDirect {
		t.Fatalf("unexpected notice: %+v", n)
	}
	if got := testutil.ToFloat64(dt.degradedGauge.WithLabelValues("nyc-router", reasonPathRelayed)); got != 1 {
		t.Fatalf("degraded gauge = %v, want 1", got)
	}
	if got := testutil.ToFloat64(dt.eventsTotal.WithLabelValues("nyc-router", reasonPathRelayed)); got != 0 {
		t.Fatalf("events counter before queued = %v, want 0", got)
	}
	dt.recordEventQueued("nyc-router", reasonPathRelayed)
	if got := testutil.ToFloat64(dt.eventsTotal.WithLabelValues("nyc-router", reasonPathRelayed)); got != 1 {
		t.Fatalf("events counter after queued = %v, want 1", got)
	}

	// Staying on DERP emits no duplicate warning.
	for range 5 {
		dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, nil))
	}
	if len(sink.notices) != 1 {
		t.Fatalf("expected deduplication while degraded, got %d", len(sink.notices))
	}

	// Return to direct for recover_threshold clears and re-arms.
	dt.ObserveClassified(classifiedSample(tgt, "tsping", direct, 0, nil))
	dt.ObserveClassified(classifiedSample(tgt, "tsping", direct, 0, nil))
	if got := testutil.ToFloat64(dt.degradedGauge.WithLabelValues("nyc-router", reasonPathRelayed)); got != 0 {
		t.Fatalf("degraded gauge after recovery = %v, want 0", got)
	}

	// New fallback to peer_relay fires again.
	relay := pathInfo{Kind: pathRelay, Endpoint: "198.51.100.1:41641", DERP: "", Latency: 35 * time.Millisecond}
	for range 3 {
		dt.ObserveClassified(classifiedSample(tgt, "tsping", relay, 0, nil))
	}
	if len(sink.notices) != 2 || sink.notices[1].Path.Kind != pathRelay {
		t.Fatalf("expected second notice for peer_relay, got %+v", sink.notices)
	}
}

func TestDegradeLatencyBaselineAndSpike(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	reg := prometheus.NewRegistry()
	sink := &collectDegraded{notices: nil}
	dt := newTestDegradeTracker(clk, degradeConfig{
		Enabled:      true,
		Threshold:    3,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	}, nil, sink, reg)
	tgt := degradeTestTarget("nyc-nas")
	noPath := pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: 0}

	// Warm-up (5 samples): early spike must not warn.
	for range 5 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:445", noPath, 20*time.Millisecond, nil))
	}
	if len(sink.notices) != 0 {
		t.Fatalf("warm-up should not warn, got %d", len(sink.notices))
	}

	// Spike above ratio and floor for 3 samples emits once with frozen baseline.
	for range 3 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:445", noPath, 90*time.Millisecond, nil))
	}
	if len(sink.notices) != 1 {
		t.Fatalf("expected 1 latency spike notice, got %d", len(sink.notices))
	}
	if sink.notices[0].Reason != reasonLatencySpike || sink.notices[0].BaselineLatency != 20*time.Millisecond {
		t.Fatalf("unexpected spike notice: %+v", sink.notices[0])
	}
	if got := testutil.ToFloat64(dt.baselineGauge.WithLabelValues("nyc-nas", "tcp:445")); got != 0.02 {
		t.Fatalf("baseline gauge = %v, want 0.02 (frozen during spike)", got)
	}

	// Below latency floor does not warn.
	lowTgt := degradeTestTarget("low-lat")
	for range 5 {
		dt.ObserveClassified(classifiedSample(lowTgt, "tcp:445", noPath, 2*time.Millisecond, nil))
	}
	for range 4 {
		dt.ObserveClassified(classifiedSample(lowTgt, "tcp:445", noPath, 15*time.Millisecond, nil))
	}
	if len(sink.notices) != 1 {
		t.Fatalf("below latency floor should not warn, got %d", len(sink.notices))
	}
}

func TestDegradeSuppressedDuringOutage(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	state := StateUp
	flapping := false
	sink := &collectDegraded{notices: nil}
	dt := newTestDegradeTracker(clk, degradeConfig{
		Enabled:      true,
		Threshold:    2,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	}, func(string) (State, bool) { return state, flapping }, sink, nil)
	tgt := degradeTestTarget("nyc-router")
	direct := pathInfo{Kind: pathDirect, Endpoint: "203.0.113.5:41641", DERP: "", Latency: 10 * time.Millisecond}
	derp := pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 40 * time.Millisecond}
	dt.ObserveClassified(classifiedSample(tgt, "tsping", direct, 0, nil))

	for _, tc := range []struct {
		name     string
		state    State
		flapping bool
		err      error
	}{
		{"down", StateDown, false, nil},
		{"suppressed", StateSuppressed, false, nil},
		{"flapping", StateUp, true, nil},
		{"failing check", StateUp, false, errors.New("timeout")},
	} {
		state, flapping = tc.state, tc.flapping
		dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, tc.err))
		dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, tc.err))
		if len(sink.notices) != 0 {
			t.Fatalf("%s: expected suppression, got %d", tc.name, len(sink.notices))
		}
	}
}

func TestDegradeConcurrentConfigUpdate(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	dt := newTestDegradeTracker(clk, degradeConfig{
		Enabled:      true,
		Threshold:    2,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	}, nil, nil, nil)
	tgt := degradeTestTarget("rtr")
	direct := pathInfo{Kind: pathDirect, Endpoint: "203.0.113.5:41641", DERP: "", Latency: 10 * time.Millisecond}
	derp := pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 40 * time.Millisecond}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 200 {
			p := direct
			if i%2 == 0 {
				p = derp
			}
			dt.ObserveClassified(classifiedSample(tgt, "tsping", p, 20*time.Millisecond, nil))
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 200 {
			if i%3 == 0 {
				dt.removeTarget("rtr")
				continue
			}
			dt.setTargetConfig("rtr", degradeConfig{
				Enabled:      i%2 == 0,
				Threshold:    2,
				LatencyRatio: 3.0,
				LatencyFloor: 50 * time.Millisecond,
			})
		}
	}()
	wg.Wait()
}

func TestDegradeUnrelatedFailurePreservesStreaks(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	sink := &collectDegraded{notices: nil}
	dt := newTestDegradeTracker(clk, degradeConfig{
		Enabled:      true,
		Threshold:    3,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	}, nil, sink, nil)
	tgt := degradeTestTarget("multi")
	direct := pathInfo{Kind: pathDirect, Endpoint: "203.0.113.5:41641", DERP: "", Latency: 10 * time.Millisecond}
	derp := pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 40 * time.Millisecond}
	noPath := pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: 0}

	// Establish direct path and warm up tcp:445 baseline at 20ms.
	dt.ObserveClassified(classifiedSample(tgt, "tsping", direct, 0, nil))
	for range 5 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:445", noPath, 20*time.Millisecond, nil))
	}

	// Start both a DERP path streak (2/3) and a tcp:445 spike streak (2/3).
	dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, nil))
	dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, nil))
	dt.ObserveClassified(classifiedSample(tgt, "tcp:445", noPath, 90*time.Millisecond, nil))
	dt.ObserveClassified(classifiedSample(tgt, "tcp:445", noPath, 90*time.Millisecond, nil))

	// An unrelated http failure while UP must NOT reset tsping or tcp:445 streaks.
	httpFail := classifiedSample(tgt, "http:80", noPath, 0, errors.New("timeout"))
	httpFail.Kind = "http"
	dt.ObserveClassified(httpFail)

	// Next DERP and tcp:445 samples reach threshold 3 and emit both warnings.
	dt.ObserveClassified(classifiedSample(tgt, "tsping", derp, 0, nil))
	dt.ObserveClassified(classifiedSample(tgt, "tcp:445", noPath, 90*time.Millisecond, nil))
	if len(sink.notices) != 2 {
		t.Fatalf("unrelated failure wiped streaks: got %d notices (%+v), want 2", len(sink.notices), sink.notices)
	}
}

func TestDegradeLatencyGaugeStaysSetWhileOtherCheckDegraded(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	reg := prometheus.NewRegistry()
	sink := &collectDegraded{notices: nil}
	dt := newTestDegradeTracker(clk, degradeConfig{
		Enabled:      true,
		Threshold:    2,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	}, nil, sink, reg)
	tgt := degradeTestTarget("dual")
	noPath := pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: 0}

	for range 5 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:80", noPath, 20*time.Millisecond, nil))
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 20*time.Millisecond, nil))
	}
	for range 2 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:80", noPath, 90*time.Millisecond, nil))
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 90*time.Millisecond, nil))
	}
	if got := testutil.ToFloat64(dt.degradedGauge.WithLabelValues("dual", reasonLatencySpike)); got != 1 {
		t.Fatalf("gauge = %v, want 1", got)
	}

	// Only tcp:80 recovers; tcp:443 is still degraded.
	for range 2 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:80", noPath, 20*time.Millisecond, nil))
	}
	if got := testutil.ToFloat64(dt.degradedGauge.WithLabelValues("dual", reasonLatencySpike)); got != 1 {
		t.Fatalf("gauge cleared while tcp:443 still degraded: got %v, want 1", got)
	}

	// Now tcp:443 recovers; gauge must clear to 0.
	for range 2 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 20*time.Millisecond, nil))
	}
	if got := testutil.ToFloat64(dt.degradedGauge.WithLabelValues("dual", reasonLatencySpike)); got != 0 {
		t.Fatalf("gauge did not clear after last check recovered: got %v, want 0", got)
	}
}

func TestDegradeCleanupOnDisableAndDelete(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	reg := prometheus.NewRegistry()
	sink := &collectDegraded{notices: nil}
	dt := newTestDegradeTracker(clk, degradeConfig{
		Enabled:      true,
		Threshold:    2,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	}, nil, sink, reg)
	tgt := degradeTestTarget("svc")
	noPath := pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: 0}

	for range 5 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 20*time.Millisecond, nil))
	}
	for range 2 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 90*time.Millisecond, nil))
	}
	dt.recordEventQueued("svc", reasonLatencySpike)
	if len(dt.activeOf("svc")) != 1 {
		t.Fatalf("expected active degradation before disable")
	}

	// Disabling clears in-memory state and activeOf/gauges.
	dt.setTargetConfig("svc", degradeConfig{
		Enabled:      false,
		Threshold:    2,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	})
	if len(dt.activeOf("svc")) != 0 {
		t.Fatalf("expected active degradation cleared on disable, got %+v", dt.activeOf("svc"))
	}

	// Re-enabling starts clean (warm-up required before another spike).
	dt.setTargetConfig("svc", degradeConfig{
		Enabled:      true,
		Threshold:    2,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	})
	for range 5 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 20*time.Millisecond, nil))
	}
	for range 2 {
		dt.ObserveClassified(classifiedSample(tgt, "tcp:443", noPath, 90*time.Millisecond, nil))
	}
	if len(sink.notices) != 2 {
		t.Fatalf("expected fresh notice after re-enable, got %d", len(sink.notices))
	}
	dt.recordEventQueued("svc", reasonLatencySpike)

	// Deleting removes series from all three vectors.
	dt.removeTarget("svc")
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range families {
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == labelTarget && lp.GetValue() == "svc" {
					t.Fatalf("metric %s still has series for deleted target svc", mf.GetName())
				}
			}
		}
	}
}

func TestDegradeIgnoresStaleGenerationAndRemoved(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	sink := &collectDegraded{notices: nil}
	curGen := uint64(2)
	exists := true
	dt := newDegradeTracker(degradeTrackerConfig{
		Clock: clk,
		Log:   nil,
		Defaults: degradeConfig{
			Enabled:      true,
			Threshold:    2,
			LatencyRatio: 3.0,
			LatencyFloor: 50 * time.Millisecond,
		},
		PerTarget:  nil,
		StateOf:    nil,
		GenOf:      func(string) (uint64, bool) { return curGen, exists },
		Sink:       sink,
		Registerer: nil,
	})
	tgt := degradeTestTarget("gen-rtr")
	direct := pathInfo{Kind: pathDirect, Endpoint: "203.0.113.5:41641", DERP: "", Latency: 10 * time.Millisecond}
	derp := pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 40 * time.Millisecond}

	// Current generation (2) establishes direct path and starts relay streak (1/2).
	s := classifiedSample(tgt, "tsping", direct, 0, nil)
	s.Generation = 2
	dt.ObserveClassified(s)
	s = classifiedSample(tgt, "tsping", derp, 0, nil)
	s.Generation = 2
	dt.ObserveClassified(s)

	// Stale generation (1) failure must NOT reset the streak.
	stale := classifiedSample(tgt, "tsping", derp, 0, errors.New("cancelled"))
	stale.Generation = 1
	dt.ObserveClassified(stale)

	// Next current-generation sample completes the streak and emits.
	s = classifiedSample(tgt, "tsping", derp, 0, nil)
	s.Generation = 2
	dt.ObserveClassified(s)
	if len(sink.notices) != 1 {
		t.Fatalf("stale generation wiped streak: got %d notices, want 1", len(sink.notices))
	}

	// Generation 0 still works for direct calls.
	zero := classifiedSample(tgt, "tsping", direct, 0, nil)
	zero.Generation = 0
	dt.ObserveClassified(zero)

	// After removal, results must not recreate degrade state.
	dt.removeTarget("gen-rtr")
	exists = false
	after := classifiedSample(tgt, "tsping", direct, 0, nil)
	after.Generation = 2
	dt.ObserveClassified(after)
	if _, ok := dt.targets["gen-rtr"]; ok {
		t.Fatal("result for removed target recreated degrade state")
	}
}
