package main

import (
	"errors"
	"testing"
	"time"

	"tailscale.com/tstest"
)

const (
	warnTier = "tls:443|14d|warn"
	pageTier = "tls:443|3d|page"
)

// expiringLeaf is a leaf still valid but inside every tier's window: the only
// failure a tier's own severity applies to.
func expiringLeaf() error {
	return &certExpiryError{
		notAfter: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC),
		name:     "web.tailnet.ts.net",
		expired:  false,
	}
}

func failTier(al *alerter, target *Target, check string, l layer, n int) {
	for range n {
		cl := failClass(target, check, l, time.Time{})
		cl.Err = expiringLeaf()
		al.ObserveClassified(cl)
	}
}

func TestEscalation(t *testing.T) {
	t.Parallel()
	t.Run("higher check while down", func(t *testing.T) {
		t.Parallel()
		target := alertTarget("web", warnTier, pageTier)
		al, _, tr := testAlerter(t, []*Target{target}, nil)
		pass(al, target)
		failTier(al, target, warnTier, layerService, 3)
		failTier(al, target, pageTier, layerService, 2)
		got := tr.wait(t, 1)
		if got[0].To != StateDown || got[0].Check != warnTier {
			t.Fatalf("trip %+v", got[0])
		}
		failTier(al, target, pageTier, layerService, 1)
		got = tr.wait(t, 2)
		esc := got[1]
		if esc.From != StateDown || esc.To != StateDown || esc.Check != pageTier || esc.Failures != 3 {
			t.Fatalf("escalation %+v", esc)
		}
		if !esc.DownSince.Equal(got[0].Since) || !esc.Since.Equal(got[0].Since) {
			t.Fatalf("since %s, down since %s, want the first trip %s", esc.Since, esc.DownSince, got[0].Since)
		}
		failTier(al, target, pageTier, layerService, 2)
		failTier(al, target, warnTier, layerService, 2)
		settledQuiet(t, tr, 2)
	})
	t.Run("lower check while down", func(t *testing.T) {
		t.Parallel()
		target := alertTarget("web", "tcp:443", warnTier)
		al, _, tr := testAlerter(t, []*Target{target}, nil)
		pass(al, target)
		failN(al, target, "tcp:443", layerService, 3)
		tr.wait(t, 1)
		failTier(al, target, warnTier, layerService, 3)
		settledQuiet(t, tr, 1)
	})
	t.Run("target severity outranks a warn trip", func(t *testing.T) {
		t.Parallel()
		target := alertTarget("web", warnTier, "tcp:443")
		al, _, tr := testAlerter(t, []*Target{target}, nil)
		pass(al, target)
		failTier(al, target, warnTier, layerService, 3)
		failN(al, target, "tcp:443", layerService, 3)
		got := tr.wait(t, 2)
		if got[1].To != StateDown || got[1].Check != "tcp:443" {
			t.Fatalf("escalation %+v", got[1])
		}
	})
	t.Run("same check escalates when its port closes", func(t *testing.T) {
		t.Parallel()
		target := alertTarget("web", warnTier)
		al, _, tr := testAlerter(t, []*Target{target}, nil)
		pass(al, target)
		failTier(al, target, warnTier, layerService, 3)
		tr.wait(t, 1)
		failN(al, target, warnTier, layerService, 1)
		got := tr.wait(t, 2)
		esc := got[1]
		if esc.From != StateDown || esc.To != StateDown || esc.Check != warnTier ||
			downSeverity(esc, nil) != SeverityPage {
			t.Fatalf("escalation %+v", esc)
		}
		failN(al, target, warnTier, layerService, 2)
		failTier(al, target, warnTier, layerService, 2)
		settledQuiet(t, tr, 2)
	})
}

func TestEscalationWhileCollectorImpaired(t *testing.T) {
	t.Parallel()
	target := alertTarget("web", warnTier)
	al, _, tr := testAlerter(t, []*Target{target}, nil)
	pass(al, target)
	failTier(al, target, warnTier, layerService, 3)
	tr.wait(t, 1)
	al.SetCollectorImpaired(true)
	failRefused(al, target, 3)
	tr.expectQuiet(t, 1)
	al.SetCollectorImpaired(false)
	failRefused(al, target, 1)
	tr.expectQuiet(t, 1)
	failRefused(al, target, 1)
	tr.expectQuiet(t, 1)
	failRefused(al, target, 1)
	got := tr.wait(t, 2)
	esc := got[1]
	if esc.From != StateDown || esc.To != StateDown || esc.Check != warnTier ||
		esc.Failures != 3 || downSeverity(esc, nil) != SeverityPage {
		t.Fatalf("escalation %+v", esc)
	}
}

func TestLocalEscalationWhileCollectorImpaired(t *testing.T) {
	t.Parallel()
	target := alertTarget("disk", warnTier)
	target.Network = NetworkLocal
	al, _, tr := testAlerter(t, []*Target{target}, nil)
	pass(al, target)
	failTier(al, target, warnTier, layerService, 3)
	got := tr.wait(t, 1)
	if got[0].To != StateDown || got[0].Check != warnTier || downSeverity(got[0], nil) != SeverityWarn {
		t.Fatalf("trip %+v severity %s", got[0], downSeverity(got[0], nil))
	}
	al.SetCollectorImpaired(true)
	failRefused(al, target, 3)
	got = tr.wait(t, 2)
	if len(got) != 2 {
		t.Fatalf("transitions = %d, want 2", len(got))
	}
	esc := got[1]
	if esc.From != StateDown || esc.To != StateDown || esc.Check != warnTier ||
		downSeverity(esc, nil) != SeverityPage {
		t.Fatalf("escalation %+v severity %s", esc, downSeverity(esc, nil))
	}
}

func TestInFlightFailureAfterImpairment(t *testing.T) {
	t.Parallel()
	target := alertTarget("web", warnTier)
	target.FailThreshold = 1
	al, _, tr := testAlerter(t, []*Target{target}, nil)
	pass(al, target)
	failTier(al, target, warnTier, layerService, 1)
	got := tr.wait(t, 1)
	if got[0].To != StateDown || got[0].Check != warnTier || downSeverity(got[0], nil) != SeverityWarn {
		t.Fatalf("trip %+v severity %s", got[0], downSeverity(got[0], nil))
	}
	al.SetCollectorImpaired(true)
	inflight := al.generation(target.Name)
	al.SetCollectorImpaired(false)
	stale := failClass(target, warnTier, layerService, time.Time{})
	stale.Err = errors.New("connection refused")
	stale.Generation = inflight
	al.ObserveClassified(stale)
	tr.expectQuiet(t, 1)
	fresh := stale
	fresh.Generation = al.generation(target.Name)
	al.ObserveClassified(fresh)
	got = tr.wait(t, 2)
	esc := got[1]
	if esc.From != StateDown || esc.To != StateDown || esc.Check != warnTier ||
		downSeverity(esc, nil) != SeverityPage {
		t.Fatalf("escalation %+v severity %s", esc, downSeverity(esc, nil))
	}
}

func failRefused(al *alerter, target *Target, n int) {
	for range n {
		cl := failClass(target, warnTier, layerService, time.Time{})
		cl.Err = errors.New("connection refused")
		al.ObserveClassified(cl)
	}
}

// A DOWN child at a warn tier whose reachability fails under a reachability
// parent gets the grace a hold gives a target that is not yet down.
func TestEscalationUnderParent(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*alerter, *tstest.Clock, *trap, *Target, *Target) {
		t.Helper()
		parent := alertTarget("router", "tsping")
		child := alertTarget("nas", warnTier)
		al, clk, tr := testAlerter(t, []*Target{parent, child}, map[string]string{"nas": "router"})
		pass(al, parent)
		pass(al, child)
		failTier(al, child, warnTier, layerService, 3)
		tr.wait(t, 1)
		return al, clk, tr, parent, child
	}
	t.Run("parent down", func(t *testing.T) {
		t.Parallel()
		al, clk, tr, parent, child := setup(t)
		failN(al, parent, "tsping", layerTunnel, 3)
		tr.wait(t, 2)
		failN(al, child, warnTier, layerTunnel, 1)
		advanceAlertClock(al, clk, 50*time.Second)
		failN(al, child, warnTier, layerTunnel, 2)
		settledQuiet(t, tr, 2)
	})
	t.Run("parent up past its window", func(t *testing.T) {
		t.Parallel()
		al, clk, tr, _, child := setup(t)
		failN(al, child, warnTier, layerTunnel, 1)
		settledQuiet(t, tr, 1)
		advanceAlertClock(al, clk, 50*time.Second)
		failN(al, child, warnTier, layerTunnel, 1)
		got := tr.wait(t, 2)
		if got[1].From != StateDown || got[1].To != StateDown || downSeverity(got[1], nil) != SeverityPage {
			t.Fatalf("escalation %+v", got[1])
		}
	})
	t.Run("window restarts after an expiry failure", func(t *testing.T) {
		t.Parallel()
		al, clk, tr, _, child := setup(t)
		failN(al, child, warnTier, layerTunnel, 1)
		failTier(al, child, warnTier, layerService, 1)
		advanceAlertClock(al, clk, 60*time.Second)
		failN(al, child, warnTier, layerTunnel, 1)
		settledQuiet(t, tr, 1)
		advanceAlertClock(al, clk, 50*time.Second)
		failN(al, child, warnTier, layerTunnel, 1)
		tr.wait(t, 2)
	})
	t.Run("window restarts after a pass", func(t *testing.T) {
		t.Parallel()
		al, clk, tr, _, child := setup(t)
		failN(al, child, warnTier, layerTunnel, 1)
		passCheck(al, child, warnTier)
		advanceAlertClock(al, clk, 60*time.Second)
		failN(al, child, warnTier, layerTunnel, 3)
		settledQuiet(t, tr, 1)
	})
	t.Run("parent outage between samples restarts the window", func(t *testing.T) {
		t.Parallel()
		al, clk, tr, parent, child := setup(t)
		failN(al, child, warnTier, layerTunnel, 1)
		failN(al, parent, "tsping", layerTunnel, 3)
		tr.wait(t, 2)
		pass(al, parent)
		pass(al, parent)
		tr.wait(t, 3)
		advanceAlertClock(al, clk, 60*time.Second)
		failN(al, child, warnTier, layerTunnel, 1)
		settledQuiet(t, tr, 3)
		advanceAlertClock(al, clk, 50*time.Second)
		failN(al, child, warnTier, layerTunnel, 1)
		tr.wait(t, 4)
	})
	t.Run("parent change restarts the window", func(t *testing.T) {
		t.Parallel()
		al, clk, tr, _, child := setup(t)
		other := alertTarget("router2", "tsping")
		if err := al.AddTarget(other); err != nil {
			t.Fatal(err)
		}
		pass(al, other)
		failN(al, child, warnTier, layerTunnel, 1)
		if err := al.UpdateParents(map[string]string{"nas": "router2"}); err != nil {
			t.Fatal(err)
		}
		advanceAlertClock(al, clk, 60*time.Second)
		failN(al, child, warnTier, layerTunnel, 1)
		settledQuiet(t, tr, 1)
	})
	t.Run("service failure", func(t *testing.T) {
		t.Parallel()
		al, _, tr, _, child := setup(t)
		failN(al, child, warnTier, layerService, 1)
		got := tr.wait(t, 2)
		if got[1].To != StateDown || downSeverity(got[1], nil) != SeverityPage {
			t.Fatalf("escalation %+v", got[1])
		}
	})
}

func TestTiersFailingAlike(t *testing.T) {
	t.Parallel()
	cases := map[string]error{
		"refused": errors.New("connection refused"),
		"expired": &certExpiryError{
			notAfter: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
			name:     "web.tailnet.ts.net",
			expired:  true,
		},
		"not yet valid": &certNotYetValidError{
			notBefore: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
			name:      "web.tailnet.ts.net",
		},
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := alertTarget("web", warnTier, pageTier)
			al, _, tr := testAlerter(t, []*Target{target}, nil)
			pass(al, target)
			for _, check := range []string{warnTier, pageTier} {
				for range 3 {
					cl := failClass(target, check, layerService, time.Time{})
					cl.Err = err
					al.ObserveClassified(cl)
				}
			}
			got := tr.wait(t, 1)
			if got[0].To != StateDown || got[0].Check != warnTier || downSeverity(got[0], nil) != SeverityPage {
				t.Fatalf("trip %+v, severity %s", got[0], downSeverity(got[0], nil))
			}
			settledQuiet(t, tr, 1)
		})
	}
}

func TestEscalationEdges(t *testing.T) {
	t.Parallel()
	t.Run("restored incident", func(t *testing.T) {
		t.Parallel()
		target := alertTarget("web", warnTier, pageTier)
		al, _, tr := testAlerter(t, nil, nil)
		if err := al.Restore("web", time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if err := al.AddTarget(target); err != nil {
			t.Fatal(err)
		}
		failTier(al, target, warnTier, layerService, 3)
		got := tr.wait(t, 1)
		if got[0].From != StateDown || got[0].To != StateDown || got[0].Check != warnTier {
			t.Fatalf("restored escalation candidate %+v", got[0])
		}
	})
	t.Run("checks tripped together open at the highest", func(t *testing.T) {
		t.Parallel()
		parent := alertTarget("router", "tsping")
		web := alertTarget("web", warnTier, pageTier)
		al, clk, tr := testAlerter(t, []*Target{parent, web}, map[string]string{"web": "router"})
		pass(al, web)
		failTier(al, web, warnTier, layerControl, 3)
		failTier(al, web, pageTier, layerControl, 3)
		settledQuiet(t, tr, 0)
		advanceAlertClock(al, clk, 50*time.Second)
		got := tr.wait(t, 1)
		if got[0].To != StateDown || got[0].Check != pageTier {
			t.Fatalf("trip %+v", got[0])
		}
		settledQuiet(t, tr, 1)
	})
	t.Run("no escalation while flapping", func(t *testing.T) {
		t.Parallel()
		target := alertTarget("web", warnTier, pageTier)
		target.FlapLimit = 1
		al, _, tr := testAlerter(t, []*Target{target}, nil)
		pass(al, target)
		failTier(al, target, warnTier, layerService, 3)
		recoverTarget(al, target)
		failTier(al, target, warnTier, layerService, 3)
		n := len(tr.wait(t, 2))
		failTier(al, target, pageTier, layerService, 3)
		settledQuiet(t, tr, n)
	})
}

// settledQuiet waits for the drain goroutine to deliver anything already
// emitted, then asserts the trap holds exactly have transitions. expectQuiet
// alone can return on an older buffered transition before a new one arrives.
func settledQuiet(t *testing.T, tr *trap, have int) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.got) != have {
		t.Fatalf("got %d transitions, want %d", len(tr.got), have)
	}
}

func TestKeyExpiryEscalation(t *testing.T) {
	t.Parallel()
	exp := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	warnKey := "key-expiry:14d|warn"
	pageKey := "key-expiry:3d|page"

	t.Run("warn tier escalates to page tier", func(t *testing.T) {
		t.Parallel()
		target := alertTarget("router", warnKey, pageKey)
		al, _, tr := testAlerter(t, []*Target{target}, nil)
		pass(al, target)
		expiring := &keyExpiryError{expiry: exp, name: "router.tailnet.ts.net", expired: false}
		for range 3 {
			cl := failClass(target, warnKey, layerControl, time.Time{})
			cl.Err = expiring
			al.ObserveClassified(cl)
		}
		got := tr.wait(t, 1)
		if got[0].To != StateDown || got[0].Check != warnKey || downSeverity(got[0], nil) != SeverityWarn {
			t.Fatalf("trip %+v", got[0])
		}
		for range 3 {
			cl := failClass(target, pageKey, layerControl, time.Time{})
			cl.Err = expiring
			al.ObserveClassified(cl)
		}
		got = tr.wait(t, 2)
		if got[1].From != StateDown || got[1].To != StateDown || got[1].Check != pageKey ||
			downSeverity(got[1], nil) != SeverityPage {
			t.Fatalf("escalation %+v", got[1])
		}
	})

	t.Run("already expired pages once with no escalation", func(t *testing.T) {
		t.Parallel()
		target := alertTarget("router", warnKey, pageKey)
		al, _, tr := testAlerter(t, []*Target{target}, nil)
		pass(al, target)
		expired := &keyExpiryError{expiry: exp, name: "router.tailnet.ts.net", expired: true}
		for _, chk := range []string{warnKey, pageKey} {
			for range 3 {
				cl := failClass(target, chk, layerControl, time.Time{})
				cl.Err = expired
				al.ObserveClassified(cl)
			}
		}
		got := tr.wait(t, 1)
		if got[0].To != StateDown || got[0].Check != warnKey || downSeverity(got[0], nil) != SeverityPage {
			t.Fatalf("trip %+v severity %s", got[0], downSeverity(got[0], nil))
		}
		settledQuiet(t, tr, 1)
	})
}

func TestKeyExpirySingleTierCrossesExpiry(t *testing.T) {
	t.Parallel()
	exp := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	warnKey := "key-expiry:14d|warn"
	target := alertTarget("router", warnKey)
	al, _, tr := testAlerter(t, []*Target{target}, nil)
	pass(al, target)
	expiring := &keyExpiryError{expiry: exp, name: "router.tailnet.ts.net", expired: false}
	expired := &keyExpiryError{expiry: exp, name: "router.tailnet.ts.net", expired: true}
	for range 3 {
		cl := failClass(target, warnKey, layerControl, time.Time{})
		cl.Err = expiring
		al.ObserveClassified(cl)
	}
	got := tr.wait(t, 1)
	if got[0].To != StateDown || got[0].Check != warnKey || downSeverity(got[0], nil) != SeverityWarn {
		t.Fatalf("trip %+v", got[0])
	}
	cl := failClass(target, warnKey, layerControl, time.Time{})
	cl.Err = expired
	al.ObserveClassified(cl)
	got = tr.wait(t, 2)
	if got[1].From != StateDown || got[1].To != StateDown || got[1].Check != warnKey ||
		downSeverity(got[1], nil) != SeverityPage {
		t.Fatalf("escalation %+v", got[1])
	}
	settledQuiet(t, tr, 2)
}
