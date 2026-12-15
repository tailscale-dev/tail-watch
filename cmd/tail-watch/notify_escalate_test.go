package main

import (
	"encoding/json"
	"testing"
	"time"
)

func tieredTransition(t *testing.T, seq uint64, from State, name string, at time.Time) Transition {
	t.Helper()
	tr := downTransition(seq, at)
	tr.From = from
	tr.Check = name
	tr.Err = expiringLeaf()
	tr.Target.Checks = []check{mustCheck(t, warnTier), mustCheck(t, pageTier)}
	return tr
}

func deliveredEvents(t *testing.T, f *fakeSink) []Event {
	t.Helper()
	var out []Event
	for _, c := range f.snapshot() {
		var body struct {
			Events []Event `json:"events"`
		}
		if err := json.Unmarshal(c.Body, &body); err != nil {
			t.Fatal(err)
		}
		out = append(out, body.Events...)
	}
	return out
}

func escalationHarness(t *testing.T) *notifyHarness {
	t.Helper()
	pager := testSink("pager")
	pager.MinSeverity = SeverityPage
	h := newHarness(t, harnessOpts{
		sinks: []SinkConfig{testSink("all"), pager}, stateDir: "", tags: nil, intake: 0, scripts: nil, clock: nil,
	})
	h.start(t)
	return h
}

func TestNotifierEscalation(t *testing.T) {
	t.Parallel()
	h := escalationHarness(t)
	now := h.clock.Now()
	h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	h.n.ObserveTransition(tieredTransition(t, 2, StateDown, warnTier, now))
	h.n.ObserveTransition(tieredTransition(t, 3, StateDown, pageTier, now))
	h.n.ObserveTransition(tieredTransition(t, 4, StateDown, warnTier, now))
	up := upTransition(5, now)
	up.Target.Checks = []check{mustCheck(t, warnTier), mustCheck(t, pageTier)}
	h.n.ObserveTransition(up)

	all := h.sinks["all"]
	eventually(t, func() bool { return all.callCount() == 4 })
	got := deliveredEvents(t, all)
	warnDown, closed, pageDown, rec := got[0], got[1], got[2], got[3]
	if warnDown.Type != EventDown || warnDown.Severity != SeverityWarn || warnDown.Check != warnTier {
		t.Fatalf("first down %+v", warnDown)
	}
	if closed.Type != EventRecovered || closed.Reason != reasonEscalated || closed.DownEventID != warnDown.ID ||
		closed.Severity != SeverityWarn {
		t.Fatalf("escalated close %+v", closed)
	}
	if pageDown.Type != EventDown || pageDown.Severity != SeverityPage || pageDown.Check != pageTier {
		t.Fatalf("page down %+v", pageDown)
	}
	if rec.Type != EventRecovered || rec.Reason != "" || rec.DownEventID != pageDown.ID {
		t.Fatalf("recovery %+v", rec)
	}

	pager := h.sinks["pager"]
	eventually(t, func() bool { return pager.callCount() == 2 })
	paged := deliveredEvents(t, pager)
	if paged[0].ID != pageDown.ID || paged[1].ID != rec.ID {
		t.Fatalf("pager got %+v", paged)
	}
}

func TestEscalationReconciledFromSnapshot(t *testing.T) {
	t.Parallel()
	h := escalationHarness(t)
	now := h.clock.Now()
	h.n.ObserveTransition(tieredTransition(t, 1, StateUp, warnTier, now))
	all := h.sinks["all"]
	eventually(t, func() bool { return all.callCount() == 1 })
	esc := tieredTransition(t, 2, StateDown, pageTier, now)
	h.alert.setSnapshot(alertSnapshot{
		Sequence: esc.Sequence, Name: esc.Target.Name, State: StateDown, Flapping: false,
		Check: esc.Check, Layer: esc.Layer, Err: esc.Err, Since: esc.Since, At: esc.At,
		Failures: esc.Failures, Path: esc.Path, DownSince: esc.DownSince, Removed: false, Dirty: false,
		Target: esc.Target,
	})
	h.clock.Advance(reconcileInterval)
	eventually(t, func() bool { return all.callCount() == 3 })
	got := deliveredEvents(t, all)
	if got[1].Reason != reasonEscalated || got[2].Severity != SeverityPage {
		t.Fatalf("got %+v", got)
	}
}

// A restored warn incident stays warn through a dirty reconcile, whose snapshot
// names no tripping check, and escalates when the page tier fails.
func TestRestoredWarnIncidentEscalates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seedOpenIncident(t, dir, tieredTransition(t, 1, StateUp, warnTier, testNow()))

	nas := alertTarget("nyc-nas", warnTier, pageTier)
	an := newAlertedNotifier(t, dir, []*Target{nas})
	an.n.restoreOpen(map[string]bool{"nyc-nas": true}, an.al, nil)
	an.start(t)
	an.al.MarkDirty("nyc-nas")
	an.clock.Advance(reconcileInterval)
	eventually(t, func() bool {
		for _, snap := range an.al.Snapshots() {
			if snap.Name == "nyc-nas" {
				return !snap.Dirty && snap.Check == ""
			}
		}
		return false
	})
	failTier(an.al, nas, warnTier, layerService, 3)
	time.Sleep(50 * time.Millisecond)
	f := an.sinks["a"]
	if got := targetEvents(t, f); len(got) != 0 {
		t.Fatalf("deliveries before the page tier failed, want none: %+v", got)
	}

	failTier(an.al, nas, pageTier, layerService, 3)
	eventually(t, func() bool { return len(targetEvents(t, f)) == 2 })
	got := targetEvents(t, f)
	if got[0].Reason != reasonEscalated || got[1].Type != EventDown || got[1].Severity != SeverityPage {
		t.Fatalf("got %+v", got)
	}
	recoverTarget(an.al, nas)
	eventually(t, func() bool { return len(targetEvents(t, f)) == 3 })
	if rec := targetEvents(t, f)[2]; rec.Type != EventRecovered || rec.DownEventID != got[1].ID {
		t.Fatalf("recovery %+v, want one resolving %s", rec, got[1].ID)
	}
}

// A warn tier whose port then closes fails with the target's severity, so the
// warn incident escalates to a page on the same check. The alerter and the
// notifier must rank the same failure, or the notifier refuses the candidate.
func TestWarnTierPortClosedPages(t *testing.T) {
	t.Parallel()
	nas := alertTarget("nyc-nas", warnTier)
	an := newAlertedNotifier(t, t.TempDir(), []*Target{nas})
	an.start(t)
	pass(an.al, nas)
	failTier(an.al, nas, warnTier, layerService, 3)
	f := an.sinks["a"]
	eventually(t, func() bool { return len(targetEvents(t, f)) == 1 })
	if got := targetEvents(t, f)[0]; got.Type != EventDown || got.Severity != SeverityWarn {
		t.Fatalf("first down %+v", got)
	}
	failN(an.al, nas, warnTier, layerService, 1)
	eventually(t, func() bool { return len(targetEvents(t, f)) == 3 })
	got := targetEvents(t, f)
	if got[1].Reason != reasonEscalated || got[2].Type != EventDown || got[2].Severity != SeverityPage ||
		got[2].Check != warnTier {
		t.Fatalf("got %+v", got)
	}
}

// targetEvents is every delivered event about a target, in order.
func targetEvents(t *testing.T, f *fakeSink) []Event {
	t.Helper()
	var out []Event
	for _, e := range deliveredEvents(t, f) {
		if e.Target != nil {
			out = append(out, e)
		}
	}
	return out
}

// An escalation replaces the incident but not the outage: the page down's
// since, the incident's DownSince and the final duration all start at the
// warn trip.
func TestEscalationKeepsOutageStart(t *testing.T) {
	t.Parallel()
	nas := alertTarget("nyc-nas", warnTier, pageTier)
	an := newAlertedNotifier(t, t.TempDir(), []*Target{nas})
	an.start(t)
	pass(an.al, nas)
	failTier(an.al, nas, warnTier, layerService, 3)
	f := an.sinks["a"]
	eventually(t, func() bool { return len(targetEvents(t, f)) == 1 })
	an.clock.Advance(3 * time.Hour)
	failTier(an.al, nas, pageTier, layerService, 3)
	eventually(t, func() bool { return len(targetEvents(t, f)) == 3 })
	got := targetEvents(t, f)
	start := got[0].Since.Time()
	if page := got[2]; page.Severity != SeverityPage || !page.Since.Time().Equal(start) {
		t.Fatalf("page down %+v, want since %s", page, start)
	}
	an.n.mu.Lock()
	downSince := an.n.b.openIncidentFor("nyc-nas").DownSince
	an.n.mu.Unlock()
	if !downSince.Equal(start) {
		t.Fatalf("incident down since %s, want %s", downSince, start)
	}
	an.clock.Advance(time.Hour)
	recoverTarget(an.al, nas)
	eventually(t, func() bool { return len(targetEvents(t, f)) == 4 })
	if rec := targetEvents(t, f)[3]; *rec.DurationSeconds < int64((4 * time.Hour).Seconds()) {
		t.Fatalf("recovery after %ds, want the whole 4h outage", *rec.DurationSeconds)
	}
}

// A route lowered to warn at runtime leaves Target.Severity at page. The
// alerter ranks with the live table, as the notifier does, so the page tier
// still escalates the warn incident.
func TestEscalationFollowsLiveRoute(t *testing.T) {
	t.Parallel()
	nas := alertTarget("nyc-nas", "tls:443|14d", pageTier)
	nas.Route = "r"
	an := newAlertedNotifier(t, t.TempDir(), []*Target{nas})
	lowered := Route{
		Name: "r", Severity: SeverityWarn, Names: []string{"a"}, Indexes: []int{0},
		Missing: nil, Mention: "", Source: "",
	}
	an.n.routes.Store(newRouteTable([]Route{lowered}))
	an.start(t)
	pass(an.al, nas)
	failTier(an.al, nas, "tls:443|14d", layerService, 3)
	f := an.sinks["a"]
	eventually(t, func() bool { return len(targetEvents(t, f)) == 1 })
	if got := targetEvents(t, f)[0]; got.Severity != SeverityWarn {
		t.Fatalf("first down %+v", got)
	}
	failTier(an.al, nas, pageTier, layerService, 3)
	eventually(t, func() bool { return len(targetEvents(t, f)) == 3 })
	got := targetEvents(t, f)
	if got[1].Reason != reasonEscalated || got[2].Severity != SeverityPage || got[2].Check != pageTier {
		t.Fatalf("got %+v", got)
	}
}

// A route raised to page after a warn incident opens still lets the page tier
// escalate: the alerter keeps the severity the incident opened at, as the
// notifier does, instead of re-ranking the old trip with the new route.
func TestEscalationAfterRouteRaise(t *testing.T) {
	t.Parallel()
	nas := alertTarget("nyc-nas", "tls:443|14d", pageTier)
	nas.Route = "r"
	nas.Severity = SeverityWarn
	an := newAlertedNotifier(t, t.TempDir(), []*Target{nas})
	route := func(sev Severity) *routeTable {
		return newRouteTable([]Route{{
			Name: "r", Severity: sev, Names: []string{"a"}, Indexes: []int{0},
			Missing: nil, Mention: "", Source: "",
		}})
	}
	an.n.routes.Store(route(SeverityWarn))
	an.start(t)
	pass(an.al, nas)
	failTier(an.al, nas, "tls:443|14d", layerService, 3)
	f := an.sinks["a"]
	eventually(t, func() bool { return len(targetEvents(t, f)) == 1 })
	an.n.routes.Store(route(SeverityPage))
	failTier(an.al, nas, pageTier, layerService, 3)
	eventually(t, func() bool { return len(targetEvents(t, f)) == 3 })
	got := targetEvents(t, f)
	if got[1].Reason != reasonEscalated || got[2].Severity != SeverityPage || got[2].Check != pageTier {
		t.Fatalf("got %+v", got)
	}
}

func TestNotifierKeyExpiryEscalation(t *testing.T) {
	t.Parallel()
	const (
		keyWarn = "key-expiry:14d|warn"
		keyPage = "key-expiry:3d|page"
	)
	exp := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	expiring := &keyExpiryError{expiry: exp, name: "router.tailnet.ts.net", expired: false}
	keyTr := func(seq uint64, from State, chk string, at time.Time) Transition {
		tr := downTransition(seq, at)
		tr.From = from
		tr.Check = chk
		tr.Layer = layerControl
		tr.Err = expiring
		tr.Target.Checks = []check{mustCheck(t, keyWarn), mustCheck(t, keyPage)}
		return tr
	}

	h := escalationHarness(t)
	now := h.clock.Now()
	h.n.ObserveTransition(keyTr(1, StateUp, keyWarn, now))
	h.n.ObserveTransition(keyTr(2, StateDown, keyWarn, now))
	h.n.ObserveTransition(keyTr(3, StateDown, keyPage, now))
	h.n.ObserveTransition(keyTr(4, StateDown, keyWarn, now))
	up := upTransition(5, now)
	up.Target.Checks = []check{mustCheck(t, keyWarn), mustCheck(t, keyPage)}
	h.n.ObserveTransition(up)

	all := h.sinks["all"]
	eventually(t, func() bool { return all.callCount() == 4 })
	got := deliveredEvents(t, all)
	warnDown, closed, pageDown, rec := got[0], got[1], got[2], got[3]
	if warnDown.Type != EventDown || warnDown.Severity != SeverityWarn || warnDown.Check != keyWarn {
		t.Fatalf("first down %+v", warnDown)
	}
	if closed.Type != EventRecovered || closed.Reason != reasonEscalated || closed.DownEventID != warnDown.ID ||
		closed.Severity != SeverityWarn {
		t.Fatalf("escalated close %+v", closed)
	}
	if pageDown.Type != EventDown || pageDown.Severity != SeverityPage || pageDown.Check != keyPage {
		t.Fatalf("page down %+v", pageDown)
	}
	if rec.Type != EventRecovered || rec.Reason != "" || rec.DownEventID != pageDown.ID {
		t.Fatalf("recovery %+v", rec)
	}

	pager := h.sinks["pager"]
	eventually(t, func() bool { return pager.callCount() == 2 })
	paged := deliveredEvents(t, pager)
	if paged[0].ID != pageDown.ID || paged[1].ID != rec.ID {
		t.Fatalf("pager got %+v", paged)
	}
}

func TestNotifierKeyExpiryExpiredSinglePage(t *testing.T) {
	t.Parallel()
	const (
		keyWarn = "key-expiry:14d|warn"
		keyPage = "key-expiry:3d|page"
	)
	exp := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	expired := &keyExpiryError{expiry: exp, name: "router.tailnet.ts.net", expired: true}
	router := alertTarget("nyc-router", keyWarn, keyPage)
	an := newAlertedNotifier(t, t.TempDir(), []*Target{router})
	an.start(t)
	pass(an.al, router)
	for _, chk := range []string{keyWarn, keyPage} {
		for range 3 {
			cl := failClass(router, chk, layerControl, time.Time{})
			cl.Err = expired
			an.al.ObserveClassified(cl)
		}
	}
	f := an.sinks["a"]
	eventually(t, func() bool { return len(targetEvents(t, f)) == 1 })
	time.Sleep(50 * time.Millisecond)
	got := targetEvents(t, f)
	if len(got) != 1 || got[0].Type != EventDown || got[0].Severity != SeverityPage || got[0].Check != keyWarn {
		t.Fatalf("got %+v, want one page down on %s", got, keyWarn)
	}
}

func TestNotifierKeyExpirySingleTierCrossesExpiry(t *testing.T) {
	t.Parallel()
	const keyWarn = "key-expiry:14d|warn"
	exp := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	expiring := &keyExpiryError{expiry: exp, name: "router.tailnet.ts.net", expired: false}
	expired := &keyExpiryError{expiry: exp, name: "router.tailnet.ts.net", expired: true}
	router := alertTarget("nyc-router", keyWarn)
	an := newAlertedNotifier(t, t.TempDir(), []*Target{router})
	an.start(t)
	pass(an.al, router)
	for range 3 {
		cl := failClass(router, keyWarn, layerControl, time.Time{})
		cl.Err = expiring
		an.al.ObserveClassified(cl)
	}
	f := an.sinks["a"]
	eventually(t, func() bool { return len(targetEvents(t, f)) == 1 })
	first := targetEvents(t, f)[0]
	if first.Type != EventDown || first.Severity != SeverityWarn || first.Check != keyWarn {
		t.Fatalf("first down %+v", first)
	}

	cl := failClass(router, keyWarn, layerControl, time.Time{})
	cl.Err = expired
	an.al.ObserveClassified(cl)
	eventually(t, func() bool { return len(targetEvents(t, f)) == 3 })
	got := targetEvents(t, f)
	if got[1].Type != EventRecovered || got[1].Reason != reasonEscalated || got[1].DownEventID != first.ID {
		t.Fatalf("escalated close %+v", got[1])
	}
	if got[2].Type != EventDown || got[2].Severity != SeverityPage || got[2].Check != keyWarn {
		t.Fatalf("page down %+v", got[2])
	}
}
