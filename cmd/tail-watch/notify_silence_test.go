package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

type silenceEnv struct {
	h     *notifyHarness
	store *silenceStore
	logs  *bytes.Buffer
	sink  *fakeSink
}

func startSilenced(t *testing.T, maxAge time.Duration) *silenceEnv {
	t.Helper()
	sc := testSink("hook")
	if maxAge != 0 {
		sc.MaxAge = maxAge
	}
	logs := &bytes.Buffer{}
	h := newHarness(t, harnessOpts{
		sinks: []SinkConfig{sc}, stateDir: "", tags: nil, intake: 0, scripts: nil, clock: nil,
	})
	h.n.log = slog.New(slog.NewJSONHandler(logs, nil))
	store := newSilenceStore(t.TempDir(), h.clock, h.n.log)
	h.n.cfg.Silences = store
	h.start(t)
	return &silenceEnv{h: h, store: store, logs: logs, sink: h.sinks["hook"]}
}

func putSilence(t *testing.T, store *silenceStore, target string, start, end time.Time) {
	t.Helper()
	_, err := store.set(silence{
		Target: target, Reason: "maintenance", CreatedBy: "ada",
		CreatedAt: start.UTC().Truncate(time.Second), EndsAt: end.UTC().Truncate(time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (e *silenceEnv) silenceUntil(t *testing.T, end time.Time) {
	t.Helper()
	putSilence(t, e.store, "nyc-nas", e.h.clock.Now(), end)
}

func namedSnap(name string, seq uint64, state State, at, since time.Time) alertSnapshot {
	target := nasTarget()
	target.Name = name
	return alertSnapshot{
		Sequence: seq, Name: name, State: state, Flapping: false,
		Check: "tcp:445", Layer: layerService, Err: errors.New("connection refused"),
		Since: since, At: at, Failures: 3,
		Path:      pathInfo{Kind: "direct", Endpoint: "", DERP: "", Latency: 0},
		DownSince: since, Removed: false, Dirty: true, Target: target,
	}
}

func waitAck(t *testing.T, f *fakeAlerts, name string, seq uint64) {
	t.Helper()
	eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.acked[name] >= seq
	})
}

func waitSilenced(t *testing.T, h *notifyHarness, typ EventType) {
	t.Helper()
	eventually(t, func() bool {
		return testutil.ToFloat64(h.n.m.silencedC.WithLabelValues(string(typ))) == 1
	})
}

func assertNoDropped(t *testing.T, h *notifyHarness) {
	t.Helper()
	if n := testutil.CollectAndCount(h.n.m.droppedC); n != 0 {
		t.Fatalf("tailwatch_notify_dropped_total changed (%d series)", n)
	}
}

// tickWhileSilenced advances one reconcile interval and waits until snap is
// applied, so the loop has recorded the silence before a later advance.
func (e *silenceEnv) tickWhileSilenced(t *testing.T, snap alertSnapshot) {
	t.Helper()
	e.h.alert.setSnapshot(snap)
	e.h.clock.Advance(reconcileInterval)
	waitAck(t, e.h.alert, snap.Name, snap.Sequence)
}

// tickTo advances to at and waits until a probe target is reconciled, which
// happens after release on that tick.
func (e *silenceEnv) tickTo(t *testing.T, at time.Time, seq uint64) {
	t.Helper()
	e.h.alert.setSnapshot(namedSnap("probe", seq, StateUp, at, time.Time{}))
	e.h.clock.Advance(at.Sub(e.h.clock.Now()))
	waitAck(t, e.h.alert, "probe", seq)
}

func TestSilencedDownOpensNothing(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	end := e.h.clock.Now().Add(2 * time.Hour)
	e.silenceUntil(t, end)
	e.h.n.ObserveTransition(downTransition(1, e.h.clock.Now()))
	waitSilenced(t, e.h, EventDown)
	if e.sink.callCount() != 0 || len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("calls %d incidents %d", e.sink.callCount(), len(e.h.n.openIncidents()))
	}
	assertNoDropped(t, e.h)
	out := e.logs.String()
	for _, want := range []string{"notification silenced", `"target":"nyc-nas"`, `"type":"target.down"`, end.Format(time.RFC3339)} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %s:\n%s", want, out)
		}
	}
}

func TestSilencedFlappingIsWithheld(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	e.silenceUntil(t, e.h.clock.Now().Add(time.Hour))
	tr := downTransition(1, e.h.clock.Now())
	tr.Flapping = true
	e.h.n.ObserveTransition(tr)
	waitSilenced(t, e.h, EventFlapping)
	if got := testutil.ToFloat64(e.h.n.m.silencedC.WithLabelValues(string(EventDown))); got != 0 {
		t.Fatalf("down counter %v", got)
	}
	if e.sink.callCount() != 0 || len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("flap was sent: calls %d incidents %d", e.sink.callCount(), len(e.h.n.openIncidents()))
	}
	if _, err := e.store.remove(tr.Target.Name); err != nil {
		t.Fatal(err)
	}
	setCleanSnapshot(t, e.h.alert, namedSnap(tr.Target.Name, tr.Sequence, StateDown, tr.At, tr.Since))
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 2)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventDown {
		t.Fatalf("flap release %+v", got)
	}
	if len(e.h.n.openIncidents()) != 1 {
		t.Fatalf("incidents %d", len(e.h.n.openIncidents()))
	}
	if n := strings.Count(e.logs.String(), "silence ended"); n != 1 {
		t.Fatalf("silence ended logged %d times:\n%s", n, e.logs.String())
	}
}

func TestSilencedEscalationKeepsWarnIncident(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	opened := e.h.n.openIncidents()
	if len(opened) != 1 || opened[0].Down.Severity != SeverityWarn {
		t.Fatalf("warn incident %+v", opened)
	}
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
	waitSilenced(t, e.h, EventDown)
	if e.sink.callCount() != 1 {
		t.Fatalf("escalation was sent: %v", e.sink.eventTypes(t))
	}
	for _, ev := range deliveredEvents(t, e.sink) {
		if ev.Type == EventRecovered || ev.Reason == reasonEscalated {
			t.Fatalf("escalated recovery %+v", ev)
		}
	}
	still := e.h.n.openIncidents()
	if len(still) != 1 || still[0].ID != opened[0].ID || still[0].Down.Severity != SeverityWarn {
		t.Fatalf("incident changed: %+v", still)
	}
}

func TestRecoveryUnderSilenceIsSent(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(downTransition(1, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	downID := deliveredEvents(t, e.sink)[0].ID
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(upTransition(2, now))
	eventually(t, func() bool { return e.sink.callCount() == 2 })
	got := deliveredEvents(t, e.sink)
	if got[1].Type != EventRecovered || got[1].DownEventID != downID {
		t.Fatalf("recovery %+v", got[1])
	}
}

func TestDownAndUpInsideSilenceSendsNothing(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(downTransition(1, now))
	waitSilenced(t, e.h, EventDown)
	e.h.n.ObserveTransition(upTransition(2, now))
	waitAck(t, e.h.alert, "nyc-nas", 2)
	if e.sink.callCount() != 0 || len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("calls %d incidents %d", e.sink.callCount(), len(e.h.n.openIncidents()))
	}
}

func TestQueuedDownSurvivesNewSilence(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	release := make(chan struct{})
	e.sink.block = release
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(downTransition(1, now))
	eventually(t, func() bool { return len(e.h.n.openIncidents()) == 1 })
	e.silenceUntil(t, now.Add(time.Hour))
	close(release)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	if deliveredEvents(t, e.sink)[0].Type != EventDown {
		t.Fatal("the down queued before the silence was not delivered")
	}
}

func TestSilenceExpiryPagesOnce(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 30*time.Minute)
	start := e.h.clock.Now()
	since := start
	end := start.Add(90 * time.Minute)
	e.silenceUntil(t, end)
	e.tickWhileSilenced(t, namedSnap("nyc-nas", 1, StateDown, start, since))
	if e.sink.callCount() != 0 || len(e.h.n.openIncidents()) != 0 {
		t.Fatal("the down was sent during the silence")
	}
	e.tickTo(t, end, 2)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventDown || got[0].Late {
		t.Fatalf("page %+v", got)
	}
	if !got[0].Time.Time().Equal(end) || got[0].Since == nil || !got[0].Since.Time().Equal(since) {
		t.Fatalf("time %s since %v", got[0].Time.Time(), got[0].Since)
	}
	out := e.logs.String()
	if !strings.Contains(out, "silence ended") || !strings.Contains(out, `"target":"nyc-nas"`) ||
		!strings.Contains(out, `"paged":true`) {
		t.Fatalf("release log:\n%s", out)
	}
}

func TestSilenceReleaseRunsBeforeReconcile(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 30*time.Minute)
	start := e.h.clock.Now()
	end := start.Add(90 * time.Minute)
	e.silenceUntil(t, end)
	e.h.n.ObserveTransition(downTransition(1, start))
	waitSilenced(t, e.h, EventDown)
	e.h.alert.setSnapshot(namedSnap("nyc-nas", 2, StateDown, start, start))
	e.tickTo(t, end, 3)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventDown || got[0].Late {
		t.Fatalf("page %+v", got)
	}
	if !got[0].Time.Time().Equal(end) {
		t.Fatalf("time %s", got[0].Time.Time())
	}
	assertNoDropped(t, e.h)
}

func TestSilenceEndAfterRecoverySendsNothing(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	start := e.h.clock.Now()
	end := start.Add(time.Hour)
	e.silenceUntil(t, end)
	e.tickWhileSilenced(t, namedSnap("nyc-nas", 1, StateDown, start, start))
	e.h.alert.setSnapshot(namedSnap("nyc-nas", 2, StateUp, start, time.Time{}))
	e.h.clock.Advance(end.Sub(e.h.clock.Now()))
	waitAck(t, e.h.alert, "nyc-nas", 2)
	if e.sink.callCount() != 0 {
		t.Fatalf("sent %v", e.sink.eventTypes(t))
	}
	if !strings.Contains(e.logs.String(), `"paged":false`) {
		t.Fatalf("log:\n%s", e.logs.String())
	}
}

func TestSilenceEndKeepsExistingIncident(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	start := e.h.clock.Now()
	end := start.Add(time.Hour)
	e.h.n.ObserveTransition(downTransition(1, start))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	opened := e.h.n.openIncidents()
	e.silenceUntil(t, end)
	e.tickWhileSilenced(t, namedSnap("nyc-nas", 2, StateDown, start, start))
	e.tickTo(t, end, 3)
	if e.sink.callCount() != 1 {
		t.Fatalf("second down sent: %v", e.sink.eventTypes(t))
	}
	still := e.h.n.openIncidents()
	if len(still) != 1 || still[0].ID != opened[0].ID {
		t.Fatalf("incident %+v", still)
	}
	if n := testutil.CollectAndCount(e.h.n.m.silencedC); n != 0 {
		t.Fatalf("tailwatch_notify_silenced_total changed (%d series)", n)
	}
	out := e.logs.String()
	if strings.Contains(out, "notification silenced") || strings.Contains(out, "silence ended") {
		t.Fatalf("log:\n%s", out)
	}
}

// A restored snapshot names no check. Its fallback severity can outrank the
// open warn incident, and a silence still leaves that incident alone.
func TestSilenceChecklessSnapshotChangesNothing(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	opened := e.h.n.openIncidents()
	if len(opened) != 1 || opened[0].Down.Severity != SeverityWarn {
		t.Fatalf("warn incident %+v", opened)
	}
	e.silenceUntil(t, now.Add(time.Hour))
	tr := tieredTransition(t, 2, StateDown, pageTier, now)
	tr.Check = ""
	if downSeverity(tr, nil) != SeverityPage {
		t.Fatalf("fallback severity %s", downSeverity(tr, nil))
	}
	e.h.n.ObserveTransition(tr)
	waitAck(t, e.h.alert, tr.Target.Name, tr.Sequence)
	if e.sink.callCount() != 1 {
		t.Fatalf("new events %v", e.sink.eventTypes(t))
	}
	still := e.h.n.openIncidents()
	if len(still) != 1 || still[0].ID != opened[0].ID || still[0].Down.Severity != SeverityWarn {
		t.Fatalf("incident %+v", still)
	}
	if n := testutil.CollectAndCount(e.h.n.m.silencedC); n != 0 {
		t.Fatalf("tailwatch_notify_silenced_total changed (%d series)", n)
	}
	out := e.logs.String()
	if strings.Contains(out, "notification silenced") {
		t.Fatalf("log:\n%s", out)
	}
	setCleanSnapshot(t, e.h.alert, alertSnapshot{
		Sequence: tr.Sequence, Name: tr.Target.Name, State: StateDown, Flapping: false,
		Check: tr.Check, Layer: tr.Layer, Err: tr.Err, Since: tr.Since, At: tr.At,
		Failures: tr.Failures, Path: tr.Path, DownSince: tr.DownSince, Removed: false, Dirty: false,
		Target: tr.Target,
	})
	endSilence(t, e)
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	if e.sink.callCount() != 1 {
		t.Fatalf("events after silence %v", e.sink.eventTypes(t))
	}
	if strings.Contains(e.logs.String(), "silence ended") {
		t.Fatalf("log:\n%s", e.logs.String())
	}
	if later := e.h.n.openIncidents(); len(later) != 1 || later[0].ID != opened[0].ID ||
		later[0].Down.Severity != SeverityWarn {
		t.Fatalf("incident after silence %+v", later)
	}
}

func TestSilenceDeleteReleasesWithinOneTick(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	start := e.h.clock.Now()
	e.silenceUntil(t, start.Add(2*time.Hour))
	e.h.n.ObserveTransition(downTransition(1, start))
	waitSilenced(t, e.h, EventDown)
	if _, err := e.store.remove("nyc-nas"); err != nil {
		t.Fatal(err)
	}
	e.h.alert.setSnapshot(namedSnap("nyc-nas", 1, StateDown, start, start))
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 2)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventDown {
		t.Fatalf("delete release %+v", got)
	}
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 3)
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 4)
	if later := deliveredEvents(t, e.sink); len(later) != 1 {
		t.Fatalf("later ticks %+v", later)
	}
	if n := strings.Count(e.logs.String(), "silence ended"); n != 1 {
		t.Fatalf("silence ended logged %d times:\n%s", n, e.logs.String())
	}
}

func TestSilenceReleaseSkipsRemovedTarget(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	start := e.h.clock.Now()
	e.silenceUntil(t, start.Add(2*time.Hour))
	e.h.n.ObserveTransition(downTransition(1, start))
	waitSilenced(t, e.h, EventDown)
	snap := namedSnap("nyc-nas", 2, StateDown, start, start)
	snap.Removed = true
	e.h.alert.setSnapshot(snap)
	if _, err := e.store.remove("nyc-nas"); err != nil {
		t.Fatal(err)
	}
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 3)
	waitAck(t, e.h.alert, snap.Name, snap.Sequence)
	if e.sink.callCount() != 0 || len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("removed target was paged: calls %d incidents %d", e.sink.callCount(), len(e.h.n.openIncidents()))
	}
}

// setCleanSnapshot stores s without a dirty mark. Reconcile applies only
// dirty snapshots, so a release has to record the sequence itself.
func setCleanSnapshot(t *testing.T, f *fakeAlerts, s alertSnapshot) {
	t.Helper()
	f.setSnapshot(s)
	f.mu.Lock()
	f.dirty[s.Name] = false
	f.mu.Unlock()
}

func TestSilenceReleaseSupersedesQueuedTransitions(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	start := e.h.clock.Now()
	e.silenceUntil(t, start.Add(2*time.Hour))
	e.h.n.ObserveTransition(downTransition(1, start))
	waitSilenced(t, e.h, EventDown)
	if _, err := e.store.remove("nyc-nas"); err != nil {
		t.Fatal(err)
	}
	setCleanSnapshot(t, e.h.alert, namedSnap("nyc-nas", 4, StateDown, start, start))
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	waitAck(t, e.h.alert, "nyc-nas", 4)
	e.h.n.ObserveTransition(upTransition(2, start))
	e.h.n.ObserveTransition(downTransition(3, start))
	barrier := upTransition(5, e.h.clock.Now())
	barrier.Target.Name = "barrier"
	e.h.n.ObserveTransition(barrier)
	waitAck(t, e.h.alert, "barrier", 5)
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventDown {
		t.Fatalf("events %+v", got)
	}
}

func TestSilenceReleaseKeepsQueuedRecoveryOfOpenIncident(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	warn := deliveredEvents(t, e.sink)[0]
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
	waitSilenced(t, e.h, EventDown)
	if _, err := e.store.remove(warn.Target.Name); err != nil {
		t.Fatal(err)
	}
	next := tieredTransition(t, 4, StateDown, warnTier, now)
	setCleanSnapshot(t, e.h.alert, alertSnapshot{
		Sequence: next.Sequence, Name: next.Target.Name, State: StateDown, Flapping: false,
		Check: next.Check, Layer: next.Layer, Err: next.Err, Since: next.Since, At: next.At,
		Failures: next.Failures, Path: next.Path, DownSince: next.DownSince, Removed: false, Dirty: false,
		Target: next.Target,
	})
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	e.h.n.ObserveTransition(upTransition(3, now))
	e.h.n.ObserveTransition(tieredTransition(t, 4, StateDown, warnTier, now))
	barrier := upTransition(5, e.h.clock.Now())
	barrier.Target.Name = "barrier"
	e.h.n.ObserveTransition(barrier)
	waitAck(t, e.h.alert, "barrier", 5)
	open := e.h.n.openIncidents()
	if len(open) != 1 || open[0].ID == warn.ID {
		t.Fatalf("open %+v", open)
	}
	eventually(t, func() bool { return e.sink.callCount() == 3 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 3 {
		t.Fatalf("events %+v", got)
	}
	if got[0].Type != EventDown || got[0].ID != warn.ID || got[0].Severity != SeverityWarn {
		t.Fatalf("original down %+v", got[0])
	}
	if got[1].Type != EventRecovered || got[1].DownEventID != warn.ID || got[1].Reason != "" {
		t.Fatalf("recovery %+v", got[1])
	}
	if got[2].Type != EventDown || got[2].Severity != SeverityWarn || got[2].Check != warnTier || got[2].ID == warn.ID {
		t.Fatalf("new down %+v", got[2])
	}
	if open[0].ID != got[2].ID || open[0].Down.Severity != SeverityWarn {
		t.Fatalf("open %+v", open)
	}
}

func TestSilenceReleaseLeavesUpSnapshotToQueue(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	warn := deliveredEvents(t, e.sink)[0]
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
	waitSilenced(t, e.h, EventDown)
	if _, err := e.store.remove(warn.Target.Name); err != nil {
		t.Fatal(err)
	}
	setCleanSnapshot(t, e.h.alert, namedSnap("nyc-nas", 3, StateUp, now, time.Time{}))
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	e.h.n.ObserveTransition(upTransition(3, now))
	barrier := upTransition(5, e.h.clock.Now())
	barrier.Target.Name = "barrier"
	e.h.n.ObserveTransition(barrier)
	waitAck(t, e.h.alert, "barrier", 5)
	eventually(t, func() bool { return e.sink.callCount() == 2 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 2 || got[0].ID != warn.ID || got[0].Type != EventDown ||
		got[1].Type != EventRecovered || got[1].DownEventID != warn.ID || got[1].Reason != "" {
		t.Fatalf("events %+v", got)
	}
	if len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("open %+v", e.h.n.openIncidents())
	}
}

func TestSilenceEndEscalatesWithheldPage(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	warn := deliveredEvents(t, e.sink)[0]
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
	waitSilenced(t, e.h, EventDown)
	if e.sink.callCount() != 1 {
		t.Fatalf("escalation was sent during the silence: %v", e.sink.eventTypes(t))
	}
	esc := tieredTransition(t, 4, StateDown, pageTier, now)
	setCleanSnapshot(t, e.h.alert, alertSnapshot{
		Sequence: esc.Sequence, Name: esc.Target.Name, State: StateDown, Flapping: false,
		Check: esc.Check, Layer: esc.Layer, Err: esc.Err, Since: esc.Since, At: esc.At,
		Failures: esc.Failures, Path: esc.Path, DownSince: esc.DownSince, Removed: false, Dirty: false,
		Target: esc.Target,
	})
	if _, err := e.store.remove(esc.Target.Name); err != nil {
		t.Fatal(err)
	}
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 5)
	eventually(t, func() bool { return e.sink.callCount() == 3 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 3 {
		t.Fatalf("events %+v", got)
	}
	closed, pageDown := got[1], got[2]
	if closed.Type != EventRecovered || closed.Reason != reasonEscalated || closed.DownEventID != warn.ID {
		t.Fatalf("escalated close %+v", closed)
	}
	if pageDown.Type != EventDown || pageDown.Severity != SeverityPage || pageDown.Check != pageTier {
		t.Fatalf("page down %+v", pageDown)
	}
	open := e.h.n.openIncidents()
	if len(open) != 1 || open[0].ID != pageDown.ID || open[0].Down.Severity != SeverityPage {
		t.Fatalf("open %+v", open)
	}
}

func TestExtendingSilenceReleasesNothing(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	start := e.h.clock.Now()
	e.silenceUntil(t, start.Add(2*time.Hour))
	e.tickWhileSilenced(t, namedSnap("nyc-nas", 1, StateDown, start, start))
	putSilence(t, e.store, "nyc-nas", start, start.Add(4*time.Hour))
	e.tickTo(t, start.Add(2*time.Hour), 2)
	if e.sink.callCount() != 0 || strings.Contains(e.logs.String(), "silence ended") {
		t.Fatalf("extension released a page:\n%s", e.logs.String())
	}
}

func TestSuppressedSilenceEndSendsNothing(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	start := e.h.clock.Now()
	end := start.Add(time.Hour)
	e.silenceUntil(t, end)
	e.tickWhileSilenced(t, namedSnap("nyc-nas", 1, StateSuppressed, start, start))
	e.tickTo(t, end, 2)
	if e.sink.callCount() != 0 || len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("suppressed target was paged: %v", e.sink.eventTypes(t))
	}
	if strings.Contains(e.logs.String(), "silence ended") {
		t.Fatalf("a silence that withheld nothing was released:\n%s", e.logs.String())
	}
}

// midFlapSnapshot is the view the alerter paints while a target is flapping
// after a down: emitted state stays DOWN, with that down's check, since and
// DownSince.
func midFlapSnapshot(down Transition, seq uint64) alertSnapshot {
	return alertSnapshot{
		Sequence: seq, Name: down.Target.Name, State: StateDown, Flapping: true,
		Check: down.Check, Layer: down.Layer, Err: down.Err,
		Since: down.Since, At: down.At, Failures: down.Failures,
		Path: down.Path, DownSince: down.DownSince, Removed: false, Dirty: false,
		Target: down.Target,
	}
}

func startFlapSilence(t *testing.T) (*silenceEnv, Transition) {
	t.Helper()
	e := startSilenced(t, 0)
	start := e.h.clock.Now()
	e.silenceUntil(t, start.Add(2*time.Hour))
	down := downTransition(1, start)
	e.h.n.ObserveTransition(down)
	waitSilenced(t, e.h, EventDown)
	flap := downTransition(2, start)
	flap.Flapping = true
	flap.To = StateDown
	e.h.n.ObserveTransition(flap)
	waitSilenced(t, e.h, EventFlapping)
	waitAck(t, e.h.alert, flap.Target.Name, flap.Sequence)
	return e, down
}

func endSilence(t *testing.T, e *silenceEnv) {
	t.Helper()
	if _, err := e.store.remove("nyc-nas"); err != nil {
		t.Fatal(err)
	}
}

func isWithheld(n *notifier, name string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.withheld[name]
}

func flapWatermark(n *notifier, name string) (uint64, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	rel, ok := n.flapReleased[name]
	return rel, ok
}

func TestSilenceEndWhileFlappingSendsFlapping(t *testing.T) {
	t.Parallel()
	e, down := startFlapSilence(t)
	setCleanSnapshot(t, e.h.alert, midFlapSnapshot(down, 2))
	endSilence(t, e)
	at := e.h.clock.Now().Add(reconcileInterval)
	e.tickTo(t, at, 8)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventFlapping || got[0].Severity != SeverityWarn {
		t.Fatalf("flap release %+v", got)
	}
	if len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("incidents %d", len(e.h.n.openIncidents()))
	}
	if got[0].Since == nil || !got[0].Since.Time().Equal(down.Since) || !got[0].Time.Time().Equal(at) {
		t.Fatalf("flap time %s since %v", got[0].Time.Time(), got[0].Since)
	}
	if !strings.Contains(e.logs.String(), `"paged":true`) {
		t.Fatalf("release log:\n%s", e.logs.String())
	}
	up := upTransition(3, e.h.clock.Now())
	e.h.n.ObserveTransition(up)
	e.h.alert.setSnapshot(alertSnapshot{
		Sequence: up.Sequence, Name: up.Target.Name, State: StateUp, Flapping: false,
		Check: up.Check, Layer: up.Layer, Err: up.Err, Since: up.Since, At: up.At,
		Failures: up.Failures, Path: up.Path, DownSince: up.DownSince, Removed: false, Dirty: true,
		Target: up.Target,
	})
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	if later := deliveredEvents(t, e.sink); len(later) != 1 || later[0].Type != EventFlapping {
		t.Fatalf("after settle %+v", later)
	}
	if len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("incident after settle: %+v", e.h.n.openIncidents())
	}
}

func TestSilenceEndWhileFlappingThenSettlesDown(t *testing.T) {
	t.Parallel()
	e, down := startFlapSilence(t)
	setCleanSnapshot(t, e.h.alert, midFlapSnapshot(down, 2))
	endSilence(t, e)
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 8)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	settled := midFlapSnapshot(down, 3)
	settled.Flapping = false
	settled.At = e.h.clock.Now()
	e.h.alert.setSnapshot(settled)
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	eventually(t, func() bool { return e.sink.callCount() == 2 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 2 || got[0].Type != EventFlapping || got[1].Type != EventDown {
		t.Fatalf("settle down %+v", got)
	}
	if len(e.h.n.openIncidents()) != 1 {
		t.Fatalf("incidents %d", len(e.h.n.openIncidents()))
	}
}

func TestSilenceEndDirtyFlapSendsOneFlapping(t *testing.T) {
	t.Parallel()
	e, down := startFlapSilence(t)
	e.h.alert.setSnapshot(midFlapSnapshot(down, 2))
	endSilence(t, e)
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 8)
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventFlapping {
		t.Fatalf("dirty flap release %+v", got)
	}
	if len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("incidents %d", len(e.h.n.openIncidents()))
	}
	e.h.alert.mu.Lock()
	dirty := e.h.alert.dirty[down.Target.Name]
	e.h.alert.mu.Unlock()
	if dirty {
		t.Fatal("flapping snapshot still dirty")
	}
}

func TestSilenceFlapAfterExpiryIsNotReleasedTwice(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	start := e.h.clock.Now()
	e.silenceUntil(t, start.Add(2*time.Hour))
	down := downTransition(1, start)
	e.h.n.ObserveTransition(down)
	waitSilenced(t, e.h, EventDown)
	endSilence(t, e)
	flap := downTransition(2, start)
	flap.Flapping = true
	flap.To = StateDown
	e.h.n.ObserveTransition(flap)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	if isWithheld(e.h.n, flap.Target.Name) {
		t.Fatal("normal flap left the target withheld")
	}
	setCleanSnapshot(t, e.h.alert, midFlapSnapshot(flap, 2))
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 8)
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	eventually(t, func() bool { return e.sink.callCount() >= 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventFlapping {
		t.Fatalf("events %+v", got)
	}
	if len(e.h.n.openIncidents()) != 0 {
		t.Fatalf("incidents %d", len(e.h.n.openIncidents()))
	}
}

func TestSilenceNormalDownAfterExpiryClearsWithheld(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.silenceUntil(t, now.Add(time.Hour))
	down := downTransition(1, now)
	e.h.n.ObserveTransition(down)
	waitSilenced(t, e.h, EventDown)
	endSilence(t, e)
	e.h.n.ObserveTransition(upTransition(2, now))
	e.h.n.ObserveTransition(downTransition(3, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventDown {
		t.Fatalf("events %+v", got)
	}
	if isWithheld(e.h.n, down.Target.Name) {
		t.Fatal("normal down left the target withheld")
	}
}

func TestSilenceNormalEscalationAfterExpiryClearsWithheld(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	warn := deliveredEvents(t, e.sink)[0]
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
	waitSilenced(t, e.h, EventDown)
	endSilence(t, e)
	e.h.n.ObserveTransition(tieredTransition(t, 3, StateDown, pageTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 3 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 3 {
		t.Fatalf("events %+v", got)
	}
	if got[1].Type != EventRecovered || got[1].Reason != reasonEscalated || got[1].DownEventID != warn.ID {
		t.Fatalf("escalated recovery %+v", got[1])
	}
	if got[2].Type != EventDown || got[2].Severity != SeverityPage || got[2].Check != pageTier {
		t.Fatalf("page down %+v", got[2])
	}
	if isWithheld(e.h.n, warn.Target.Name) {
		t.Fatal("normal escalation left the target withheld")
	}
}

func TestSilenceFlapReleaseDropsQueuedDown(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.silenceUntil(t, now.Add(time.Hour))
	down := downTransition(1, now)
	e.h.n.ObserveTransition(down)
	waitSilenced(t, e.h, EventDown)
	endSilence(t, e)
	setCleanSnapshot(t, e.h.alert, midFlapSnapshot(down, 4))
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	e.h.n.ObserveTransition(upTransition(2, now))
	e.h.n.ObserveTransition(downTransition(3, now))
	flap := upTransition(4, now)
	flap.Flapping = true
	e.h.n.ObserveTransition(flap)
	barrier := upTransition(5, e.h.clock.Now())
	barrier.Target.Name = "barrier"
	e.h.n.ObserveTransition(barrier)
	waitAck(t, e.h.alert, "barrier", 5)
	if open := e.h.n.openIncidents(); len(open) != 0 {
		t.Fatalf("open %+v", open)
	}
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventFlapping {
		t.Fatalf("events %+v", got)
	}
}

func TestSilenceFlapReleaseKeepsDroppedRecovery(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	warn := deliveredEvents(t, e.sink)[0]
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
	waitSilenced(t, e.h, EventDown)
	if _, err := e.store.remove(warn.Target.Name); err != nil {
		t.Fatal(err)
	}
	flap := tieredTransition(t, 4, StateUp, pageTier, now)
	snap := midFlapSnapshot(flap, 4)
	snap.State = StateUp
	snap.Dirty = true
	e.h.alert.setSnapshot(snap)
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	eventually(t, func() bool { return e.sink.callCount() == 3 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 3 || got[0].Type != EventDown || got[0].ID != warn.ID || got[0].Severity != SeverityWarn {
		t.Fatalf("events %+v", got)
	}
	first, second := got[1], got[2]
	if first.Type == EventRecovered && second.Type == EventFlapping {
		first, second = second, first
	}
	if first.Type != EventFlapping || second.Type != EventRecovered ||
		second.DownEventID != warn.ID || second.Reason != "" {
		t.Fatalf("events %+v", got)
	}
	if open := e.h.n.openIncidents(); len(open) != 0 {
		t.Fatalf("open %+v", open)
	}
}

func TestSilenceFlapReleaseKeepsQueuedRecovery(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	warn := deliveredEvents(t, e.sink)[0]
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
	waitSilenced(t, e.h, EventDown)
	if _, err := e.store.remove(warn.Target.Name); err != nil {
		t.Fatal(err)
	}
	flap := tieredTransition(t, 4, StateUp, pageTier, now)
	flap.Flapping = true
	snap := midFlapSnapshot(flap, 4)
	snap.State = StateUp
	setCleanSnapshot(t, e.h.alert, snap)
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	e.h.n.ObserveTransition(upTransition(3, now))
	e.h.n.ObserveTransition(flap)
	barrier := upTransition(5, e.h.clock.Now())
	barrier.Target.Name = "barrier"
	e.h.n.ObserveTransition(barrier)
	waitAck(t, e.h.alert, "barrier", 5)
	if open := e.h.n.openIncidents(); len(open) != 0 {
		t.Fatalf("open %+v", open)
	}
	eventually(t, func() bool { return e.sink.callCount() == 3 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 3 {
		t.Fatalf("events %+v", got)
	}
	if got[0].Type != EventDown || got[0].ID != warn.ID || got[0].Severity != SeverityWarn {
		t.Fatalf("warn down %+v", got[0])
	}
	if got[1].Type != EventFlapping || got[1].Reason == reasonEscalated {
		t.Fatalf("flap %+v", got[1])
	}
	if got[2].Type != EventRecovered || got[2].DownEventID != warn.ID || got[2].Reason != "" {
		t.Fatalf("recovery %+v", got[2])
	}
}

func TestSilenceFlapReleaseKeepsOpenIncident(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	warn := deliveredEvents(t, e.sink)[0]
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
	waitSilenced(t, e.h, EventDown)
	flap := tieredTransition(t, 3, StateDown, pageTier, now)
	flap.To = StateUp
	flap.Flapping = true
	e.h.n.ObserveTransition(flap)
	waitSilenced(t, e.h, EventFlapping)
	if _, err := e.store.remove(warn.Target.Name); err != nil {
		t.Fatal(err)
	}
	setCleanSnapshot(t, e.h.alert, midFlapSnapshot(flap, 3))
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	eventually(t, func() bool { return e.sink.callCount() >= 2 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 2 || got[0].ID != warn.ID || got[0].Type != EventDown || got[1].Type != EventFlapping {
		t.Fatalf("events %+v", got)
	}
	open := e.h.n.openIncidents()
	if len(open) != 1 || open[0].ID != warn.ID || open[0].Down.Severity != SeverityWarn {
		t.Fatalf("open %+v", open)
	}
}

func TestSilenceFlapCoverageSurvivesMonitorEdit(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.silenceUntil(t, now.Add(time.Hour))
	down := downTransition(1, now)
	e.h.n.ObserveTransition(down)
	waitSilenced(t, e.h, EventDown)
	endSilence(t, e)
	setCleanSnapshot(t, e.h.alert, midFlapSnapshot(down, 4))
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	if got := deliveredEvents(t, e.sink); len(got) != 1 || got[0].Type != EventFlapping {
		t.Fatalf("flap %+v", got)
	}
	e.h.n.closeRemoved("nyc-nas")
	e.h.n.ObserveTransition(downTransition(3, now))
	barrier := upTransition(5, e.h.clock.Now())
	barrier.Target.Name = "barrier"
	e.h.n.ObserveTransition(barrier)
	waitAck(t, e.h.alert, "barrier", 5)
	if open := e.h.n.openIncidents(); len(open) != 0 {
		t.Fatalf("open %+v", open)
	}
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 1 || got[0].Type != EventFlapping {
		t.Fatalf("events %+v", got)
	}
}

func TestSilenceFlapReleaseDropsQueuedEscalation(t *testing.T) {
	t.Parallel()
	e := startSilenced(t, 0)
	now := e.h.clock.Now()
	e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	warn := deliveredEvents(t, e.sink)[0]
	e.silenceUntil(t, now.Add(time.Hour))
	e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
	waitSilenced(t, e.h, EventDown)
	endSilence(t, e)
	flap := tieredTransition(t, 5, StateDown, pageTier, now)
	setCleanSnapshot(t, e.h.alert, midFlapSnapshot(flap, 5))
	e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
	e.h.n.ObserveTransition(tieredTransition(t, 4, StateDown, pageTier, now))
	barrier := upTransition(6, e.h.clock.Now())
	barrier.Target.Name = "barrier"
	e.h.n.ObserveTransition(barrier)
	waitAck(t, e.h.alert, "barrier", 6)
	open := e.h.n.openIncidents()
	if len(open) != 1 || open[0].ID != warn.ID || open[0].Down.Severity != SeverityWarn {
		t.Fatalf("open %+v", open)
	}
	eventually(t, func() bool { return e.sink.callCount() == 2 })
	got := deliveredEvents(t, e.sink)
	if len(got) != 2 || got[0].Type != EventDown || got[0].ID != warn.ID || got[0].Severity != SeverityWarn {
		t.Fatalf("warn down %+v", got)
	}
	if got[1].Type != EventFlapping {
		t.Fatalf("flap %+v", got[1])
	}
}

func TestSilenceFlapWatermarkIsCleared(t *testing.T) {
	t.Parallel()
	t.Run("later transition", func(t *testing.T) {
		t.Parallel()
		e := startSilenced(t, 0)
		now := e.h.clock.Now()
		e.silenceUntil(t, now.Add(time.Hour))
		down := downTransition(1, now)
		e.h.n.ObserveTransition(down)
		waitSilenced(t, e.h, EventDown)
		endSilence(t, e)
		setCleanSnapshot(t, e.h.alert, midFlapSnapshot(down, 4))
		e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
		if rel, ok := flapWatermark(e.h.n, down.Target.Name); !ok || rel != 4 {
			t.Fatalf("watermark %d present %v", rel, ok)
		}
		up := upTransition(6, e.h.clock.Now())
		up.Flapping = false
		e.h.n.ObserveTransition(up)
		waitAck(t, e.h.alert, up.Target.Name, 6)
		if _, ok := flapWatermark(e.h.n, up.Target.Name); ok {
			t.Fatal("watermark remained")
		}
	})
	t.Run("removal", func(t *testing.T) {
		t.Parallel()
		e := startSilenced(t, 0)
		now := e.h.clock.Now()
		e.h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
		eventually(t, func() bool { return e.sink.callCount() == 1 })
		warn := deliveredEvents(t, e.sink)[0]
		e.silenceUntil(t, now.Add(time.Hour))
		e.h.n.ObserveTransition(tieredTransition(t, 2, StateDown, pageTier, now))
		waitSilenced(t, e.h, EventDown)
		endSilence(t, e)
		flap := tieredTransition(t, 4, StateDown, pageTier, now)
		setCleanSnapshot(t, e.h.alert, midFlapSnapshot(flap, 4))
		e.tickTo(t, e.h.clock.Now().Add(reconcileInterval), 9)
		if rel, ok := flapWatermark(e.h.n, warn.Target.Name); !ok || rel != 4 {
			t.Fatalf("watermark %d present %v", rel, ok)
		}
		// Sequence 4 is above the reconciled down and not past the watermark,
		// so the removal itself has to drop the watermark.
		removed := namedSnap(warn.Target.Name, 4, StateDown, now, now)
		removed.Removed = true
		e.h.alert.setSnapshot(removed)
		e.h.clock.Advance(reconcileInterval)
		eventually(t, func() bool { return e.sink.callCount() == 3 })
		if _, ok := flapWatermark(e.h.n, warn.Target.Name); ok {
			t.Fatal("watermark remained")
		}
		if open := e.h.n.openIncidents(); len(open) != 0 {
			t.Fatalf("open %+v", open)
		}
		got := deliveredEvents(t, e.sink)
		if len(got) != 3 || got[0].ID != warn.ID || got[0].Type != EventDown || got[1].Type != EventFlapping {
			t.Fatalf("events %+v", got)
		}
		if got[2].Type != EventRecovered || got[2].Reason != reasonRemoved || got[2].DownEventID != warn.ID {
			t.Fatalf("removed %+v", got[2])
		}
	})
}

func TestEscalateUsesCallersRouteTable(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{
		sinks: []SinkConfig{testSink("a")}, stateDir: "", tags: nil, intake: 0, scripts: nil, clock: nil,
	})
	route := func(sev Severity) *routeTable {
		return newRouteTable([]Route{{
			Name: "r", Severity: sev, Names: []string{"a"}, Indexes: []int{0},
			Missing: nil, Mention: "", Source: "",
		}})
	}
	original := route(SeverityWarn)
	target := nasTarget()
	target.Route = "r"
	tr := downTransition(2, h.clock.Now())
	tr.From = StateDown
	tr.Target = target
	if downSeverity(tr, original) != SeverityWarn || downSeverity(tr, route(SeverityPage)) != SeverityPage {
		t.Fatalf("severity %s under the warn table, %s under the page table",
			downSeverity(tr, original), downSeverity(tr, route(SeverityPage)))
	}
	ev := newDownEventIn("evt_warn", h.n.cfg.Collector, tr, original)
	h.n.mu.Lock()
	defer h.n.mu.Unlock()
	h.n.routes.Store(route(SeverityPage))
	inc := h.n.b.openIncident(ev, targetDefOf(target), tr.Since, []string{"a"}, "")
	if h.n.escalateLocked(inc, tr, original) {
		t.Fatal("escalated")
	}
	still := h.n.b.openIncidentFor(target.Name)
	if still == nil || still.ID != inc.ID || still.Status != incidentOpen ||
		still.Down.Severity != SeverityWarn || still.Recovery != nil {
		t.Fatalf("open %+v", still)
	}
}

type restoreProbe struct {
	n int
}

func (r *restoreProbe) Restore(string, time.Time) error {
	r.n++
	return nil
}

func TestSilenceRestartDoesNotRestore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logs := &bytes.Buffer{}
	h := newHarness(t, harnessOpts{
		sinks: []SinkConfig{testSink("hook")}, stateDir: dir, tags: nil, intake: 0, scripts: nil, clock: nil,
	})
	h.n.log = slog.New(slog.NewJSONHandler(logs, nil))
	store := newSilenceStore(dir, h.clock, h.n.log)
	h.n.cfg.Silences = store
	h.start(t)
	now := h.clock.Now()
	putSilence(t, store, "nyc-nas", now, now.Add(time.Hour))
	h.n.ObserveTransition(downTransition(1, now))
	waitSilenced(t, h, EventDown)
	if len(h.n.openIncidents()) != 0 {
		t.Fatal("a silenced outage opened an incident")
	}
	h.n.Stop()

	raw, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	var st notifyState
	if unmarshalErr := json.Unmarshal(raw, &st); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if len(st.Incidents) != 0 {
		t.Fatalf("state file held incidents: %s", raw)
	}

	h.clock.Advance(time.Hour)
	secondLogs := &bytes.Buffer{}
	second := newHarness(t, harnessOpts{
		sinks: []SinkConfig{testSink("hook")}, stateDir: dir, tags: nil, intake: 0, scripts: nil, clock: h.clock,
	})
	second.n.log = slog.New(slog.NewJSONHandler(secondLogs, nil))
	second.n.cfg.Silences = store
	restored := &restoreProbe{n: 0}
	second.n.restoreOpen(map[string]bool{"nyc-nas": true}, restored, nil)
	if restored.n != 0 || len(second.n.openIncidents()) != 0 {
		t.Fatalf("restore calls %d incidents %d", restored.n, len(second.n.openIncidents()))
	}

	snap := namedSnap("nyc-nas", 4, StateDown, now, now)
	second.alert.setSnapshot(snap)
	second.alert.Acknowledge("nyc-nas", 4)
	prev := second.clock.tickers.Load()
	ctx, cancel := context.WithCancel(context.Background())
	second.n.Start(ctx)
	t.Cleanup(func() { cancel(); second.n.Stop() })
	eventually(t, func() bool { return second.clock.tickers.Load() > prev })

	second.alert.setSnapshot(namedSnap("probe", 1, StateUp, second.clock.Now(), time.Time{}))
	second.clock.Advance(reconcileInterval)
	waitAck(t, second.alert, "probe", 1)
	if second.sinks["hook"].callCount() != 0 || strings.Contains(secondLogs.String(), "silence ended") {
		t.Fatalf("first tick released a page:\n%s", secondLogs.String())
	}

	tr := downTransition(1, second.clock.Now())
	tr.From = StateUnknown
	second.n.ObserveTransition(tr)
	eventually(t, func() bool { return second.sinks["hook"].callCount() == 1 })
	got := deliveredEvents(t, second.sinks["hook"])
	if len(got) != 1 || got[0].Type != EventDown {
		t.Fatalf("fresh page %+v", got)
	}
}
