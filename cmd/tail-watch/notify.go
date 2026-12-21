package main

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"tailscale.com/tstime"
)

const (
	defaultIntakeCap  = 4096
	reconcileInterval = time.Second
)

// alertBridge is the part of the alert state machine the notifier uses.
type alertBridge interface {
	Snapshots() []alertSnapshot
	Acknowledge(name string, seq uint64)
	MarkDirty(name string)
	FirstRoundDone() <-chan struct{}
}

type notifierConfig struct {
	Clock     tstime.Clock
	Log       *slog.Logger
	Sinks     []SinkConfig
	Collector CollectorInfo
	StateDir  string
	Alerts    alertBridge
	// Tags reports the tailnet tags of the node a target resolves to.
	Tags     func(target string) []string
	Registry prometheus.Registerer
	NewSink  func(SinkConfig) (sink, error)
	// Env carries sink connections. Nil uses the default dialer.
	Env    netEnv
	Jitter func() float64
	// IntakeCap overrides the 4096-slot intake for tests.
	IntakeCap int
	// Silences is the maintenance-window store. Nil means nothing is silenced.
	// The notifier reads only the published map and does not take the store mutex.
	Silences *silenceStore
	// DegradeActive returns currently active degradation notices for name so
	// silence release can replay still-active warnings once the silence ends.
	DegradeActive func(target string) []DegradedNotice
	// OnDegradedQueued records that a target.degraded event was queued to at
	// least one sink.
	OnDegradedQueued func(target, reason string)
}

// notifier turns alert transitions into incidents and sink deliveries. One
// mutex guards the book; every mutation and its durable commit happen under it,
// so workers only see new intents after they are committed. Checks never touch
// that mutex: ObserveTransition only writes to the intake channel.
type notifier struct {
	cfg            notifierConfig
	log            *slog.Logger
	clock          tstime.Clock
	m              *notifyMetrics
	intake         chan Transition
	degradedIntake chan DegradedNotice

	mu         sync.Mutex
	b          *book
	store      *stateStore
	sinks      map[string]sink
	reconciled map[string]uint64
	// withheld names a target whose down, escalation or flap was dropped
	// under a silence. A later tick releases it once that silence ends.
	withheld map[string]bool
	// withheldDegraded holds target.degraded notices withheld during a silence,
	// keyed by target name then reason+check.
	withheldDegraded map[string]map[string]DegradedNotice
	// flapReleased is the newest sequence a flapping silence release
	// recorded. A down, escalation or flap at or below it was already
	// covered by that target.flapping.
	flapReleased map[string]uint64
	wake         map[string]chan struct{}
	persistBad   bool

	cancel context.CancelFunc
	wg     sync.WaitGroup

	// routes is the latest published route snapshot. A nil load means no routes.
	routes atomic.Pointer[routeTable]
}

func newNotifier(cfg notifierConfig) (*notifier, error) {
	if cfg.Clock == nil {
		cfg.Clock = tstime.StdClock{}
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Jitter == nil {
		cfg.Jitter = rand.Float64
	}
	if cfg.IntakeCap <= 0 {
		cfg.IntakeCap = defaultIntakeCap
	}
	if cfg.NewSink == nil {
		cfg.NewSink = func(sc SinkConfig) (sink, error) { return newSinkWithEnv(sc, cfg.Collector, cfg.Env) }
	}
	m := newNotifyMetrics(cfg.Registry, cfg.StateDir != "")
	n := &notifier{
		cfg: cfg, log: cfg.Log, clock: cfg.Clock, m: m,
		intake:           make(chan Transition, cfg.IntakeCap),
		degradedIntake:   make(chan DegradedNotice, cfg.IntakeCap),
		mu:               sync.Mutex{},
		b:                newBook(cfg.Log, m, cfg.Sinks),
		store:            nil,
		sinks:            map[string]sink{},
		reconciled:       map[string]uint64{},
		withheld:         map[string]bool{},
		withheldDegraded: map[string]map[string]DegradedNotice{},
		flapReleased:     map[string]uint64{},
		wake:             map[string]chan struct{}{},
		persistBad:       false,
		cancel:           nil,
		wg:               sync.WaitGroup{},
		routes:           atomic.Pointer[routeTable]{},
	}
	for _, sc := range cfg.Sinks {
		s, err := cfg.NewSink(sc)
		if err != nil {
			return nil, err
		}
		n.sinks[sc.Name] = s
		n.wake[sc.Name] = make(chan struct{}, 1)
		m.queueLen(sc.Name, 0)
	}
	if cfg.StateDir != "" {
		store, err := newStateStore(cfg.StateDir, cfg.Log)
		if err != nil {
			return nil, err
		}
		st, err := store.load()
		if err != nil {
			return nil, err
		}
		n.store = store
		if st != nil {
			n.b.restore(st, cfg.Clock.Now())
		}
		n.commitLocked()
	}
	return n, nil
}

// attach connects the notifier to the alert state machine and presence tags
// before Start.
func (n *notifier) attach(al alertBridge, tags func(string) []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cfg.Alerts = al
	n.cfg.Tags = tags
}

// ObserveTransition queues tr without I/O or waiting. A full intake drops the
// transition and marks its target dirty for reconciliation.
func (n *notifier) ObserveTransition(tr Transition) {
	select {
	case n.intake <- tr:
	default:
		n.m.dropped(sinkIntake, reasonQueueFull)
		n.log.Warn("notification intake full; transition dropped", "target", tr.Target.Name, "seq", tr.Sequence)
		if n.cfg.Alerts != nil {
			n.cfg.Alerts.MarkDirty(tr.Target.Name)
		}
	}
}

// Start runs the coordinator and one worker per sink until ctx ends or Stop.
func (n *notifier) Start(ctx context.Context) {
	ctx, n.cancel = context.WithCancel(ctx)
	n.wg.Add(1)
	go n.loop(ctx)
	for _, sc := range n.cfg.Sinks {
		w := &worker{
			n: n, cfg: sc, s: n.sinks[sc.Name], wake: n.wake[sc.Name],
			loop:   retryLoop{clock: n.clock, jitter: n.cfg.Jitter, sink: n.sinks[sc.Name], last: time.Time{}},
			resume: nil, windowStart: time.Time{},
		}
		n.wg.Add(1)
		go w.run(ctx)
	}
	if n.cfg.Alerts != nil {
		n.wg.Add(1)
		go n.watchFirstRound(ctx)
	}
}

// Stop ends the workers and waits for them. Attempted deliveries stay attempted.
func (n *notifier) Stop() {
	if n.cancel != nil {
		n.cancel()
	}
	n.wg.Wait()
}

func (n *notifier) loop(ctx context.Context) {
	defer n.wg.Done()
	tk, tick := n.clock.NewTicker(reconcileInterval)
	defer tk.Stop()
	for {
		select {
		case tr := <-n.intake:
			n.handle(tr)
		case notice := <-n.degradedIntake:
			n.handleDegraded(notice)
		case <-tick:
			n.releaseSilences()
			n.reconcile()
			n.retryPersist()
		case <-ctx.Done():
			return
		}
	}
}

func (n *notifier) handle(tr Transition) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.applyLocked(tr, false) {
		n.commitLocked()
		n.wakeLocked()
	}
}

// reconcile applies every dirty alert snapshot, so a dropped transition or a
// removed target still gets its event without another state change.
func (n *notifier) reconcile() {
	if n.cfg.Alerts == nil {
		return
	}
	snaps := n.cfg.Alerts.Snapshots()
	n.mu.Lock()
	defer n.mu.Unlock()
	changed := false
	for _, s := range snaps {
		if !s.Dirty {
			continue
		}
		if n.applyLocked(transitionOfSnapshot(s), s.Removed) {
			changed = true
		}
	}
	if changed {
		n.commitLocked()
		n.wakeLocked()
	}
}

func transitionOfSnapshot(s alertSnapshot) Transition {
	return Transition{
		Sequence: s.Sequence, Target: s.Target, From: s.State, To: s.State, Flapping: false,
		Check: s.Check, Layer: s.Layer, Err: s.Err, Since: s.Since, At: s.At, Failures: s.Failures,
		Path: s.Path, Dependents: nil, DownSince: s.DownSince,
	}
}

// applyLocked maps one transition (or reconciled snapshot) onto the incident
// book and reports whether anything changed. Sequences at or below the
// target's reconciled sequence are stale and ignored. A stale sequence that
// the flap-release watermark still covers is acknowledged, so reconcile
// clears a dirty snapshot the flapping release left in place without
// applying it again. It loads the route table once and passes that table to
// withholdLocked and escalateLocked, so a route edit between the two cannot
// change whether a silence withholds the escalation. A transition at or
// below the target's flap-release watermark is dropped when it would be a
// down, an escalation or a flap: the release already queued that
// target.flapping, and a queued down must not open a page while the target
// is still damping. A recovery and a removal still apply. The watermark is
// cleared once the reconciled sequence passes it, and when the target is
// removed. A down, escalation or flap sent normally, rather than withheld,
// drops the target from withheld so a later silence release does not send
// that event again.
func (n *notifier) applyLocked(tr Transition, removed bool) bool {
	name := tr.Target.Name
	if removed {
		delete(n.flapReleased, name)
	}
	if tr.Sequence != 0 && tr.Sequence <= n.reconciled[name] {
		n.acknowledgeCoveredLocked(name, tr.Sequence)
		return false
	}
	rel, covered := n.flapReleased[name]
	n.reconciled[name] = max(n.reconciled[name], tr.Sequence)
	n.clearPassedFlapRelease(name)
	if n.cfg.Alerts != nil {
		defer n.cfg.Alerts.Acknowledge(name, tr.Sequence)
	}
	inc := n.b.openIncidentFor(name)
	if removed {
		if inc == nil {
			return false
		}
		return n.closeLocked(inc, n.clock.Now(), nil, reasonRemoved)
	}
	kind := mapTransition(tr, inc != nil)
	if covered && tr.Sequence != 0 && tr.Sequence <= rel &&
		(kind == mapDown || kind == mapEscalate || kind == mapFlapping) {
		return false
	}
	routes := n.routes.Load()
	if n.withholdLocked(tr, inc, kind, routes) {
		return false
	}
	sent := false
	switch kind {
	case mapDown:
		sent = n.openDownLocked(tr)
	case mapRecovered:
		return n.closeLocked(inc, tr.At, tr.Dependents, "")
	case mapEscalate:
		sent = n.escalateLocked(inc, tr, routes)
	case mapFlapping:
		id, ok := n.newIDLocked(prefixEvent)
		if !ok {
			return false
		}
		n.enqueueOn(newFlappingEvent(id, n.cfg.Collector, tr), tr.Target.Route)
		sent = true
	case mapNone:
		return false
	}
	if sent {
		delete(n.withheld, name)
	}
	return sent
}

// acknowledgeCoveredLocked clears a dirty snapshot whose sequence the
// flap-release watermark already covers. The sequence was reconciled, so
// the snapshot is not applied again.
func (n *notifier) acknowledgeCoveredLocked(name string, seq uint64) {
	if n.cfg.Alerts == nil {
		return
	}
	if rel, covered := n.flapReleased[name]; covered && seq <= rel {
		n.cfg.Alerts.Acknowledge(name, seq)
	}
}

// clearPassedFlapRelease drops a watermark the reconciled sequence has passed.
// A transition at or below that sequence is already stale.
func (n *notifier) clearPassedFlapRelease(name string) {
	if rel, ok := n.flapReleased[name]; ok && n.reconciled[name] > rel {
		delete(n.flapReleased, name)
	}
}

// withholdLocked drops a silenced down or flap, and a silenced escalation
// only when it would replace the open incident, and records that target in
// withheld. routes is the caller's table for this decision, the same one
// passed to escalateLocked, so a route publication between the two cannot
// change the answer. A refused escalation is not a silenced event, so the
// caller still runs escalateLocked, which changes nothing. The book is
// unchanged here. The caller has already recorded the sequence.
func (n *notifier) withholdLocked(tr Transition, inc *incident, kind mapKind, routes *routeTable) bool {
	switch kind {
	case mapDown, mapFlapping:
	case mapEscalate:
		if !wouldEscalate(inc, tr, routes) {
			return false
		}
	case mapNone, mapRecovered:
		return false
	default:
		return false
	}
	name := tr.Target.Name
	sil, ok := n.cfg.Silences.active(name, n.clock.Now())
	if !ok {
		return false
	}
	n.withheld[name] = true
	typ := EventDown
	if kind == mapFlapping {
		typ = EventFlapping
	}
	n.m.silenced(typ)
	n.log.Info("notification silenced",
		"target", name, "type", string(typ), "ends_at", sil.EndsAt.UTC().Format(time.RFC3339))
	return true
}

// openDownLocked opens a down incident for tr, as a mapped down does.
func (n *notifier) openDownLocked(tr Transition) bool {
	name := tr.Target.Name
	id, ok := n.newIDLocked(prefixEvent)
	if !ok {
		return false
	}
	ev := newDownEventIn(id, n.cfg.Collector, tr, n.routes.Load())
	sinks, mention := n.routeLocked(ev, tr.Target.Route)
	n.b.openIncident(ev, targetDefOf(tr.Target), downSinceOf(tr), sinks, mention)
	n.log.Info("incident opened", "target", name, "event", id, "check", tr.Check, "layer", string(tr.Layer))
	return true
}

// releaseSilences pages every withheld target whose silence is no longer
// active at clock.Now. Snapshots are read only when withheld is non-empty,
// and never while n.mu is held. A silence that is still active, including
// one whose end was extended, stays withheld. A target that was silenced but
// withheld nothing is left alone.
func (n *notifier) releaseSilences() {
	n.mu.Lock()
	if len(n.withheld) == 0 && len(n.withheldDegraded) == 0 {
		n.mu.Unlock()
		return
	}
	n.mu.Unlock()
	snaps := n.snapshotsByName()
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.clock.Now()
	ended := make([]string, 0)
	for name := range n.withheld {
		if _, silenced := n.cfg.Silences.active(name, now); silenced {
			continue
		}
		ended = append(ended, name)
	}
	slices.Sort(ended)
	changed := false
	for _, name := range ended {
		delete(n.withheld, name)
		if n.releaseSilencedLocked(name, snaps[name], now) {
			changed = true
		}
	}
	if n.releaseDegradedSilencesLocked(now) {
		changed = true
	}
	if changed {
		n.commitLocked()
		n.wakeLocked()
	}
}

func (n *notifier) releaseDegradedSilencesLocked(now time.Time) bool {
	if len(n.withheldDegraded) == 0 {
		return false
	}
	ended := make([]string, 0)
	for name := range n.withheldDegraded {
		if _, silenced := n.cfg.Silences.active(name, now); silenced {
			continue
		}
		ended = append(ended, name)
	}
	slices.Sort(ended)
	changed := false
	for _, name := range ended {
		held := n.withheldDegraded[name]
		delete(n.withheldDegraded, name)
		if n.cfg.DegradeActive == nil {
			continue
		}
		active := n.cfg.DegradeActive(name)
		for _, cur := range active {
			stored, ok := held[degradedKey(cur)]
			if !ok {
				continue
			}
			stored.At = now
			if n.enqueueDegradedLocked(stored) {
				changed = true
			}
		}
	}
	return changed
}

func degradedKey(notice DegradedNotice) string {
	return notice.Reason + "\x00" + notice.Check
}

func (n *notifier) snapshotsByName() map[string]alertSnapshot {
	out := map[string]alertSnapshot{}
	if n.cfg.Alerts == nil {
		return out
	}
	for _, s := range n.cfg.Alerts.Snapshots() {
		out[s.Name] = s
	}
	return out
}

// releaseSilencedLocked queues what name should send from its latest snapshot.
// A snapshot that is still flapping queues one target.flapping, whether or
// not an incident is open, and does not open or escalate. A non-flapping DOWN
// snapshot opens a down when no incident is open and otherwise escalates.
// That escalation uses the route table this call loads once.
// A released down or escalation records and acknowledges the snapshot
// sequence, so reconcile does not apply that snapshot again on this tick and
// an older queued transition cannot close the released incident or page
// twice. A flapping release records the sequence as the flap-release
// watermark and does not acknowledge it, so the snapshot stays dirty. When
// that sequence is still ahead of n.reconciled, reconcile re-applies it:
// applyLocked drops a down, escalation or flap at or below the watermark, so
// a DOWN copy does not page during damping or send a second flap, and it
// still applies a recovery or a removal, so an UP copy closes an open
// incident. A sequence already reconciled is only acknowledged, which still
// clears the dirty mark. n.reconciled stays unchanged, so a recovery still
// waiting in the intake applies, and a queued down, escalation or flap at
// or below the watermark is dropped. A release that queues nothing leaves
// the sequence alone, as does a missing, removed or non-DOWN snapshot that
// is not flapping, so a queued transition still applies. The event time is
// now, so a long silence does not expire or mark the notification late.
// paged is true when any notification was queued, including target.flapping.
func (n *notifier) releaseSilencedLocked(name string, s alertSnapshot, now time.Time) bool {
	page := false
	if s.Name == name && !s.Removed && s.Flapping {
		tr := transitionOfSnapshot(s)
		tr.At = now
		tr.Flapping = true
		id, ok := n.newIDLocked(prefixEvent)
		if ok {
			n.enqueueOn(newFlappingEvent(id, n.cfg.Collector, tr), tr.Target.Route)
			page = true
		}
	} else if s.Name == name && !s.Removed && s.State == StateDown {
		tr := transitionOfSnapshot(s)
		tr.At = now
		tr.Flapping = false
		if inc := n.b.openIncidentFor(name); inc == nil {
			page = n.openDownLocked(tr)
		} else {
			routes := n.routes.Load()
			page = n.escalateLocked(inc, tr, routes)
		}
	}
	if page {
		if s.Flapping {
			n.flapReleased[name] = max(n.flapReleased[name], s.Sequence)
			n.clearPassedFlapRelease(name)
		} else {
			n.reconciled[name] = max(n.reconciled[name], s.Sequence)
			n.clearPassedFlapRelease(name)
			if n.cfg.Alerts != nil {
				defer n.cfg.Alerts.Acknowledge(name, s.Sequence)
			}
		}
	}
	n.log.Info("silence ended", "target", name, "paged", page)
	return page
}

// wouldEscalate reports whether tr would replace inc. escalateLocked and
// withholdLocked share it, so a silence withholds an escalation only when
// that escalation would be sent.
func wouldEscalate(inc *incident, tr Transition, routes *routeTable) bool {
	// A restored incident's snapshot names no tripping check, so it cannot
	// say what severity the target would page at now.
	if inc == nil || tr.Check == "" {
		return false
	}
	return downSeverity(tr, routes).rank() > inc.Down.Severity.rank()
}

// escalateLocked replaces inc with a new incident when wouldEscalate reports
// that tr outranks it: inc closes with reason escalated, then the new down
// opens. routes is the table the caller loaded for this decision, and the
// new down is ranked with it. A down that does not outrank inc, or names no
// check, changes nothing.
func (n *notifier) escalateLocked(inc *incident, tr Transition, routes *routeTable) bool {
	if !wouldEscalate(inc, tr, routes) {
		return false
	}
	id, ok := n.newIDLocked(prefixEvent)
	if !ok {
		return false
	}
	ev := newDownEventIn(id, n.cfg.Collector, tr, routes)
	if !n.closeLocked(inc, tr.At, nil, reasonEscalated) {
		return false
	}
	sinks, mention := n.routeLocked(ev, tr.Target.Route)
	n.b.openIncident(ev, targetDefOf(tr.Target), downSinceOf(tr), sinks, mention)
	n.log.Info("incident escalated", "target", tr.Target.Name, "event", id, "check", tr.Check,
		"from", string(inc.Down.Severity), "to", string(ev.Severity))
	return true
}

func (n *notifier) closeLocked(inc *incident, at time.Time, deps []string, reason string) bool {
	id, ok := n.newIDLocked(prefixEvent)
	if !ok {
		return false
	}
	n.b.closeIncident(inc, newRecoveredEvent(id, n.cfg.Collector, inc, at, deps, reason))
	n.log.Info("incident closed", "target", inc.Target.Name, "event", id, "reason", reason)
	return true
}

func (n *notifier) newIDLocked(prefix string) (string, bool) {
	id, err := newID(prefix, n.clock.Now(), nil)
	if err != nil {
		n.log.Error("cannot allocate event id", "err", err)
		return "", false
	}
	return id, true
}

// routeLocked lists the sinks whose filters accept ev, in config order, and
// the mention to store on a page-severity down. route narrows the candidates
// before the sink filters run.
func (n *notifier) routeLocked(ev Event, route string) ([]string, string) {
	indexes, mention := routeCandidates(n.cfg.Sinks, n.routes.Load(), ev, route)
	var tags []string
	if ev.Target != nil && n.cfg.Tags != nil {
		tags = n.cfg.Tags(ev.Target.Name)
	}
	var names []string
	for _, idx := range indexes {
		if idx < 0 || idx >= len(n.cfg.Sinks) {
			continue
		}
		sc := n.cfg.Sinks[idx]
		if ok, _ := sc.explain(ev, tags); ok {
			names = append(names, sc.Name)
		}
	}
	return names, mention
}

// enqueueLocked queues an event that opens no incident and is not routed.
func (n *notifier) enqueueLocked(ev Event) {
	n.enqueueOn(ev, "")
}

// ObserveDegraded queues a warn-only target.degraded notice without I/O,
// locking, or blocking the probe goroutine. A full intake drops the notice.
func (n *notifier) ObserveDegraded(notice DegradedNotice) {
	if n == nil {
		return
	}
	select {
	case n.degradedIntake <- notice:
	default:
		n.m.dropped(sinkIntake, reasonQueueFull)
		n.log.Warn(
			"notification intake full; degraded notice dropped",
			labelTarget, notice.Target.Name,
			labelReason, notice.Reason,
		)
	}
}

func (n *notifier) handleDegraded(notice DegradedNotice) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.clock.Now()
	if n.cfg.Silences != nil {
		if _, silenced := n.cfg.Silences.active(notice.Target.Name, now); silenced {
			if n.withheldDegraded[notice.Target.Name] == nil {
				n.withheldDegraded[notice.Target.Name] = map[string]DegradedNotice{}
			}
			n.withheldDegraded[notice.Target.Name][degradedKey(notice)] = notice
			n.m.silenced(EventDegraded)
			n.log.Info(
				"notification silenced",
				labelTarget, notice.Target.Name,
				"type", EventDegraded,
				labelReason, notice.Reason,
			)
			return
		}
	}
	if n.enqueueDegradedLocked(notice) {
		n.commitLocked()
		n.wakeLocked()
	}
}

func (n *notifier) enqueueDegradedLocked(notice DegradedNotice) bool {
	id, ok := n.newIDLocked(prefixEvent)
	if !ok {
		return false
	}
	ev := newDegradedEvent(id, n.cfg.Collector, notice)
	if n.enqueueOn(ev, notice.Target.Route) == 0 {
		return false
	}
	if n.cfg.OnDegradedQueued != nil {
		n.cfg.OnDegradedQueued(notice.Target.Name, notice.Reason)
	}
	return true
}

// enqueueOn queues ev for the sinks that accept it on route and returns how
// many queues it inserted the event into.
func (n *notifier) enqueueOn(ev Event, route string) int {
	names, _ := n.routeLocked(ev, route)
	inserted := 0
	for _, name := range names {
		if n.b.push(name, &queued{
			Seq: n.b.seq(), IncidentID: "", Event: ev, Attempted: false, UnitID: "", Mention: "",
		}) {
			inserted++
		}
	}
	return inserted
}

func (n *notifier) watchFirstRound(ctx context.Context) {
	defer n.wg.Done()
	select {
	case <-n.cfg.Alerts.FirstRoundDone():
	case <-ctx.Done():
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	id, ok := n.newIDLocked(prefixEvent)
	if !ok {
		return
	}
	n.enqueueLocked(newStartedEvent(id, n.cfg.Collector, n.clock.Now()))
	n.commitLocked()
	n.wakeLocked()
}

// collectorImpaired enqueues one collector.impaired event and, when a sink
// queued it, records the impairment until collector.recovered. The event has
// no target, so it opens no incident and routes and match do not apply.
func (n *notifier) collectorImpaired(since time.Time, errText, state string, warnings, deps []string) {
	n.enqueueCollector(func(id string, at time.Time) Event {
		return newCollectorImpairedEvent(id, n.cfg.Collector, at, since, errText, state, warnings, deps)
	}, func(queued int) {
		if queued == 0 {
			return
		}
		n.b.impairment = &announcedImpairment{
			Since: since, Error: errText, State: state, Warnings: slices.Clone(warnings),
			Collector: n.cfg.Collector.Name,
		}
	})
}

// collectorRecovered enqueues the collector.recovered that ends an announced
// impairment and clears the record in the same commit, including when no sink
// accepts the event. A stored name is the one collector.impaired was sent
// under, so a restart under a new name still resolves that alert; the rest of
// the collector identity stays current. An empty name is a record from before
// the field existed and uses the current name. An impairment this run
// announced stored the current name.
func (n *notifier) collectorRecovered(since time.Time, errText, state string, warnings, deps []string) {
	n.enqueueCollector(func(id string, at time.Time) Event {
		col := n.cfg.Collector
		if n.b.impairment != nil && n.b.impairment.Collector != "" {
			col.Name = n.b.impairment.Collector
		}
		return newCollectorRecoveredEvent(id, col, at, since, errText, state, warnings, deps)
	}, func(int) { n.b.impairment = nil })
}

// restoredImpairment returns the announced impairment loaded from state, or nil.
func (n *notifier) restoredImpairment() *announcedImpairment {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.b.impairment.clone()
}

func (n *notifier) enqueueCollector(build func(id string, at time.Time) Event, update func(queued int)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	id, ok := n.newIDLocked(prefixEvent)
	if !ok {
		return
	}
	queued := n.enqueueOn(build(id, n.clock.Now()), "")
	update(queued)
	n.commitLocked()
	n.wakeLocked()
}

// commitLocked persists the book. On failure the in-memory state stays
// authoritative, delivery continues, and the full state is retried later.
func (n *notifier) commitLocked() {
	n.m.openIncidents(n.b.openCount())
	if n.store == nil {
		return
	}
	if err := n.store.commit(n.b.snapshot()); err != nil {
		n.m.persistFailed()
		if !n.persistBad {
			n.log.Error("notification state not persisted; durability degraded", "err", err)
		}
		n.persistBad = true
		return
	}
	if n.persistBad {
		n.log.Info("notification state persistence restored")
	}
	n.persistBad = false
}

func (n *notifier) retryPersist() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.persistBad {
		n.commitLocked()
	}
}

func (n *notifier) wakeLocked() {
	for _, ch := range n.wake {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// openIncidents returns copies of the open incident records.
func (n *notifier) openIncidents() []incident {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []incident
	for _, id := range n.b.open {
		if inc := n.b.incidents[id]; inc != nil {
			out = append(out, *inc)
		}
	}
	return out
}

// closeRemoved closes name's open incident with reason removed, as when a
// configured target was deleted from the config while tail-watch was stopped.
// The flap-release watermark is folded into the reconciled sequence first:
// deleting it alone would let a down still queued below it open an incident.
func (n *notifier) closeRemoved(name string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if watermark, ok := n.flapReleased[name]; ok {
		n.reconciled[name] = max(n.reconciled[name], watermark)
	}
	delete(n.flapReleased, name)
	if inc := n.b.openIncidentFor(name); inc != nil && n.closeLocked(inc, n.clock.Now(), nil, reasonRemoved) {
		n.commitLocked()
		n.wakeLocked()
	}
}

// worker delivers one sink's queue in order.
type worker struct {
	n           *notifier
	cfg         SinkConfig
	s           sink
	wake        chan struct{}
	loop        retryLoop
	resume      []*unit
	windowStart time.Time
}

func (w *worker) grouped() bool {
	return w.cfg.groupsMessages()
}

func (w *worker) groupCap() int {
	switch {
	case w.cfg.messageSink():
		return w.cfg.QueueSize
	case w.grouped():
		return w.cfg.MaxBatch
	default:
		return 1
	}
}

func (w *worker) run(ctx context.Context) {
	defer w.n.wg.Done()
	w.n.mu.Lock()
	w.resume = w.n.b.sinkUnits(w.cfg.Name)
	w.n.mu.Unlock()
	for ctx.Err() == nil {
		u := w.next(ctx)
		if u == nil {
			return
		}
		w.deliver(ctx, u)
	}
}

// next returns the next request to send, resuming attempted units before
// forming a new one. It blocks until there is work or ctx ends.
func (w *worker) next(ctx context.Context) *unit {
	for {
		if len(w.resume) > 0 {
			u := w.resume[0]
			w.resume = w.resume[1:]
			return u
		}
		if ctx.Err() != nil {
			return nil
		}
		u, delay := w.poll()
		if u != nil {
			return u
		}
		if delay >= 0 && !w.wait(ctx, delay) {
			return nil
		}
	}
}

// poll decides, under the notifier lock, whether a request is ready. It returns
// a formed unit, or how long to wait (zero: until woken; negative: poll again).
func (w *worker) poll() (*unit, time.Duration) {
	n := w.n
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.clock.Now()
	changed := n.b.expireStale(w.cfg.Name, now)
	pending := n.b.pendingItems(w.cfg.Name)
	if len(pending) == 0 {
		if changed {
			n.commitLocked()
		}
		w.windowStart = time.Time{}
		return nil, 0
	}
	if remaining := w.groupRemaining(now, len(pending)); remaining > 0 {
		if changed {
			n.commitLocked()
		}
		return nil, remaining
	}
	u := w.formLocked(pending[:min(len(pending), w.groupCap())], now)
	n.commitLocked()
	w.windowStart = time.Time{}
	if u == nil {
		return nil, -1
	}
	return u, 0
}

// groupRemaining is how much of the group window is left. Zero means send now.
func (w *worker) groupRemaining(now time.Time, pending int) time.Duration {
	if !w.grouped() {
		return 0
	}
	if w.windowStart.IsZero() {
		w.windowStart = now
	}
	if pending >= w.groupCap() {
		return 0
	}
	return max(w.cfg.GroupWait-now.Sub(w.windowStart), 0)
}

// formLocked fixes the first-attempt body of a request and marks its members
// attempted. The commit that follows makes that durable before any send.
func (w *worker) formLocked(items []*queued, now time.Time) *unit {
	n := w.n
	evs := make([]Event, len(items))
	mentions := make([]string, len(items))
	for i, it := range items {
		it.Event.Late = now.Sub(it.Event.Time.Time()) > lateAfter
		evs[i] = it.Event
		mentions[i] = it.Mention
	}
	id := items[0].Event.ID
	if w.grouped() {
		bid, ok := n.newIDLocked(prefixBatch)
		if !ok {
			return nil
		}
		id = bid
	}
	body, err := renderBody(w.s, evs, id, mentions)
	u := n.b.beginUnit(w.cfg.Name, id, items, body)
	if err != nil {
		n.log.Error("cannot render notification", "sink", w.cfg.Name, "err", err)
		n.b.dropUnit(u, reasonPermanent)
		return nil
	}
	if w.cfg.Type == sinkWebhook && w.cfg.Batch {
		n.m.batch(w.cfg.Name, len(items))
	}
	return u
}

// wait blocks until a wake-up, d elapsing (when d > 0) or ctx ending.
func (w *worker) wait(ctx context.Context, d time.Duration) bool {
	var timeout <-chan time.Time
	if d > 0 {
		t, ch := w.n.clock.NewTimer(d)
		defer t.Stop()
		timeout = ch
	}
	select {
	case <-w.wake:
		return true
	case <-timeout:
		return true
	case <-ctx.Done():
		return false
	}
}

func (w *worker) deliver(ctx context.Context, u *unit) {
	n := w.n
	expired := func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.b.unitExpired(u, n.clock.Now())
	}
	onFail := func(res deliveryResult) {
		n.m.failed(w.cfg.Name, res.Reason)
		n.log.WarnContext(ctx, "notification attempt failed", "sink", w.cfg.Name, "id", u.ID, "reason", res.Reason,
			"status", res.Status, "err", res.Err)
	}
	out := w.loop.run(ctx, u.Body, u.ID, expired, onFail)
	if out.Kind == outcomeCancelled {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	switch out.Kind {
	case outcomeDelivered:
		n.b.ackUnit(u, n.clock.Now())
	case outcomePermanent:
		n.log.ErrorContext(
			ctx,
			"notification rejected permanently",
			"sink",
			w.cfg.Name,
			"id",
			u.ID,
			"status",
			out.Result.Status,
		)
		n.b.dropUnit(u, reasonPermanent)
	case outcomeExpired:
		n.b.dropUnit(u, reasonExpired)
	case outcomeCancelled:
		return
	}
	n.commitLocked()
	n.wakeLocked()
}
