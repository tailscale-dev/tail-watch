package main

import (
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"tailscale.com/tstime"
)

const (
	degradeWarmupSamples = 5
	degradeEMAAlpha      = 0.2
	labelReason          = "reason"
)

type degradedConsumer interface {
	ObserveDegraded(DegradedNotice)
}

type degradeTrackerConfig struct {
	Clock      tstime.Clock
	Log        *slog.Logger
	Defaults   degradeConfig
	PerTarget  map[string]degradeConfig
	StateOf    func(name string) (State, bool)
	GenOf      func(name string) (uint64, bool)
	Sink       degradedConsumer
	Registerer prometheus.Registerer
}

type degradePathState struct {
	lastDirect  pathInfo
	hasDirect   bool
	lastRelay   pathInfo
	lastCheck   string
	relayStreak int
	relaySince  time.Time
	cleanStreak int
	degraded    bool
}

type degradeLatencyState struct {
	samples     int
	baseline    time.Duration
	lastLatency time.Duration
	spikeStreak int
	spikeSince  time.Time
	cleanStreak int
	degraded    bool
}

type degradeTargetState struct {
	target Target
	path   degradePathState
	checks map[string]*degradeLatencyState
}

// degradeTracker consumes classified check results and emits non-paging
// target.degraded warnings for direct-to-relay fallback and latency spikes.
type degradeTracker struct {
	clock     tstime.Clock
	log       *slog.Logger
	defaults  degradeConfig
	perTarget map[string]degradeConfig
	stateOf   func(name string) (State, bool)
	genOf     func(name string) (uint64, bool)
	sink      degradedConsumer

	degradedGauge *prometheus.GaugeVec
	baselineGauge *prometheus.GaugeVec
	eventsTotal   *prometheus.CounterVec

	mu      sync.Mutex
	targets map[string]*degradeTargetState
}

func newDegradeTracker(cfg degradeTrackerConfig) *degradeTracker {
	if cfg.Clock == nil {
		cfg.Clock = tstime.StdClock{}
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	perTarget := make(map[string]degradeConfig, len(cfg.PerTarget))
	maps.Copy(perTarget, cfg.PerTarget)
	d := &degradeTracker{
		clock:         cfg.Clock,
		log:           cfg.Log,
		defaults:      cfg.Defaults,
		perTarget:     perTarget,
		stateOf:       cfg.StateOf,
		genOf:         cfg.GenOf,
		sink:          cfg.Sink,
		degradedGauge: nil,
		baselineGauge: nil,
		eventsTotal:   nil,
		mu:            sync.Mutex{},
		targets:       map[string]*degradeTargetState{},
	}
	if cfg.Registerer != nil {
		d.degradedGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: metricNamespace,
			Name:      "target_degraded",
			Help:      "Whether a target currently has an active degradation condition (1=degraded, 0=clear).",
		}, []string{labelTarget, labelReason})
		d.baselineGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: metricNamespace,
			Name:      "target_latency_baseline_seconds",
			Help:      "Exponential moving average latency baseline for a target check in seconds.",
		}, []string{labelTarget, "check"})
		d.eventsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricNamespace,
			Name:      "degraded_events_total",
			Help:      "Total number of target.degraded warnings emitted.",
		}, []string{labelTarget, labelReason})
		cfg.Registerer.MustRegister(d.degradedGauge, d.baselineGauge, d.eventsTotal)
	}
	return d
}

// ObserveClassified implements classifiedConsumer.
func (d *degradeTracker) ObserveClassified(res Classified) {
	if d == nil || res.Target == nil {
		return
	}
	if d.staleResult(res) {
		return
	}

	now := d.clock.Now()
	suppressed := d.isSuppressed(res.Target.Name)

	var notices []DegradedNotice
	d.mu.Lock()
	cfg := d.configForLocked(res.Target.Name)
	if !cfg.Enabled {
		d.mu.Unlock()
		return
	}
	ts := d.targetStateLocked(res.Target.Name)
	ts.target = copyTarget(res.Target)
	if suppressed {
		d.resetStreaksLocked(ts)
		d.mu.Unlock()
		return
	}
	if res.Err != nil {
		d.resetCheckFailureLocked(ts, res)
		d.mu.Unlock()
		return
	}
	if n := d.observePathLocked(ts, res, cfg, now); n != nil {
		notices = append(notices, *n)
	}
	if n := d.observeLatencyLocked(ts, res, cfg, now); n != nil {
		notices = append(notices, *n)
	}
	d.mu.Unlock()

	for _, n := range notices {
		d.log.Warn(
			"target degraded",
			"target", n.Target.Name,
			"check", n.Check,
			"reason", n.Reason,
			"path_kind", n.Path.Kind,
			"derp_region", n.Path.DERP,
			"baseline_ms", n.BaselineLatency.Milliseconds(),
		)
		if d.sink != nil {
			d.sink.ObserveDegraded(n)
		}
	}
}

func (d *degradeTracker) staleResult(res Classified) bool {
	if d.genOf == nil {
		return false
	}
	curGen, exists := d.genOf(res.Target.Name)
	if !exists {
		return true
	}
	return res.Generation != 0 && res.Generation != curGen
}

func (d *degradeTracker) configFor(name string) degradeConfig {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.configForLocked(name)
}

func (d *degradeTracker) configForLocked(name string) degradeConfig {
	if cfg, ok := d.perTarget[name]; ok {
		return cfg
	}
	return d.defaults
}

func (d *degradeTracker) isSuppressed(name string) bool {
	if d.stateOf == nil {
		return false
	}
	st, flapping := d.stateOf(name)
	return flapping || st == StateDown || st == StateSuppressed
}

func (d *degradeTracker) targetStateLocked(name string) *degradeTargetState {
	ts := d.targets[name]
	if ts == nil {
		ts = &degradeTargetState{
			target: copyTarget(nil),
			path: degradePathState{
				lastDirect:  pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: 0},
				hasDirect:   false,
				lastRelay:   pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: 0},
				lastCheck:   "",
				relayStreak: 0,
				relaySince:  time.Time{},
				cleanStreak: 0,
				degraded:    false,
			},
			checks: map[string]*degradeLatencyState{},
		}
		d.targets[name] = ts
	}
	return ts
}

func (d *degradeTracker) resetStreaksLocked(ts *degradeTargetState) {
	ts.path.relayStreak = 0
	ts.path.relaySince = time.Time{}
	ts.path.cleanStreak = 0
	for _, cs := range ts.checks {
		cs.spikeStreak = 0
		cs.spikeSince = time.Time{}
		cs.cleanStreak = 0
	}
}

func (d *degradeTracker) resetCheckFailureLocked(ts *degradeTargetState, res Classified) {
	if res.Kind == checkTSPing {
		ts.path.relayStreak = 0
		ts.path.relaySince = time.Time{}
		ts.path.cleanStreak = 0
	}
	if cs := ts.checks[res.Check]; cs != nil {
		cs.spikeStreak = 0
		cs.spikeSince = time.Time{}
		cs.cleanStreak = 0
	}
}

func (d *degradeTracker) anyLatencyDegradedLocked(ts *degradeTargetState) bool {
	for _, cs := range ts.checks {
		if cs.degraded {
			return true
		}
	}
	return false
}

func (d *degradeTracker) observePathLocked(
	ts *degradeTargetState, res Classified, cfg degradeConfig, now time.Time,
) *DegradedNotice {
	p := res.Path
	if p.Kind == "" {
		return nil
	}
	ps := &ts.path
	if p.Kind == pathDirect {
		ps.lastDirect = p
		ps.hasDirect = true
		ps.relayStreak = 0
		ps.relaySince = time.Time{}
		if ps.degraded {
			ps.cleanStreak++
			if ps.cleanStreak >= recoverThresholdOf(res.Target) {
				ps.degraded = false
				ps.cleanStreak = 0
				d.setDegradedGauge(res.Target.Name, reasonPathRelayed, 0)
			}
		}
		return nil
	}
	if p.Kind != pathDERP && p.Kind != pathRelay {
		return nil
	}
	ps.cleanStreak = 0
	if !ps.hasDirect {
		return nil
	}
	ps.lastRelay = p
	ps.lastCheck = res.Check
	if ps.degraded {
		return nil
	}
	if ps.relayStreak == 0 {
		ps.relaySince = now
	}
	ps.relayStreak++
	if ps.relayStreak < cfg.Threshold {
		return nil
	}
	ps.degraded = true
	d.setDegradedGauge(res.Target.Name, reasonPathRelayed, 1)
	return &DegradedNotice{
		Target:          *res.Target,
		Check:           res.Check,
		Reason:          reasonPathRelayed,
		Since:           ps.relaySince,
		At:              now,
		Path:            p,
		PreviousPath:    ps.lastDirect,
		BaselineLatency: 0,
	}
}

func (d *degradeTracker) observeLatencyLocked(
	ts *degradeTargetState, res Classified, cfg degradeConfig, now time.Time,
) *DegradedNotice {
	if res.Latency <= 0 {
		return nil
	}
	cs := ts.checks[res.Check]
	if cs == nil {
		cs = &degradeLatencyState{
			samples:     0,
			baseline:    0,
			lastLatency: 0,
			spikeStreak: 0,
			spikeSince:  time.Time{},
			cleanStreak: 0,
			degraded:    false,
		}
		ts.checks[res.Check] = cs
	}
	sample := res.Latency
	if cs.samples == 0 {
		cs.baseline = sample
		cs.samples = 1
		d.setBaselineGauge(res.Target.Name, res.Check, cs.baseline)
		return nil
	}
	if cs.samples < degradeWarmupSamples {
		cs.baseline = updateEMA(cs.baseline, sample)
		cs.samples++
		d.setBaselineGauge(res.Target.Name, res.Check, cs.baseline)
		return nil
	}

	limit := time.Duration(float64(cs.baseline) * cfg.LatencyRatio)
	isSpike := sample > limit && sample >= cfg.LatencyFloor
	if !isSpike {
		d.observeLatencyCleanLocked(ts, cs, res.Target, res.Check, sample)
		return nil
	}

	// Freeze baseline updates during spikes so sustained latency regressions
	// do not pull the baseline upward and hide themselves.
	cs.lastLatency = sample
	cs.cleanStreak = 0
	if cs.degraded {
		return nil
	}
	if cs.spikeStreak == 0 {
		cs.spikeSince = now
	}
	cs.spikeStreak++
	if cs.spikeStreak < cfg.Threshold {
		return nil
	}
	cs.degraded = true
	d.setDegradedGauge(res.Target.Name, reasonLatencySpike, 1)
	p := res.Path
	if p.Latency == 0 {
		p.Latency = sample
	}
	return &DegradedNotice{
		Target:          *res.Target,
		Check:           res.Check,
		Reason:          reasonLatencySpike,
		Since:           cs.spikeSince,
		At:              now,
		Path:            p,
		PreviousPath:    pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: 0},
		BaselineLatency: cs.baseline,
	}
}

func (d *degradeTracker) observeLatencyCleanLocked(
	ts *degradeTargetState, cs *degradeLatencyState, target *Target, check string, sample time.Duration,
) {
	cs.baseline = updateEMA(cs.baseline, sample)
	d.setBaselineGauge(target.Name, check, cs.baseline)
	cs.spikeStreak = 0
	cs.spikeSince = time.Time{}
	if !cs.degraded {
		return
	}
	cs.cleanStreak++
	if cs.cleanStreak < recoverThresholdOf(target) {
		return
	}
	cs.degraded = false
	cs.cleanStreak = 0
	if !d.anyLatencyDegradedLocked(ts) {
		d.setDegradedGauge(target.Name, reasonLatencySpike, 0)
	}
}

func updateEMA(baseline, sample time.Duration) time.Duration {
	return time.Duration(degradeEMAAlpha*float64(sample) + (1-degradeEMAAlpha)*float64(baseline))
}

func recoverThresholdOf(t *Target) int {
	if t != nil && t.RecoverThreshold > 0 {
		return t.RecoverThreshold
	}
	return defaultRecover
}

func (d *degradeTracker) setDegradedGauge(target, reason string, v float64) {
	if d.degradedGauge != nil {
		d.degradedGauge.WithLabelValues(target, reason).Set(v)
	}
}

func (d *degradeTracker) setBaselineGauge(target, check string, v time.Duration) {
	if d.baselineGauge != nil {
		d.baselineGauge.WithLabelValues(target, check).Set(v.Seconds())
	}
}

func (d *degradeTracker) recordEventQueued(target, reason string) {
	if d == nil {
		return
	}
	d.incEventsTotal(target, reason)
}

func (d *degradeTracker) incEventsTotal(target, reason string) {
	if d.eventsTotal != nil {
		d.eventsTotal.WithLabelValues(target, reason).Inc()
	}
}

// activeNotices returns active degradation notices for name so silence release
// can replay any still-active condition once the silence ends.
func (d *degradeTracker) activeNotices(name string) []DegradedNotice {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ts := d.targets[name]
	if ts == nil {
		return nil
	}
	var out []DegradedNotice
	if ts.path.degraded {
		out = append(out, DegradedNotice{
			Target:          copyTarget(&ts.target),
			Check:           ts.path.lastCheck,
			Reason:          reasonPathRelayed,
			Since:           ts.path.relaySince,
			At:              d.clock.Now(),
			Path:            ts.path.lastRelay,
			PreviousPath:    ts.path.lastDirect,
			BaselineLatency: 0,
		})
	}
	for check, cs := range ts.checks {
		if !cs.degraded {
			continue
		}
		out = append(out, DegradedNotice{
			Target:          copyTarget(&ts.target),
			Check:           check,
			Reason:          reasonLatencySpike,
			Since:           cs.spikeSince,
			At:              d.clock.Now(),
			Path:            pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: cs.lastLatency},
			PreviousPath:    pathInfo{Kind: "", Endpoint: "", DERP: "", Latency: 0},
			BaselineLatency: cs.baseline,
		})
	}
	return out
}

// degradedView is the read-only monitor API view of one active degradation.
type degradedView struct {
	Reason       string `json:"reason"`
	Check        string `json:"check"`
	Since        string `json:"since,omitempty"`
	PathKind     string `json:"path_kind,omitempty"`
	DERPRegion   string `json:"derp_region,omitempty"`
	LatencyMS    *int64 `json:"latency_ms,omitempty"`
	PreviousKind string `json:"previous_kind,omitempty"`
	BaselineMS   *int64 `json:"baseline_ms,omitempty"`
}

// activeOf returns the currently active degradation conditions for name.
func (d *degradeTracker) activeOf(name string) []degradedView {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ts := d.targets[name]
	if ts == nil {
		return nil
	}
	var out []degradedView
	if ts.path.degraded {
		v := degradedView{
			Reason:       reasonPathRelayed,
			Check:        ts.path.lastCheck,
			Since:        "",
			PathKind:     ts.path.lastRelay.Kind,
			DERPRegion:   ts.path.lastRelay.DERP,
			LatencyMS:    nil,
			PreviousKind: "",
			BaselineMS:   nil,
		}
		if ts.path.lastRelay.Latency > 0 {
			ms := ts.path.lastRelay.Latency.Milliseconds()
			v.LatencyMS = &ms
		}
		if !ts.path.relaySince.IsZero() {
			v.Since = ts.path.relaySince.UTC().Format(time.RFC3339)
		}
		if ts.path.hasDirect {
			v.PreviousKind = ts.path.lastDirect.Kind
		}
		out = append(out, v)
	}
	for check, cs := range ts.checks {
		if !cs.degraded {
			continue
		}
		bms := cs.baseline.Milliseconds()
		var lms *int64
		if cs.lastLatency > 0 {
			ms := cs.lastLatency.Milliseconds()
			lms = &ms
		}
		v := degradedView{
			Reason:       reasonLatencySpike,
			Check:        check,
			Since:        "",
			PathKind:     "",
			DERPRegion:   "",
			LatencyMS:    lms,
			PreviousKind: "",
			BaselineMS:   &bms,
		}
		if !cs.spikeSince.IsZero() {
			v.Since = cs.spikeSince.UTC().Format(time.RFC3339)
		}
		out = append(out, v)
	}
	return out
}

// setTargetConfig updates the resolved degradation config for name. Disabling
// tracking clears any recorded state and gauges so re-enabling starts clean.
func (d *degradeTracker) setTargetConfig(name string, cfg degradeConfig) {
	if d == nil || name == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.perTarget == nil {
		d.perTarget = map[string]degradeConfig{}
	}
	d.perTarget[name] = cfg
	if !cfg.Enabled {
		delete(d.targets, name)
		d.deleteTargetStateMetricsLocked(name)
	}
}

// updateTarget atomically replaces name's degradation config and prunes any
// latency state for checks no longer on the target. Active episodes,
// baselines, and event counters for kept checks are preserved.
func (d *degradeTracker) updateTarget(name string, cfg degradeConfig, checks []check) {
	if d == nil || name == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.perTarget == nil {
		d.perTarget = map[string]degradeConfig{}
	}
	d.perTarget[name] = cfg
	if !cfg.Enabled {
		delete(d.targets, name)
		d.deleteTargetStateMetricsLocked(name)
		return
	}
	ts := d.targets[name]
	if ts == nil {
		return
	}
	keep := make(map[string]bool, len(checks))
	for _, c := range checks {
		keep[c.String()] = true
	}
	hadLatency := d.anyLatencyDegradedLocked(ts)
	for checkName := range ts.checks {
		if keep[checkName] {
			continue
		}
		delete(ts.checks, checkName)
		if d.baselineGauge != nil {
			d.baselineGauge.DeleteLabelValues(name, checkName)
		}
	}
	if hadLatency && !d.anyLatencyDegradedLocked(ts) {
		d.setDegradedGauge(name, reasonLatencySpike, 0)
	}
}

// removeTarget drops degradation state and deletes every metric series for
// name on all three vectors.
func (d *degradeTracker) removeTarget(name string) {
	if d == nil || name == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.perTarget, name)
	delete(d.targets, name)
	d.deleteTargetStateMetricsLocked(name)
	if d.eventsTotal != nil {
		d.eventsTotal.DeletePartialMatch(prometheus.Labels{labelTarget: name})
	}
}

func (d *degradeTracker) deleteTargetStateMetricsLocked(name string) {
	match := prometheus.Labels{labelTarget: name}
	if d.degradedGauge != nil {
		d.degradedGauge.DeletePartialMatch(match)
	}
	if d.baselineGauge != nil {
		d.baselineGauge.DeletePartialMatch(match)
	}
}
