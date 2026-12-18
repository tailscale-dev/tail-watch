package main

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestFlapSuppressionRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		settleFirst   bool
		failOnRelease bool
	}{
		{name: "release before settling", settleFirst: false, failOnRelease: false},
		{name: "settle before release", settleFirst: true, failOnRelease: false},
		{name: "failure before settling", settleFirst: false, failOnRelease: true},
		{name: "failure after settling", settleFirst: true, failOnRelease: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testFlapSuppressionRecovery(t, tc.settleFirst, tc.failOnRelease)
		})
	}
}

func testFlapSuppressionRecovery(t *testing.T, settleFirst, failOnRelease bool) {
	t.Helper()
	parent := alertTarget("router", "tsping")
	child := alertTarget("nas", "icmp")
	child.FlapLimit = 1
	al, clk, tr := testAlerter(t, []*Target{parent, child}, map[string]string{"nas": "router"})
	pass(al, parent)
	pass(al, child)
	since := clk.Now()
	failN(al, child, "icmp", layerLAN, 3)
	recoverTarget(al, child)
	advanceAlertClock(al, clk, time.Minute)
	failN(al, parent, "tsping", layerTunnel, 3)
	if gotState(al, child.Name) != StateSuppressed {
		t.Fatal("flapping child was not suppressed")
	}
	if settleFirst {
		advanceAlertClock(al, clk, child.FlapWindow+time.Second)
		if gaugeOf(t, al) != float64(StateSuppressed) {
			t.Fatal("flap mark did not clear while suppressed")
		}
	}
	assertOpenSuppressedIncident(t, al, since, !settleFirst)
	recoverTarget(al, parent)
	if failOnRelease {
		failN(al, child, "icmp", layerUnrouted, 3)
		if gotState(al, child.Name) != StateDown {
			t.Fatal("fresh failures did not move released child DOWN")
		}
		recoverTarget(al, child)
	} else {
		pass(al, child)
	}
	if !settleFirst {
		if !al.IsDown(child.Name) {
			t.Fatal("release erased the outstanding recovery before settling")
		}
		advanceAlertClock(al, clk, child.FlapWindow-time.Second)
		if !al.IsDown(child.Name) {
			t.Fatal("recovery emitted before the child settled UP")
		}
		advanceAlertClock(al, clk, time.Second)
	}
	al.stopDrain()
	assertChildRecovery(t, tr, since)
	if al.IsDown(child.Name) {
		t.Fatal("recovered child still has an outstanding DOWN")
	}
	if err := al.RemoveTarget(child.Name); err != nil {
		t.Fatalf("recovered child cannot be removed: %v", err)
	}
}

func assertOpenSuppressedIncident(t *testing.T, al *alerter, since time.Time, flapping bool) {
	t.Helper()
	snap := al.Snapshots()[0] // nas sorts before router.
	if snap.Name != "nas" || snap.State != StateDown || snap.Flapping != flapping ||
		!snap.DownSince.Equal(since) || snap.Check != "icmp" || snap.Layer != layerLAN {
		t.Fatalf("suppression lost the outstanding incident: %+v", snap)
	}
	if err := al.RemoveTarget("nas"); err == nil {
		t.Fatal("removed a child whose incident still needs recovery")
	}
}

func assertChildRecovery(t *testing.T, tr *trap, since time.Time) {
	t.Helper()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var childEvents []Transition
	for _, event := range tr.got {
		if event.Target.Name == "nas" {
			childEvents = append(childEvents, event)
		}
	}
	if len(childEvents) != 3 {
		t.Fatalf("want DOWN, flapping and one recovery, got %+v", childEvents)
	}
	if childEvents[0].To != StateDown || !childEvents[1].Flapping {
		t.Fatalf("unexpected initial transitions: %+v", childEvents)
	}
	up := childEvents[2]
	if up.From != StateDown || up.To != StateUp || up.Flapping || !up.DownSince.Equal(since) ||
		up.Check != "icmp" || up.Layer != layerLAN {
		t.Fatalf("recovery lost the original incident: %+v", up)
	}
}

func TestFlapSuppressionDirtySnapshot(t *testing.T) {
	t.Parallel()
	parent := alertTarget("router", "tsping")
	child := alertTarget("nas", "icmp")
	child.FlapLimit = 1
	al, clk, _ := testAlerterOpt(t, []*Target{parent, child}, map[string]string{"nas": "router"}, -1, nil)
	pass(al, parent)
	pass(al, child)
	since := clk.Now()
	failN(al, child, "icmp", layerLAN, 3)
	recoverTarget(al, child)
	failN(al, parent, "tsping", layerTunnel, 3)
	before := al.Snapshots()[0]
	advanceAlertClock(al, clk, child.FlapWindow)
	assertOpenSuppressedIncident(t, al, since, false)
	al.Acknowledge(child.Name, before.Sequence)
	settled := al.Snapshots()[0]
	if !settled.Dirty || settled.Sequence <= before.Sequence {
		t.Fatal("stale acknowledgment cleared the settled incident")
	}
	recoverTarget(al, parent)
	pass(al, child)
	al.Acknowledge(child.Name, settled.Sequence)
	recovered := al.Snapshots()[0]
	if recovered.State != StateUp || !recovered.Dirty || !recovered.DownSince.Equal(since) ||
		recovered.Sequence <= settled.Sequence {
		t.Fatalf("overflow lost the child's recovery: %+v", recovered)
	}
	al.Acknowledge(child.Name, recovered.Sequence)
	if al.Snapshots()[0].Dirty {
		t.Fatal("reconciled recovery is still dirty")
	}
}

func TestRecoveryLostToFullQueueStaysDirty(t *testing.T) {
	t.Parallel()
	nas := alertTarget("nas", "icmp")
	other := alertTarget("other", "icmp")
	al, _, tr := testAlerterOpt(t, []*Target{nas, other}, nil, 1, nil)
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	al.addConsumer(consumerFunc(func(Transition) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
	}))
	t.Cleanup(func() { close(gate) })
	pass(al, nas)
	pass(al, other)
	failN(al, nas, "icmp", layerLAN, 3)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("consumer never received the first DOWN")
	}
	failN(al, other, "icmp", layerLAN, 3)
	recoverTarget(al, nas)
	snap := al.Snapshots()[0]
	if snap.Name != "nas" || snap.State != StateUp || !snap.Dirty || snap.DownSince.IsZero() {
		t.Fatalf("dropped recovery is not held in the dirty snapshot: %+v", snap)
	}
	gate <- struct{}{}
	gate <- struct{}{}
	for _, event := range tr.wait(t, 2) {
		if event.Target.Name == "nas" && event.To == StateUp {
			t.Fatalf("recovery was delivered despite a full queue: %+v", event)
		}
	}
	al.Acknowledge("nas", snap.Sequence)
	if al.Snapshots()[0].Dirty {
		t.Fatal("reconciled recovery is still dirty")
	}
}

func TestCollectorImpairmentSuppresses(t *testing.T) {
	t.Parallel()
	t.Run("up and unknown", testImpairUpAndUnknown)
	t.Run("held", testImpairHeld)
	t.Run("releasing", testImpairReleasing)
	t.Run("local unaffected", testImpairLocalUnaffected)
	t.Run("already down", testImpairAlreadyDown)
	t.Run("failures while impaired", testImpairFailuresWhileDown)
}

func testImpairUpAndUnknown(t *testing.T) {
	t.Parallel()
	up := alertTarget("up", "icmp")
	unknown := alertTarget("unknown", "icmp")
	al, _, tr := testAlerter(t, []*Target{up, unknown}, nil)
	pass(al, up)
	al.SetCollectorImpaired(true)
	requireState(t, al, "up", StateSuppressed)
	requireState(t, al, "unknown", StateSuppressed)
	tr.expectNone(t)
}

func testImpairHeld(t *testing.T) {
	t.Parallel()
	parent := alertTarget("router", "tsping")
	child := alertTarget("sw", "icmp")
	al, _, tr := testAlerter(t, []*Target{parent, child}, map[string]string{"sw": "router"})
	pass(al, parent)
	pass(al, child)
	failN(al, child, "icmp", layerControl, 3)
	requireState(t, al, "sw", StateUp)
	al.SetCollectorImpaired(true)
	requireState(t, al, "sw", StateSuppressed)
	tr.expectNone(t)
}

func testImpairReleasing(t *testing.T) {
	t.Parallel()
	parent := alertTarget("router", "tsping")
	child := alertTarget("nas", "tcp:445")
	al, _, tr := testAlerter(t, []*Target{parent, child}, map[string]string{"nas": "router"})
	pass(al, child)
	failN(al, parent, "tsping", layerTunnel, 3)
	recoverTarget(al, parent)
	tr.wait(t, 2)
	al.SetCollectorImpaired(true)
	pass(al, child)
	requireState(t, al, "nas", StateSuppressed)
	tr.expectQuiet(t, 2)
}

func testImpairLocalUnaffected(t *testing.T) {
	t.Parallel()
	local := alertTarget("disk", "tcp:9")
	local.Network = NetworkLocal
	tail := alertTarget("nas", "icmp")
	al, _, tr := testAlerter(t, []*Target{local, tail}, nil)
	pass(al, local)
	pass(al, tail)
	al.SetCollectorImpaired(true)
	requireState(t, al, "disk", StateUp)
	requireState(t, al, "nas", StateSuppressed)
	failN(al, local, "tcp:9", layerService, 3)
	got := tr.wait(t, 1)
	if got[0].Target.Name != "disk" || got[0].To != StateDown {
		t.Fatalf("%+v", got[0])
	}
}

func testImpairAlreadyDown(t *testing.T) {
	t.Parallel()
	printer := alertTarget("nyc-printer", "tcp:445")
	al, _, tr := testAlerter(t, []*Target{printer}, nil)
	pass(al, printer)
	failN(al, printer, "tcp:445", layerService, 3)
	al.SetCollectorImpaired(true)
	requireState(t, al, "nyc-printer", StateDown)
	recoverTarget(al, printer)
	got := tr.wait(t, 2)
	if got[1].From != StateDown || got[1].To != StateUp || got[1].Target.Name != "nyc-printer" {
		t.Fatalf("%+v", got[1])
	}
}

func testImpairFailuresWhileDown(t *testing.T) {
	t.Parallel()
	nas := alertTarget("nas", "tcp:445")
	al, _, tr := testAlerter(t, []*Target{nas}, nil)
	pass(al, nas)
	al.SetCollectorImpaired(true)
	failN(al, nas, "tcp:445", layerService, 3)
	requireState(t, al, "nas", StateSuppressed)
	tr.expectNone(t)
}

func requireState(t *testing.T, al *alerter, name string, want State) {
	t.Helper()
	if got := gotState(al, name); got != want {
		t.Fatalf("%s state %s, want %s", name, got, want)
	}
}

func TestCollectorImpairmentRelease(t *testing.T) {
	t.Parallel()
	targets := []*Target{}
	want := []string{}
	for i := range 19 {
		name := fmt.Sprintf("n%02d", i)
		targets = append(targets, alertTarget(name, "icmp"))
		want = append(want, name)
	}
	nas := alertTarget("nyc-nas", "tcp:445")
	targets = append(targets, nas)
	want = append(want, nas.Name)
	local := alertTarget("disk", "tcp:9")
	local.Network = NetworkLocal
	targets = append(targets, local)
	slices.Sort(want)
	al, _, tr := testAlerter(t, targets, nil)
	for _, target := range targets {
		pass(al, target)
	}
	al.SetCollectorImpaired(true)
	if gotState(al, "disk") != StateUp {
		t.Fatalf("local %s", gotState(al, "disk"))
	}
	held := al.CollectorHeld()
	if !slices.Equal(held, want) {
		t.Fatalf("held %v", held)
	}
	released := al.SetCollectorImpaired(false)
	if !slices.Equal(released, want) || al.CollectorHeld() != nil {
		t.Fatalf("released %v held %v", released, al.CollectorHeld())
	}
	if got := trapRechecks(tr); !slices.Equal(got, want) {
		t.Fatalf("rechecks %v", got)
	}
	for _, target := range targets {
		if target.Name == nas.Name || target.Name == local.Name {
			continue
		}
		pass(al, target)
		if gotState(al, target.Name) != StateUp {
			t.Fatalf("%s %s", target.Name, gotState(al, target.Name))
		}
	}
	failN(al, nas, "tcp:445", layerService, 3)
	got := tr.wait(t, 1)
	if got[0].Target.Name != "nyc-nas" || got[0].From != StateSuppressed || got[0].To != StateDown {
		t.Fatalf("%+v", got[0])
	}
}

func TestCollectorImpairmentParentStaysDown(t *testing.T) {
	t.Parallel()
	router := alertTarget("nyc-router", "tsping")
	nas := alertTarget("nyc-nas", "tcp:445")
	al, _, tr := testAlerter(t, []*Target{router, nas}, map[string]string{"nyc-nas": "nyc-router"})
	pass(al, nas)
	failN(al, router, "tsping", layerTunnel, 3)
	al.SetCollectorImpaired(true)
	released := al.SetCollectorImpaired(false)
	if slices.Contains(released, "nyc-nas") || gotState(al, "nyc-nas") != StateSuppressed {
		t.Fatalf("released %v nas %s", released, gotState(al, "nyc-nas"))
	}
	if gotState(al, "nyc-router") != StateDown {
		t.Fatalf("router %s", gotState(al, "nyc-router"))
	}
	tr.expectQuiet(t, 1)
}

func TestCollectorImpairmentLocalChild(t *testing.T) {
	t.Parallel()
	t.Run("passing parent", testImpairLocalChildPassingParent)
	t.Run("parent already down", testImpairLocalChildParentDown)
	t.Run("down above held parent", testImpairLocalChildDownAbove)
	t.Run("release omits local", testImpairLocalChildRelease)
}

func testImpairLocalChildPassingParent(t *testing.T) {
	t.Parallel()
	router := alertTarget("router", "tsping")
	child := alertTarget("lan-nas", "icmp")
	child.Network = NetworkLocal
	al, _, tr := testAlerter(t, []*Target{router, child}, map[string]string{"lan-nas": "router"})
	pass(al, router)
	pass(al, child)
	al.SetCollectorImpaired(true)
	requireState(t, al, "lan-nas", StateUp)
	requireState(t, al, "router", StateSuppressed)
	failN(al, child, "icmp", layerLAN, 3)
	got := tr.wait(t, 1)
	if got[0].Target.Name != "lan-nas" || got[0].From != StateUp || got[0].To != StateDown {
		t.Fatalf("%+v", got[0])
	}
}

func testImpairLocalChildParentDown(t *testing.T) {
	t.Parallel()
	router := alertTarget("router", "tsping")
	child := alertTarget("lan-nas", "icmp")
	child.Network = NetworkLocal
	al, _, _ := testAlerter(t, []*Target{router, child}, map[string]string{"lan-nas": "router"})
	pass(al, router)
	pass(al, child)
	failN(al, router, "tsping", layerTunnel, 3)
	requireState(t, al, "lan-nas", StateSuppressed)
	if got := al.SetCollectorImpaired(true); slices.Contains(got, "lan-nas") {
		t.Fatalf("impairment released %v", got)
	}
	requireState(t, al, "lan-nas", StateSuppressed)
	released := al.SetCollectorImpaired(false)
	if slices.Contains(released, "lan-nas") || gotState(al, "lan-nas") != StateSuppressed {
		t.Fatalf("released %v state %s", released, gotState(al, "lan-nas"))
	}
}

func testImpairLocalChildDownAbove(t *testing.T) {
	t.Parallel()
	edge := alertTarget("edge", "tsping")
	router := alertTarget("router", "tsping")
	child := alertTarget("lan-nas", "icmp")
	child.Network = NetworkLocal
	parents := map[string]string{"router": "edge", "lan-nas": "router"}
	al, _, _ := testAlerter(t, []*Target{edge, router, child}, parents)
	pass(al, edge)
	pass(al, router)
	pass(al, child)
	failN(al, edge, "tsping", layerTunnel, 3)
	requireState(t, al, "router", StateSuppressed)
	requireState(t, al, "lan-nas", StateSuppressed)
	if got := al.SetCollectorImpaired(true); slices.Contains(got, "lan-nas") {
		t.Fatalf("impairment released %v", got)
	}
	requireState(t, al, "lan-nas", StateSuppressed)
	requireState(t, al, "edge", StateDown)
}

func testImpairLocalChildRelease(t *testing.T) {
	t.Parallel()
	router := alertTarget("router", "tsping")
	child := alertTarget("lan-nas", "icmp")
	child.Network = NetworkLocal
	al, _, _ := testAlerter(t, []*Target{router, child}, map[string]string{"lan-nas": "router"})
	pass(al, router)
	pass(al, child)
	al.SetCollectorImpaired(true)
	requireState(t, al, "lan-nas", StateUp)
	released := al.SetCollectorImpaired(false)
	if slices.Contains(released, "lan-nas") || !slices.Contains(released, "router") {
		t.Fatalf("released %v", released)
	}
	requireState(t, al, "lan-nas", StateUp)
}

func TestCollectorImpairmentNil(t *testing.T) {
	t.Parallel()
	var al *alerter
	if al.SetCollectorImpaired(true) != nil || al.CollectorHeld() != nil {
		t.Fatal("nil alerter")
	}
}

func trapRechecks(tr *trap) []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.rechecks)
}
