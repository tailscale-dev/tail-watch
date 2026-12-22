package main

import (
	"testing"
	"time"
)

func TestDegradeNotifyRoutingAndSilence(t *testing.T) {
	t.Parallel()
	warnSink := testSink("warn-sink")
	warnSink.MinSeverity = SeverityWarn
	pageSink := testSink("page-sink")
	pageSink.MinSeverity = SeverityPage

	h := realSinkHarness(t, harnessOpts{
		sinks:    []SinkConfig{warnSink, pageSink},
		stateDir: "",
		tags:     nil,
		intake:   0,
		scripts:  nil,
		clock:    nil,
	})
	tgt := degradeTestTarget("nyc-router")
	notice := DegradedNotice{
		Target: *tgt,
		Check:  "tsping",
		Reason: reasonPathRelayed,
		Since:  h.clock.Now().Add(-time.Minute),
		At:     h.clock.Now(),
		Path:   pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 40 * time.Millisecond},
		PreviousPath: pathInfo{
			Kind:     pathDirect,
			Endpoint: "203.0.113.5:41641",
			DERP:     "",
			Latency:  10 * time.Millisecond,
		},
		BaselineLatency: 0,
	}

	h.n.handleDegraded(notice)

	h.n.mu.Lock()
	warnLen := len(h.n.b.queues["warn-sink"].items)
	pageLen := len(h.n.b.queues["page-sink"].items)
	openCount := len(h.n.b.open)
	h.n.mu.Unlock()

	if warnLen != 1 {
		t.Fatalf("warn-sink queue len = %d, want 1", warnLen)
	}
	if pageLen != 0 {
		t.Fatalf("page-sink must drop target.degraded, got queue len %d", pageLen)
	}
	if openCount != 0 {
		t.Fatalf("target.degraded must not open an incident, got %d", openCount)
	}

	// Silenced target withholds target.degraded.
	ss := newSilenceStore(t.TempDir(), h.clock, h.n.log)
	if _, err := ss.set(silence{
		Target:    "nyc-router",
		Reason:    "maint",
		CreatedBy: "alice",
		CreatedAt: h.clock.Now(),
		EndsAt:    h.clock.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	h.n.cfg.Silences = ss
	h.n.handleDegraded(notice)

	h.n.mu.Lock()
	warnLenAfter := len(h.n.b.queues["warn-sink"].items)
	h.n.mu.Unlock()
	if warnLenAfter != 1 {
		t.Fatalf("silenced target.degraded should not enqueue, got %d", warnLenAfter)
	}
}

func TestDegradeSilenceWithholdsAndReplays(t *testing.T) {
	t.Parallel()
	warnSink := testSink("warn-sink")
	warnSink.MinSeverity = SeverityWarn
	h := realSinkHarness(t, harnessOpts{
		sinks:    []SinkConfig{warnSink},
		stateDir: "",
		tags:     nil,
		intake:   0,
		scripts:  nil,
		clock:    nil,
	})
	ss := newSilenceStore(t.TempDir(), h.clock, h.n.log)
	if _, err := ss.set(silence{
		Target:    "nyc-router",
		Reason:    "maint",
		CreatedBy: "alice",
		CreatedAt: h.clock.Now(),
		EndsAt:    h.clock.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	tgt := degradeTestTarget("nyc-router")
	notice := DegradedNotice{
		Target: *tgt,
		Check:  "tsping",
		Reason: reasonPathRelayed,
		Since:  h.clock.Now().Add(-30 * time.Second),
		At:     h.clock.Now(),
		Path:   pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 40 * time.Millisecond},
		PreviousPath: pathInfo{
			Kind:     pathDirect,
			Endpoint: "203.0.113.5:41641",
			DERP:     "",
			Latency:  10 * time.Millisecond,
		},
		BaselineLatency: 0,
	}
	queued := 0
	active := true
	h.n.cfg.Silences = ss
	h.n.cfg.DegradeActive = func(string) []DegradedNotice {
		if !active {
			return nil
		}
		return []DegradedNotice{notice}
	}
	h.n.cfg.OnDegradedQueued = func(string, string) { queued++ }

	h.n.handleDegraded(notice)
	if queued != 0 {
		t.Fatalf("silenced warning should not count as queued, got %d", queued)
	}

	// Silence ends while degradation is still active -> replayed once.
	h.clock.Advance(2 * time.Minute)
	h.n.releaseSilences()
	h.n.mu.Lock()
	warnLen := len(h.n.b.queues["warn-sink"].items)
	h.n.mu.Unlock()
	if warnLen != 1 || queued != 1 {
		t.Fatalf("after silence ended: queue=%d queued=%d, want 1/1", warnLen, queued)
	}

	// A second release does not replay again.
	h.n.releaseSilences()
	h.n.mu.Lock()
	warnLen = len(h.n.b.queues["warn-sink"].items)
	h.n.mu.Unlock()
	if warnLen != 1 {
		t.Fatalf("second release replayed duplicate warning: queue=%d", warnLen)
	}
}

func TestDegradeNotifyAsyncDoesNotBlockOnMutex(t *testing.T) {
	t.Parallel()
	warnSink := testSink("warn-sink")
	warnSink.MinSeverity = SeverityWarn
	h := realSinkHarness(t, harnessOpts{
		sinks:    []SinkConfig{warnSink},
		stateDir: "",
		tags:     nil,
		intake:   0,
		scripts:  nil,
		clock:    nil,
	})
	tgt := degradeTestTarget("nyc-router")
	notice := DegradedNotice{
		Target:          *tgt,
		Check:           "tsping",
		Reason:          reasonPathRelayed,
		Since:           h.clock.Now(),
		At:              h.clock.Now(),
		Path:            pathInfo{Kind: pathDERP, Endpoint: "", DERP: "nyc", Latency: 40 * time.Millisecond},
		PreviousPath:    pathInfo{Kind: pathDirect, Endpoint: "", DERP: "", Latency: 10 * time.Millisecond},
		BaselineLatency: 0,
	}

	// Hold n.mu; ObserveDegraded must still return without blocking.
	h.n.mu.Lock()
	done := make(chan struct{})
	go func() {
		h.n.ObserveDegraded(notice)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		h.n.mu.Unlock()
		t.Fatal("ObserveDegraded blocked waiting on notifier mutex")
	}
	h.n.mu.Unlock()
}

func TestDegradeSilenceReplayKeepsStoredLatencyPath(t *testing.T) {
	t.Parallel()
	warnSink := testSink("warn-sink")
	warnSink.MinSeverity = SeverityWarn
	h := realSinkHarness(t, harnessOpts{
		sinks:    []SinkConfig{warnSink},
		stateDir: "",
		tags:     nil,
		intake:   0,
		scripts:  nil,
		clock:    nil,
	})
	ss := newSilenceStore(t.TempDir(), h.clock, h.n.log)
	if _, err := ss.set(silence{
		Target:    "nyc-router",
		Reason:    "maint",
		CreatedBy: "alice",
		CreatedAt: h.clock.Now(),
		EndsAt:    h.clock.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	dt := newTestDegradeTracker(h.clock.Clock, degradeConfig{
		Enabled:      true,
		Threshold:    2,
		LatencyRatio: 3.0,
		LatencyFloor: 50 * time.Millisecond,
	}, nil, nil, nil)
	h.n.cfg.Silences = ss
	h.n.cfg.DegradeActive = dt.activeNotices
	h.n.cfg.OnDegradedQueued = dt.recordEventQueued

	tgt := degradeTestTarget("nyc-router")
	derpPath := pathInfo{
		Kind:     pathDERP,
		Endpoint: "198.51.100.7:41641",
		DERP:     "nyc",
		Latency:  20 * time.Millisecond,
	}
	// Warm up baseline at 20ms, then spike to 90ms on the same DERP path.
	for range 5 {
		dt.ObserveClassified(classifiedSample(tgt, "tsping", derpPath, 20*time.Millisecond, nil))
	}
	spikePath := derpPath
	spikePath.Latency = 90 * time.Millisecond
	dt.ObserveClassified(classifiedSample(tgt, "tsping", spikePath, 90*time.Millisecond, nil))
	dt.ObserveClassified(classifiedSample(tgt, "tsping", spikePath, 90*time.Millisecond, nil))

	stored := dt.activeNotices("nyc-router")
	if len(stored) != 1 {
		t.Fatalf("expected 1 active notice from tracker, got %d", len(stored))
	}
	stored[0].Path = spikePath
	h.n.handleDegraded(stored[0])

	// Advance past silence end and replay using the real dt.activeNotices.
	h.clock.Advance(2 * time.Minute)
	h.n.releaseSilences()

	h.n.mu.Lock()
	items := h.n.b.queues["warn-sink"].items
	h.n.mu.Unlock()
	if len(items) != 1 {
		t.Fatalf("expected 1 replayed warning, got %d", len(items))
	}
	ev := items[0].Event
	if ev.Path == nil || ev.Path.Kind != pathDERP || ev.Path.Endpoint != "198.51.100.7:41641" ||
		ev.Path.DERPRegion != "nyc" {
		t.Fatalf("replayed event lost stored path: %+v", ev.Path)
	}
}
