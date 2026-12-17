package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"tailscale.com/health"
	"tailscale.com/ipn"
	"tailscale.com/tsconst"
	"tailscale.com/tstime"
	"tailscale.com/types/logger"
	"tailscale.com/util/backoff"
)

const (
	selfHealthWatchMask  = ipn.NotifyInitialState | ipn.NotifyInitialHealthState
	selfHealthBackoffMax = 30 * time.Second

	// collectorSettle is how long tailscaled must stay clear before an
	// impairment ends.
	collectorSettle = 30 * time.Second

	// impairedEventDelay is how long an impairment must last before it is
	// announced. It is measured from the start of the impairment.
	impairedEventDelay = time.Minute

	// selfHealthStartWait is how long startup waits for the first health
	// message or connection error before it schedules tailnet probes.
	selfHealthStartWait = 5 * time.Second

	tailscaledUnreachable = "Unreachable"

	logCollectorImpaired  = "collector impaired"
	logCollectorRecovered = "collector recovered"
	logHealthChanged      = "tailscaled health changed"

	reasonUnreachable = "LocalAPI unreachable"
	reasonStatePrefix = "tailscaled state "
	reasonWarnPrefix  = "health warning "
)

// healthAlerter is the suppression gate a selfHealth drives.
type healthAlerter interface {
	SetCollectorImpaired(on bool) []string
	CollectorHeld() []string
}

// healthNotifier receives collector impairment events. A nil notifier means
// the collector has no sinks.
type healthNotifier interface {
	collectorImpaired(since time.Time, errText, state string, warnings, deps []string)
	collectorRecovered(since time.Time, errText, state string, warnings, deps []string)
}

// selfHealth watches this collector's own tailscaled and decides when the
// collector is impaired. It is not the presence view: its bus subscription
// asks only for state and health.
type selfHealth struct {
	log      *slog.Logger
	clock    tstime.Clock
	watch    func(context.Context, ipn.NotifyWatchOpt) (ipnWatch, error)
	alerter  healthAlerter
	notifier healthNotifier

	impaired prometheus.Gauge
	states   *prometheus.GaugeVec
	warns    *prometheus.GaugeVec

	// emit is taken before mu. Alerter and notifier calls run after mu is released.
	emit        sync.Mutex
	mu          sync.Mutex
	unreachable bool
	state       ipn.State
	warnings    map[health.WarnableCode]struct{}

	effective bool
	since     time.Time
	announced bool
	report    impairmentReport

	settleGen     uint64
	announceGen   uint64
	settleAt      time.Time
	announceAt    time.Time
	settleTimer   tstime.TimerController
	announceTimer tstime.TimerController
	callbacks     sync.WaitGroup

	// ready is closed after the first message has been applied or the first
	// connection error has been marked unreachable.
	ready     chan struct{}
	readyOnce sync.Once
}

// impairmentReport is the most recent non-empty set of raw impairing
// conditions in the current impairment.
type impairmentReport struct {
	errText  string
	state    string
	warnings []string
}

type selfHealthConfig struct {
	Log        *slog.Logger
	Clock      tstime.Clock
	Watch      func(context.Context, ipn.NotifyWatchOpt) (ipnWatch, error)
	Alerter    healthAlerter
	Notifier   healthNotifier
	Registerer prometheus.Registerer
	// Restored is an announced impairment loaded from notification state.
	// Nil starts healthy. When set, the watch begins already announced and
	// does not arm the announce timer.
	Restored *announcedImpairment
}

type healthView struct {
	state    string
	warnings []string
}

func newSelfHealth(cfg selfHealthConfig) *selfHealth {
	clock := cfg.Clock
	if clock == nil {
		clock = tstime.StdClock{}
	}
	h := &selfHealth{
		log:           cfg.Log,
		clock:         clock,
		watch:         cfg.Watch,
		alerter:       cfg.Alerter,
		notifier:      cfg.Notifier,
		impaired:      newCollectorImpairedGauge(),
		states:        newTailscaledStateGauge(),
		warns:         newTailscaledWarnGauge(),
		emit:          sync.Mutex{},
		mu:            sync.Mutex{},
		unreachable:   false,
		state:         ipn.Running,
		warnings:      map[health.WarnableCode]struct{}{},
		effective:     false,
		since:         time.Time{},
		announced:     false,
		report:        impairmentReport{errText: "", state: "", warnings: []string{}},
		settleGen:     0,
		announceGen:   0,
		settleAt:      time.Time{},
		announceAt:    time.Time{},
		settleTimer:   nil,
		announceTimer: nil,
		callbacks:     sync.WaitGroup{},
		ready:         make(chan struct{}),
		readyOnce:     sync.Once{},
	}
	if cfg.Restored != nil {
		h.effective = true
		h.announced = true
		h.since = cfg.Restored.Since
		warnings := slices.Clone(cfg.Restored.Warnings)
		if warnings == nil {
			warnings = []string{}
		}
		h.report = impairmentReport{errText: cfg.Restored.Error, state: cfg.Restored.State, warnings: warnings}
	}
	h.mu.Lock()
	h.installMetrics(cfg.Registerer)
	h.mu.Unlock()
	if cfg.Restored != nil && h.alerter != nil {
		h.alerter.SetCollectorImpaired(true)
	}
	return h
}

func newCollectorImpairedGauge() prometheus.Gauge {
	return prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: metricNamespace,
		Name:      "collector_impaired",
		Help:      "Whether the collector is effectively impaired, 1 while impaired.",
	})
}

func newTailscaledStateGauge() *prometheus.GaugeVec {
	return prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: metricNamespace,
		Name:      "tailscaled_state",
		Help:      "tailscaled backend state, 1 for the current state.",
	}, []string{"state"})
}

func newTailscaledWarnGauge() *prometheus.GaugeVec {
	return prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: metricNamespace,
		Name:      "tailscaled_health_warning",
		Help:      "tailscaled health warning, 1 while the warnable is reported.",
	}, []string{"warnable"})
}

func (h *selfHealth) installMetrics(reg prometheus.Registerer) {
	for _, name := range tailscaledStateNames() {
		h.states.WithLabelValues(name).Set(0)
	}
	for _, code := range healthWarningSeries() {
		h.warns.WithLabelValues(string(code)).Set(0)
	}
	h.paintLocked()
	if reg != nil {
		reg.MustRegister(h.impaired, h.states, h.warns)
	}
}

// run watches the IPN bus until ctx is canceled. A disconnect marks tailscaled
// unreachable and retries with backoff capped at 30 seconds. A state other
// than Running stays on this subscription.
func (h *selfHealth) run(ctx context.Context) {
	if h == nil || h.watch == nil {
		return
	}
	defer h.stopTimers()
	bo := backoff.NewBackoff("selfhealth", h.backoffLogf(), selfHealthBackoffMax)
	bo.Clock = h.clock
	for {
		if ctx.Err() != nil {
			return
		}
		start := h.clock.Now()
		err := h.watchOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if h.clock.Since(start) >= selfHealthBackoffMax {
			bo.BackOff(ctx, nil)
		}
		h.markUnreachable()
		bo.BackOff(ctx, err)
	}
}

func (h *selfHealth) watchOnce(ctx context.Context) error {
	w, err := h.watch(ctx, selfHealthWatchMask)
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	reseed := true
	for {
		n, nextErr := w.Next()
		if nextErr != nil {
			return nextErr
		}
		h.apply(n, reseed)
		reseed = false
	}
}

func (h *selfHealth) backoffLogf() logger.Logf {
	return func(format string, args ...any) {
		if h.log != nil {
			h.log.Debug(fmt.Sprintf(format, args...))
		}
	}
}

// apply records one bus notification. Deadlines already due are applied
// before that notification, so a note cannot cancel a settle or an announce
// whose callback has not taken emit yet.
func (h *selfHealth) apply(n ipn.Notify, reseed bool) {
	h.emit.Lock()
	defer h.emit.Unlock()
	h.mu.Lock()
	due := h.dueLocked(h.clock.Now())
	changed, started, view, reasons := h.absorbLocked(n, reseed)
	h.mu.Unlock()
	h.perform(due)
	h.finish(changed, started, view, reasons)
}

// markUnreachable records a lost bus. Deadlines already due are applied
// before the unreachable state, as in apply.
func (h *selfHealth) markUnreachable() {
	h.emit.Lock()
	defer h.emit.Unlock()
	h.mu.Lock()
	due := h.dueLocked(h.clock.Now())
	if h.unreachable {
		h.mu.Unlock()
		h.perform(due)
		return
	}
	h.unreachable = true
	started := h.reconcileLocked()
	view := h.debugViewLocked()
	reasons := ""
	if started {
		reasons = h.report.errText
	}
	h.mu.Unlock()
	h.perform(due)
	h.finish(true, started, view, reasons)
}

func (h *selfHealth) absorbLocked(n ipn.Notify, reseed bool) (bool, bool, healthView, string) {
	prevUnreach, prevState := h.unreachable, h.state
	prevWarn := sortedCodes(h.warnings)
	h.takeNotifyLocked(n, reseed)
	changed := prevUnreach != h.unreachable || prevState != h.state ||
		!slices.Equal(prevWarn, sortedCodes(h.warnings))
	started := h.reconcileLocked()
	reasons := ""
	if started {
		reasons = h.report.errText
	}
	return changed, started, h.debugViewLocked(), reasons
}

func (h *selfHealth) takeNotifyLocked(n ipn.Notify, reseed bool) {
	if reseed {
		h.unreachable = false
		if n.Health == nil {
			h.warnings = map[health.WarnableCode]struct{}{}
		}
	}
	if n.State != nil {
		h.state = *n.State
	}
	if n.Health != nil {
		h.warnings = warnKeys(n.Health.Warnings)
	}
}

// reconcileLocked applies the raw view to the effective impairment.
// A clear view arms the settle timer once; a raw impairment inside that
// window cancels it and continues the same impairment.
func (h *selfHealth) reconcileLocked() bool {
	started := false
	if h.rawImpairedLocked() {
		// Once announced, collector.recovered repeats this report. Until
		// then it keeps tracking the latest non-empty conditions.
		if rep := h.reportOfLocked(); rep.errText != "" && !h.reportFrozenLocked() {
			h.report = rep
		}
		h.disarmSettleLocked()
		if !h.effective {
			h.effective = true
			h.since = h.clock.Now()
			h.announced = false
			h.armAnnounceLocked()
			started = true
		}
	} else if h.effective && h.settleTimer == nil {
		h.armSettleLocked()
	}
	h.paintLocked()
	return started
}

func (h *selfHealth) rawImpairedLocked() bool {
	return collectorRawImpaired(h.unreachable, h.state, sortedCodes(h.warnings))
}

func (h *selfHealth) reportFrozenLocked() bool {
	return h.effective && h.announced
}

func (h *selfHealth) finish(changed, started bool, view healthView, reasons string) {
	defer h.markReady()
	if changed && h.log != nil {
		h.log.Debug(logHealthChanged, "state", view.state, "warnings", view.warnings)
	}
	if !started {
		return
	}
	if h.log != nil {
		h.log.Warn(logCollectorImpaired, "reasons", reasons)
	}
	if h.alerter != nil {
		h.alerter.SetCollectorImpaired(true)
	}
}

func (h *selfHealth) markReady() {
	if h == nil || h.ready == nil {
		return
	}
	h.readyOnce.Do(func() { close(h.ready) })
}

// healthAction is notifier and alerter work decided under the lock and run
// after it is released. Announce is ordered before the end of the same
// impairment.
type healthAction struct {
	announce  bool
	end       bool
	announced bool
	since     time.Time
	report    impairmentReport
}

func (h *selfHealth) onTimer(settleGen, announceGen uint64) {
	h.emit.Lock()
	defer h.emit.Unlock()
	h.mu.Lock()
	if settleGen != h.settleGen && announceGen != h.announceGen {
		h.mu.Unlock()
		return
	}
	actions := h.dueLocked(h.clock.Now())
	h.mu.Unlock()
	h.perform(actions)
}

// dueLocked applies every timer deadline that now has reached, earliest first.
// A settle that comes before the announce cancels it, so a time jump cannot
// announce an impairment that already ended. Equal deadlines announce first:
// an impairment that ends on its minute was announced.
func (h *selfHealth) dueLocked(now time.Time) []healthAction {
	var actions []healthAction
	for range 2 {
		switch h.nextDue(now) {
		case dueNone:
			return actions
		case dueAnnounce:
			h.announced = true
			h.disarmAnnounceLocked()
			actions = append(actions, healthAction{
				announce: true, end: false, announced: false,
				since: h.since, report: h.report,
			})
		case dueSettle:
			announced := h.announced
			h.effective = false
			h.disarmSettleLocked()
			h.disarmAnnounceLocked()
			h.paintLocked()
			actions = append(actions, healthAction{
				announce: false, end: true, announced: announced,
				since: h.since, report: h.report,
			})
			return actions
		}
	}
	return actions
}

const (
	dueNone = iota
	dueAnnounce
	dueSettle
)

func (h *selfHealth) nextDue(now time.Time) int {
	announceDue := !h.announceAt.IsZero() && !h.announced && !now.Before(h.announceAt)
	settleDue := !h.settleAt.IsZero() && h.effective && !now.Before(h.settleAt)
	switch {
	case announceDue && settleDue && h.settleAt.Before(h.announceAt):
		return dueSettle
	case announceDue:
		return dueAnnounce
	case settleDue:
		return dueSettle
	default:
		return dueNone
	}
}

func (h *selfHealth) perform(actions []healthAction) {
	for _, action := range actions {
		if action.announce {
			h.emitImpaired(action)
		}
		if action.end {
			h.emitRecovered(action)
		}
	}
}

func (h *selfHealth) emitImpaired(action healthAction) {
	if h.notifier == nil {
		return
	}
	var deps []string
	if h.alerter != nil {
		deps = h.alerter.CollectorHeld()
	}
	rep := action.report
	h.notifier.collectorImpaired(action.since, rep.errText, rep.state, slices.Clone(rep.warnings), deps)
}

func (h *selfHealth) emitRecovered(action healthAction) {
	var released []string
	if h.alerter != nil {
		released = h.alerter.SetCollectorImpaired(false)
	}
	if h.log != nil {
		h.log.Info(logCollectorRecovered, "duration", h.clock.Since(action.since), "released", len(released))
	}
	if !action.announced || h.notifier == nil {
		return
	}
	rep := action.report
	h.notifier.collectorRecovered(action.since, rep.errText, rep.state, slices.Clone(rep.warnings), released)
}

func (h *selfHealth) armSettleLocked() {
	h.settleGen++
	h.settleAt = h.clock.Now().Add(collectorSettle)
	settleGen, announceGen := h.settleGen, h.announceGen
	h.settleTimer = h.afterFunc(collectorSettle, func() { h.onTimer(settleGen, announceGen) })
}

func (h *selfHealth) disarmSettleLocked() {
	h.settleGen++
	h.settleAt = time.Time{}
	if h.settleTimer == nil {
		return
	}
	h.settleTimer.Stop()
	h.settleTimer = nil
}

func (h *selfHealth) armAnnounceLocked() {
	h.announceGen++
	h.announceAt = h.clock.Now().Add(impairedEventDelay)
	settleGen, announceGen := h.settleGen, h.announceGen
	h.announceTimer = h.afterFunc(impairedEventDelay, func() { h.onTimer(settleGen, announceGen) })
}

func (h *selfHealth) disarmAnnounceLocked() {
	h.announceGen++
	h.announceAt = time.Time{}
	if h.announceTimer == nil {
		return
	}
	h.announceTimer.Stop()
	h.announceTimer = nil
}

// afterFunc hands timer work to a goroutine. tstest.Clock runs AfterFunc
// callbacks while holding its lock, so the callback itself cannot touch the
// clock.
func (h *selfHealth) afterFunc(d time.Duration, f func()) tstime.TimerController {
	return h.clock.AfterFunc(d, func() {
		h.callbacks.Go(f)
	})
}

func (h *selfHealth) stopTimers() {
	h.mu.Lock()
	h.disarmSettleLocked()
	h.disarmAnnounceLocked()
	h.mu.Unlock()
	h.callbacks.Wait()
}

func (h *selfHealth) paintLocked() {
	if h.effective {
		h.impaired.Set(1)
	} else {
		h.impaired.Set(0)
	}
	current := h.stateLabelLocked()
	for _, name := range tailscaledStateNames() {
		value := 0.0
		if name == current {
			value = 1
		}
		h.states.WithLabelValues(name).Set(value)
	}
	reported := map[string]bool{}
	if !h.unreachable {
		for code := range h.warnings {
			reported[string(code)] = true
		}
	}
	for _, code := range healthWarningSeries() {
		value := 0.0
		if reported[string(code)] {
			value = 1
		}
		h.warns.WithLabelValues(string(code)).Set(value)
	}
}

func (h *selfHealth) stateLabelLocked() string {
	if h.unreachable {
		return tailscaledUnreachable
	}
	return h.state.String()
}

func (h *selfHealth) debugViewLocked() healthView {
	if h.unreachable {
		return healthView{state: tailscaledUnreachable, warnings: []string{}}
	}
	return healthView{state: h.state.String(), warnings: sortedCodes(h.warnings)}
}

func (h *selfHealth) reportOfLocked() impairmentReport {
	text, state, codes := impairmentError(h.unreachable, h.state, sortedCodes(h.warnings))
	return impairmentReport{errText: text, state: state, warnings: codes}
}

// collectorRawImpaired reports whether this raw tailscaled view impairs the
// collector. Effective impairment ends only after collectorSettle.
func collectorRawImpaired(unreachable bool, state ipn.State, warnings []string) bool {
	if unreachable || state != ipn.Running {
		return true
	}
	for _, code := range warnings {
		if impairingWarning(health.WarnableCode(code)) {
			return true
		}
	}
	return false
}

// impairmentError is the fixed-order reason text for an impairing view.
// warnings is the sorted impairing codes, never nil.
func impairmentError(unreachable bool, state ipn.State, warnings []string) (string, string, []string) {
	if unreachable {
		return reasonUnreachable, tailscaledUnreachable, []string{}
	}
	codes := impairingOnly(warnings)
	var parts []string
	if state != ipn.Running {
		parts = append(parts, reasonStatePrefix+state.String())
	}
	for _, code := range codes {
		parts = append(parts, reasonWarnPrefix+code)
	}
	return strings.Join(parts, "; "), state.String(), codes
}

func impairingOnly(warnings []string) []string {
	codes := make([]string, 0, len(warnings))
	for _, code := range warnings {
		if impairingWarning(health.WarnableCode(code)) {
			codes = append(codes, code)
		}
	}
	slices.Sort(codes)
	return codes
}

func impairingWarning(code health.WarnableCode) bool {
	switch code {
	case tsconst.HealthWarnableNetworkStatus,
		tsconst.HealthWarnableNoDERPHome,
		tsconst.HealthWarnableLoginState,
		tsconst.HealthWarnableWantRunningFalse,
		tsconst.HealthWarnableWarmingUp:
		return true
	default:
		return false
	}
}

func healthWarningSeries() []health.WarnableCode {
	return []health.WarnableCode{
		tsconst.HealthWarnableNetworkStatus,
		tsconst.HealthWarnableNoDERPHome,
		tsconst.HealthWarnableLoginState,
		tsconst.HealthWarnableWantRunningFalse,
		tsconst.HealthWarnableWarmingUp,
		tsconst.HealthWarnableNotInMapPoll,
		tsconst.HealthWarnableMapResponseTimeout,
		tsconst.HealthWarnableNoDERPConnection,
	}
}

func tailscaledStateNames() []string {
	var names []string
	for state := ipn.NoState; state <= ipn.Running; state++ {
		names = append(names, state.String())
	}
	return append(names, tailscaledUnreachable)
}

func warnKeys(warnings map[health.WarnableCode]health.UnhealthyState) map[health.WarnableCode]struct{} {
	out := make(map[health.WarnableCode]struct{}, len(warnings))
	for code := range warnings {
		out[code] = struct{}{}
	}
	return out
}

func sortedCodes(set map[health.WarnableCode]struct{}) []string {
	out := make([]string, 0, len(set))
	for code := range set {
		out = append(out, string(code))
	}
	slices.Sort(out)
	return out
}
