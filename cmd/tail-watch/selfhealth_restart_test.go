package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"tailscale.com/ipn"
	"tailscale.com/tsconst"
	"tailscale.com/tstest"
)

// stepWatch lets a test observe each read. Next signals entered, then returns
// one note, so a receive on entered means the previous note was applied.
type stepWatch struct {
	ch      <-chan ipn.Notify
	done    <-chan struct{}
	entered chan struct{}
}

func (w *stepWatch) Next() (ipn.Notify, error) {
	select {
	case w.entered <- struct{}{}:
	case <-w.done:
		return ipn.Notify{}, errWatchClosed
	}
	select {
	case <-w.done:
		return ipn.Notify{}, errWatchClosed
	case n, ok := <-w.ch:
		if !ok {
			return ipn.Notify{}, errWatchClosed
		}
		return n, nil
	}
}

func (w *stepWatch) Close() error { return nil }

var errWatchClosed = errors.New("closed")

func newRestartClock(start time.Time) *countingClock {
	return &countingClock{
		Clock: tstest.NewClock(tstest.ClockOpts{
			Start: start, Step: 0, TimerChannelSize: 0, FollowRealTime: false,
		}),
		timers:  atomic.Int64{},
		tickers: atomic.Int64{},
	}
}

func restartSink() SinkConfig {
	sc := testSink("pager")
	sc.Type = sinkPagerDuty
	sc.MinSeverity = SeverityPage
	sc.Events = []EventType{EventDown, EventRecovered, EventImpaired, EventCollectorRecovered}
	return sc
}

func downOnlySink() SinkConfig {
	sc := restartSink()
	sc.Events = []EventType{EventDown}
	return sc
}

func impairedOnlySink() SinkConfig {
	sc := restartSink()
	sc.Events = []EventType{EventImpaired}
	return sc
}

// restartRig is one process: a notifier with a state dir and a selfHealth on a
// fake bus, wired the way startCollectors wires them.
type restartRig struct {
	t       *testing.T
	clock   *countingClock
	harness *notifyHarness
	health  *selfHealth
	cancel  context.CancelFunc
	stopped chan struct{}
	notes   chan ipn.Notify
	entered chan struct{}
}

func newRestartRig(t *testing.T, dir string, clock *countingClock) *restartRig {
	t.Helper()
	return newRestartRigSink(t, dir, clock, restartSink())
}

func newRestartRigSink(t *testing.T, dir string, clock *countingClock, sink SinkConfig) *restartRig {
	t.Helper()
	h := newHarness(t, harnessOpts{
		sinks:    []SinkConfig{sink},
		stateDir: dir,
		tags:     nil,
		intake:   0,
		scripts:  nil,
		clock:    clock,
	})
	notes := make(chan ipn.Notify, 1)
	entered := make(chan struct{})
	health := newSelfHealth(selfHealthConfig{
		Log:   discardLog(),
		Clock: clock,
		Watch: func(ctx context.Context, _ ipn.NotifyWatchOpt) (ipnWatch, error) {
			return &stepWatch{ch: notes, done: ctx.Done(), entered: entered}, nil
		},
		Alerter:    nil,
		Notifier:   h.n,
		Registerer: prometheus.NewRegistry(),
		Restored:   h.n.restoredImpairment(),
	})
	return &restartRig{
		t: t, clock: clock, harness: h, health: health, cancel: nil, stopped: nil,
		notes: notes, entered: entered,
	}
}

func (r *restartRig) start() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	r.cancel = cancel
	r.stopped = make(chan struct{})
	go func() {
		defer close(r.stopped)
		r.health.run(ctx)
	}()
	r.t.Cleanup(func() {
		cancel()
		<-r.stopped
	})
	r.harness.start(r.t)
	r.waitEntered()
}

func (r *restartRig) waitEntered() {
	r.t.Helper()
	select {
	case <-r.entered:
	case <-time.After(5 * time.Second):
		r.t.Fatal("health watch did not apply the snapshot")
	}
}

func (r *restartRig) nextNote(n ipn.Notify) {
	r.t.Helper()
	r.notes <- n
	r.waitEntered()
}

func (r *restartRig) advance(d time.Duration) {
	r.t.Helper()
	r.clock.Advance(d)
	r.health.callbacks.Wait()
}

func (r *restartRig) stop() {
	r.t.Helper()
	r.cancel()
	<-r.stopped
	r.harness.n.Stop()
}

func (r *restartRig) sink() *fakeSink { return r.harness.sinks["pager"] }

func waitEvents(t *testing.T, sink *fakeSink, n int) []Event {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var got []Event
	for {
		got = deliveredEvents(t, sink)
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %d events, want %d including collector.recovered: %+v", len(got), n, got)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestRestartUnderNewNameResolvesOriginalCollector(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	const wantErr = "tailscaled state Stopped"
	dir := t.TempDir()
	clock := newRestartClock(start)

	first := newRestartRig(t, dir, clock)
	first.start()
	first.nextNote(healthNotify(ipn.Stopped))
	first.advance(impairedEventDelay)
	triggered := waitEvents(t, first.sink(), 1)
	if triggered[0].Type != EventImpaired || triggered[0].Collector.Name != "monitor-nyc" ||
		triggered[0].Error != wantErr {
		t.Fatalf("trigger = %+v", triggered[0])
	}
	first.stop()

	second := newRestartRig(t, dir, clock)
	second.harness.n.cfg.Collector = CollectorInfo{Name: "monitor-nyc-2", TailscaleIP: "100.99.1.2"}
	second.start()
	second.nextNote(healthNotify(ipn.Running))
	second.advance(collectorSettle)
	waitEvents(t, second.sink(), 1)
	time.Sleep(50 * time.Millisecond)
	got := deliveredEvents(t, second.sink())
	if len(got) != 1 || got[0].Type != EventCollectorRecovered {
		t.Fatalf("got %d events %+v, want one collector.recovered and no collector.impaired", len(got), got)
	}
	if got[0].Collector.Name != "monitor-nyc" || got[0].Collector.TailscaleIP != "100.99.1.2" {
		t.Fatalf("collector = %+v, want name monitor-nyc and current ip 100.99.1.2", got[0].Collector)
	}
	if got[0].Error != wantErr || got[0].Since == nil || !got[0].Since.Time().Equal(start) {
		t.Fatalf("recovered since %v error %q, want %s %q", got[0].Since, got[0].Error, start, wantErr)
	}
	pd := newPagerDutySink(restartSink(), triggered[0].Collector, nil)
	trigKey := pd.collectorTrigger(triggered[0]).DedupKey
	resKey := collectorResolve(got[0]).DedupKey
	if trigKey != resKey || trigKey != pdCollectorPrefix+"monitor-nyc" {
		t.Fatalf("dedup trigger %q resolve %q, want %smonitor-nyc", trigKey, resKey, pdCollectorPrefix)
	}
}

func TestRestartWithoutSavedNameUsesCurrentCollector(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	const wantErr = "tailscaled state Stopped"
	dir := t.TempDir()
	clock := newRestartClock(start)

	first := newRestartRig(t, dir, clock)
	first.start()
	first.nextNote(healthNotify(ipn.Stopped))
	first.advance(impairedEventDelay)
	waitEvents(t, first.sink(), 1)
	first.stop()
	dropImpairmentCollector(t, dir)

	second := newRestartRig(t, dir, clock)
	second.harness.n.cfg.Collector = CollectorInfo{Name: "monitor-nyc-2", TailscaleIP: "100.99.1.2"}
	second.start()
	second.nextNote(healthNotify(ipn.Running))
	second.advance(collectorSettle)
	waitEvents(t, second.sink(), 1)
	time.Sleep(50 * time.Millisecond)
	got := deliveredEvents(t, second.sink())
	if len(got) != 1 || got[0].Type != EventCollectorRecovered {
		t.Fatalf("got %d events %+v, want one collector.recovered and no collector.impaired", len(got), got)
	}
	if got[0].Collector.Name != "monitor-nyc-2" || got[0].Collector.TailscaleIP != "100.99.1.2" {
		t.Fatalf("collector = %+v, want current name monitor-nyc-2 and ip 100.99.1.2", got[0].Collector)
	}
	if got[0].Error != wantErr || got[0].Since == nil || !got[0].Since.Time().Equal(start) {
		t.Fatalf("recovered since %v error %q, want %s %q", got[0].Since, got[0].Error, start, wantErr)
	}
}

func TestRestartRestoresTailscaledWarning(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	const wantErr = "health warning network-status"
	wantWarnings := []string{tsconst.HealthWarnableNetworkStatus}
	dir := t.TempDir()
	clock := newRestartClock(start)

	first := newRestartRig(t, dir, clock)
	first.start()
	first.nextNote(healthNotify(ipn.Running, tsconst.HealthWarnableNetworkStatus))
	first.advance(impairedEventDelay)
	triggered := waitEvents(t, first.sink(), 1)
	if triggered[0].Type != EventImpaired || triggered[0].Error != wantErr ||
		!sameTailscaled(triggered[0].Tailscaled, "Running", wantWarnings) {
		t.Fatalf("trigger = %+v", triggered[0])
	}
	first.stop()

	second := newRestartRig(t, dir, clock)
	second.start()
	second.nextNote(healthNotify(ipn.Running))
	second.advance(collectorSettle)
	waitEvents(t, second.sink(), 1)
	time.Sleep(50 * time.Millisecond)
	got := deliveredEvents(t, second.sink())
	if len(got) != 1 || got[0].Type != EventCollectorRecovered {
		t.Fatalf("got %d events %+v, want one collector.recovered and no collector.impaired", len(got), got)
	}
	if got[0].Error != wantErr || got[0].Since == nil || !got[0].Since.Time().Equal(start) {
		t.Fatalf("recovered since %v error %q, want %s %q", got[0].Since, got[0].Error, start, wantErr)
	}
	if !sameTailscaled(got[0].Tailscaled, "Running", wantWarnings) {
		t.Fatalf("tailscaled = %+v, want Running %v", got[0].Tailscaled, wantWarnings)
	}
}

func sameTailscaled(got *EventTailscaled, state string, warnings []string) bool {
	return got != nil && got.State == state && slices.Equal(got.Warnings, warnings)
}

func savedImpairment(t *testing.T, dir string) bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	var st notifyState
	if err = json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st.Impairment != nil
}

func dropImpairmentCollector(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, stateFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	if err = json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	imp, ok := st["impairment"].(map[string]any)
	if !ok {
		t.Fatal("state has no impairment object")
	}
	delete(imp, "collector")
	out, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRestartResolvesAnnouncedImpairment(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	const wantErr = "tailscaled state Stopped"
	dir := t.TempDir()
	clock := newRestartClock(start)

	first := newRestartRig(t, dir, clock)
	first.start()
	first.nextNote(healthNotify(ipn.Stopped))
	first.advance(impairedEventDelay)
	triggered := waitEvents(t, first.sink(), 1)
	if triggered[0].Type != EventImpaired || triggered[0].Error != wantErr ||
		triggered[0].Since == nil || !triggered[0].Since.Time().Equal(start) {
		t.Fatalf("trigger = %+v", triggered[0])
	}
	first.stop()

	second := newRestartRig(t, dir, clock)
	second.start()
	second.nextNote(healthNotify(ipn.Running))
	second.advance(collectorSettle)
	waitEvents(t, second.sink(), 1)
	time.Sleep(50 * time.Millisecond)
	got := deliveredEvents(t, second.sink())
	if len(got) != 1 || got[0].Type != EventCollectorRecovered {
		t.Fatalf("got %d events %+v, want one collector.recovered and no collector.impaired", len(got), got)
	}
	if got[0].Error != wantErr || got[0].Since == nil || !got[0].Since.Time().Equal(start) {
		t.Fatalf("recovered since %v error %q, want %s %q", got[0].Since, got[0].Error, start, wantErr)
	}
}

func TestRestartWhileStillImpaired(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	const wantErr = "tailscaled state Stopped"
	dir := t.TempDir()
	clock := newRestartClock(start)

	first := newRestartRig(t, dir, clock)
	first.start()
	first.nextNote(healthNotify(ipn.Stopped))
	first.advance(impairedEventDelay)
	triggered := waitEvents(t, first.sink(), 1)
	if triggered[0].Type != EventImpaired || triggered[0].Error != wantErr {
		t.Fatalf("trigger = %+v", triggered[0])
	}
	first.stop()

	second := newRestartRig(t, dir, clock)
	second.start()
	second.nextNote(healthNotify(ipn.NeedsLogin))
	second.advance(impairedEventDelay)
	assertNoEvents(t, second.sink(), time.Second)
	second.nextNote(healthNotify(ipn.Running))
	second.advance(collectorSettle)
	assertOneRecovered(t, second.sink(), start, wantErr)
}

func TestRestartOmitsImpairmentNoSinkQueued(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	clock := newRestartClock(start)

	first := newRestartRigSink(t, dir, clock, downOnlySink())
	first.start()
	first.nextNote(healthNotify(ipn.Stopped))
	first.advance(impairedEventDelay)
	if n := first.sink().callCount(); n != 0 {
		t.Fatalf("sink calls = %d, want 0", n)
	}
	first.stop()

	second := newRestartRigSink(t, dir, clock, downOnlySink())
	if got := second.harness.n.restoredImpairment(); got != nil {
		t.Fatalf("restored %+v, want nil", got)
	}
	if savedImpairment(t, dir) {
		t.Fatal("state file records an impairment no sink queued")
	}
}

func TestRestartOmitsImpairmentQueueFullInFlight(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	clock := newRestartClock(start)

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	sc := impairedOnlySink()
	sc.QueueSize = 1
	first := newRestartRigSink(t, dir, clock, sc)
	first.harness.sinks[sc.Name].block = release
	n := first.harness.n
	n.mu.Lock()
	it := &queued{
		Seq: n.b.seq(), IncidentID: "", Event: plainEvent("evt_inflight", n.clock.Now()),
		Attempted: false, UnitID: "", Mention: "",
	}
	n.b.push(sc.Name, it)
	n.b.beginUnit(sc.Name, it.Event.ID, []*queued{it}, []byte("x"))
	n.mu.Unlock()
	first.start()
	first.nextNote(healthNotify(ipn.Stopped))
	first.advance(impairedEventDelay)
	if calls := first.sink().callCount(); calls != 0 {
		t.Fatalf("sink calls = %d, want 0", calls)
	}
	first.stop()

	second := newRestartRigSink(t, dir, clock, sc)
	if got := second.harness.n.restoredImpairment(); got != nil {
		t.Fatalf("restored %+v, want nil", got)
	}
	if savedImpairment(t, dir) {
		t.Fatal("state file records an impairment no sink queued")
	}
}

func TestRecoveryClearsRecordWhenRecoveredUnqueued(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	const wantErr = "tailscaled state Stopped"
	dir := t.TempDir()
	clock := newRestartClock(start)

	first := newRestartRigSink(t, dir, clock, impairedOnlySink())
	first.start()
	first.nextNote(healthNotify(ipn.Stopped))
	first.advance(impairedEventDelay)
	triggered := waitEvents(t, first.sink(), 1)
	if triggered[0].Type != EventImpaired || triggered[0].Error != wantErr {
		t.Fatalf("trigger = %+v", triggered[0])
	}
	if !savedImpairment(t, dir) {
		t.Fatal("announced impairment was not recorded")
	}
	first.nextNote(healthNotify(ipn.Running))
	first.advance(collectorSettle)
	time.Sleep(50 * time.Millisecond)
	got := deliveredEvents(t, first.sink())
	if len(got) != 1 || got[0].Type != EventImpaired {
		t.Fatalf("got %d events %+v, want only collector.impaired", len(got), got)
	}
	first.stop()
	if savedImpairment(t, dir) {
		t.Fatal("state file kept an impairment after recovery with no collector.recovered sink")
	}

	second := newRestartRigSink(t, dir, clock, impairedOnlySink())
	if restored := second.harness.n.restoredImpairment(); restored != nil {
		t.Fatalf("restored %+v, want nil", restored)
	}
}

func TestRestartAfterRecoverySendsNothing(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	const wantErr = "tailscaled state Stopped"
	dir := t.TempDir()
	clock := newRestartClock(start)

	first := newRestartRig(t, dir, clock)
	first.start()
	first.nextNote(healthNotify(ipn.Stopped))
	first.advance(impairedEventDelay)
	waitEvents(t, first.sink(), 1)
	first.nextNote(healthNotify(ipn.Running))
	first.advance(collectorSettle)
	recovered := waitEvents(t, first.sink(), 2)
	if len(recovered) < 2 || recovered[1].Type != EventCollectorRecovered || recovered[1].Error != wantErr ||
		recovered[1].Since == nil || !recovered[1].Since.Time().Equal(start) {
		t.Fatalf("recovery = %+v", recovered)
	}
	first.stop()

	second := newRestartRig(t, dir, clock)
	second.start()
	second.nextNote(healthNotify(ipn.Running))
	second.advance(collectorSettle)
	assertNoEvents(t, second.sink(), time.Second)
}

func TestRestoreStateWithoutImpairmentField(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	raw := []byte("{\n\t\"version\": 1,\n\t\"next_seq\": 2,\n\t\"incidents\": []\n}\n")
	if err := os.WriteFile(filepath.Join(dir, stateFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, harnessOpts{
		sinks: []SinkConfig{testSink("a")}, stateDir: dir, tags: nil, intake: 0, scripts: nil, clock: nil,
	})
	if got := h.n.restoredImpairment(); got != nil {
		t.Fatalf("restored %+v, want nil", got)
	}
}

func TestRestoredImpairmentHoldsTailnetTargets(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	clock := newRestartClock(start)
	al, err := newAlerter(alertConfig{
		Clock:      clock,
		Targets:    nil,
		Parents:    nil,
		Recheck:    nil,
		Registerer: nil,
		QueueCap:   0,
		Routes:     nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := newSelfHealth(selfHealthConfig{
		Log:        discardLog(),
		Clock:      clock,
		Watch:      nil,
		Alerter:    al,
		Notifier:   nil,
		Registerer: prometheus.NewRegistry(),
		Restored: &announcedImpairment{
			Since: start, Error: "tailscaled state Stopped", State: "Stopped", Warnings: nil, Collector: "",
		},
	})
	if !h.effective || !h.announced || h.announceTimer != nil || h.settleTimer != nil {
		t.Fatalf("effective %v announced %v timers armed %v %v",
			h.effective, h.announced, h.announceTimer != nil, h.settleTimer != nil)
	}
	if addErr := al.AddTarget(alertTarget("nas", "icmp")); addErr != nil {
		t.Fatal(addErr)
	}
	local := alertTarget("disk", "tcp:9")
	local.Network = NetworkLocal
	if addErr := al.AddTarget(local); addErr != nil {
		t.Fatal(addErr)
	}
	if gotState(al, "nas") != StateSuppressed {
		t.Fatalf("nas = %s, want SUPPRESSED before the watch runs", gotState(al, "nas"))
	}
	if gotState(al, "disk") != StateUnknown {
		t.Fatalf("disk = %s, want UNKNOWN", gotState(al, "disk"))
	}
}

func assertOneRecovered(t *testing.T, sink *fakeSink, since time.Time, wantErr string) {
	t.Helper()
	waitEvents(t, sink, 1)
	time.Sleep(50 * time.Millisecond)
	got := deliveredEvents(t, sink)
	if len(got) != 1 || got[0].Type != EventCollectorRecovered {
		t.Fatalf("got %d events %+v, want one collector.recovered and no collector.impaired", len(got), got)
	}
	if got[0].Error != wantErr || got[0].Since == nil || !got[0].Since.Time().Equal(since) {
		t.Fatalf("recovered since %v error %q, want %s %q", got[0].Since, got[0].Error, since, wantErr)
	}
}

func assertNoEvents(t *testing.T, sink *fakeSink, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if sink.callCount() != 0 {
			t.Fatalf("got events, want none: %+v", deliveredEvents(t, sink))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := deliveredEvents(t, sink); len(got) != 0 {
		t.Fatalf("got %d events, want none: %+v", len(got), got)
	}
}
