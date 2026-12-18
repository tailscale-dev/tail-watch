package main

import (
	"testing"
	"time"
)

type impairEnv struct {
	an    *alertedNotifier
	store *silenceStore
	nas   *Target
	sink  *fakeSink
}

func startImpairSilence(t *testing.T, events []EventType) *impairEnv {
	t.Helper()
	nas := alertTarget("nas", "icmp")
	nas.Network = NetworkTailnet
	nas.FailThreshold = 3
	an := newAlertedNotifier(t, t.TempDir(), []*Target{nas})
	an.n.cfg.Sinks[0].Events = events
	store := newSilenceStore(t.TempDir(), an.clock, an.n.log)
	an.n.cfg.Silences = store
	an.start(t)
	return &impairEnv{an: an, store: store, nas: nas, sink: an.sinks["a"]}
}

func (e *impairEnv) silenceForAnHour(t *testing.T) {
	t.Helper()
	now := e.an.clock.Now()
	putSilence(t, e.store, e.nas.Name, now, now.Add(time.Hour))
}

func (e *impairEnv) endSilence(t *testing.T) {
	t.Helper()
	removed, err := e.store.remove(e.nas.Name)
	if err != nil || !removed {
		t.Fatalf("end silence: err=%v removed=%v", err, removed)
	}
}

func (e *impairEnv) tick(t *testing.T) {
	t.Helper()
	if e.an.clock.tickers.Load() == 0 {
		t.Fatal("reconcile ticker is not armed")
	}
	e.an.clock.Advance(reconcileInterval)
}

// tickReconciled advances one reconcile interval and waits until nas's current
// snapshot has been applied. Release runs before reconcile on that tick, so a
// withheld target whose silence has ended has already been considered.
func (e *impairEnv) tickReconciled(t *testing.T) {
	t.Helper()
	seq := snapshotSeq(t, e.an.al, e.nas.Name)
	e.an.al.MarkDirty(e.nas.Name)
	e.tick(t)
	eventually(t, func() bool { return reconciledSeq(e.an.n, e.nas.Name) >= seq })
}

func (e *impairEnv) failToDown(t *testing.T) {
	t.Helper()
	need := e.nas.FailThreshold
	if need > 1 {
		failN(e.an.al, e.nas, "icmp", layerService, need-1)
		requireState(t, e.an.al, e.nas.Name, StateSuppressed)
	}
	failN(e.an.al, e.nas, "icmp", layerService, 1)
	requireState(t, e.an.al, e.nas.Name, StateDown)
}

func (e *impairEnv) requirePaged(t *testing.T) {
	t.Helper()
	requireOneDown(t, e.sink, e.nas.Name)
	if got := len(e.an.n.openIncidents()); got != 1 {
		t.Fatalf("incidents %d, want 1", got)
	}
	if isWithheld(e.an.n, e.nas.Name) {
		t.Fatal("nas still withheld")
	}
}

func snapshotSeq(t *testing.T, al *alerter, name string) uint64 {
	t.Helper()
	for _, snap := range al.Snapshots() {
		if snap.Name == name {
			return snap.Sequence
		}
	}
	t.Fatalf("no snapshot for %s", name)
	return 0
}

func reconciledSeq(n *notifier, name string) uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.reconciled[name]
}

func waitWithheld(t *testing.T, n *notifier, name string) {
	t.Helper()
	eventually(t, func() bool { return isWithheld(n, name) })
	if got := len(n.openIncidents()); got != 0 {
		t.Fatalf("%s withheld with %d open incidents", name, got)
	}
}

func requireNoDown(t *testing.T, f *fakeSink) {
	t.Helper()
	downs, _ := downIDs(t, f)
	if len(downs) != 0 {
		t.Fatalf("target.down delivered: %+v", downs)
	}
}

func requireOneDown(t *testing.T, f *fakeSink, name string) {
	t.Helper()
	eventually(t, func() bool {
		downs, _ := downIDs(t, f)
		return len(downs) >= 1
	})
	downs, _ := downIDs(t, f)
	if len(downs) != 1 || downs[0].Target == nil || downs[0].Target.Name != name {
		t.Fatalf("downs %+v, want one for %s", downs, name)
	}
}

func TestImpairmentEndsWhileSilenced(t *testing.T) {
	t.Parallel()
	e := startImpairSilence(t, []EventType{EventDown})
	pass(e.an.al, e.nas)
	requireState(t, e.an.al, e.nas.Name, StateUp)

	e.silenceForAnHour(t)
	e.an.al.SetCollectorImpaired(true)
	requireState(t, e.an.al, e.nas.Name, StateSuppressed)
	failN(e.an.al, e.nas, "icmp", layerService, e.nas.FailThreshold)
	requireState(t, e.an.al, e.nas.Name, StateSuppressed)
	requireNoDown(t, e.sink)

	e.an.al.SetCollectorImpaired(false)
	e.failToDown(t)
	waitWithheld(t, e.an.n, e.nas.Name)
	requireNoDown(t, e.sink)

	e.endSilence(t)
	e.tick(t)
	e.requirePaged(t)
}

func TestSilenceEndsWhileImpaired(t *testing.T) {
	t.Parallel()
	e := startImpairSilence(t, []EventType{EventDown})
	pass(e.an.al, e.nas)
	requireState(t, e.an.al, e.nas.Name, StateUp)

	e.silenceForAnHour(t)
	e.an.al.SetCollectorImpaired(true)
	failN(e.an.al, e.nas, "icmp", layerService, e.nas.FailThreshold)
	requireState(t, e.an.al, e.nas.Name, StateSuppressed)
	requireNoDown(t, e.sink)

	e.endSilence(t)
	e.tickReconciled(t)
	requireNoDown(t, e.sink)
	if isWithheld(e.an.n, e.nas.Name) {
		t.Fatal("suppressed nas was withheld")
	}

	e.an.al.SetCollectorImpaired(false)
	e.failToDown(t)
	e.requirePaged(t)
}

func TestSilenceEndsWhileImpairedAlreadyDown(t *testing.T) {
	t.Parallel()
	e := startImpairSilence(t, []EventType{EventDown})
	pass(e.an.al, e.nas)
	requireState(t, e.an.al, e.nas.Name, StateUp)

	e.silenceForAnHour(t)
	failN(e.an.al, e.nas, "icmp", layerService, e.nas.FailThreshold)
	requireState(t, e.an.al, e.nas.Name, StateDown)
	waitWithheld(t, e.an.n, e.nas.Name)
	requireNoDown(t, e.sink)

	e.an.al.SetCollectorImpaired(true)
	requireState(t, e.an.al, e.nas.Name, StateDown)

	e.endSilence(t)
	e.tick(t)
	e.requirePaged(t)
}

func TestCollectorImpairedNotSilenced(t *testing.T) {
	t.Parallel()
	e := startImpairSilence(t, []EventType{EventImpaired})
	e.silenceForAnHour(t)
	if _, ok := e.store.active(e.nas.Name, e.an.clock.Now()); !ok {
		t.Fatal("nas is not silenced")
	}
	e.an.n.collectorImpaired(e.an.clock.Now(), "tailscaled stopped", "Stopped", []string{"wan-down"}, nil)
	eventually(t, func() bool { return e.sink.callCount() == 1 })
	got := e.sink.eventTypes(t)
	if len(got) != 1 || got[0] != EventImpaired {
		t.Fatalf("got %v, want one collector.impaired", got)
	}
	if isWithheld(e.an.n, e.nas.Name) {
		t.Fatal("collector.impaired withheld nas")
	}
	if len(e.an.n.openIncidents()) != 0 {
		t.Fatal("collector.impaired opened an incident")
	}
}
