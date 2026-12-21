# path-degradation Specification

## Purpose

Detects path regressions (direct to DERP or peer relay) and sustained latency
spikes against a per-check baseline, emitting non-paging `target.degraded`
warnings without altering target alert states or incidents.

## ADDED Requirements

### Requirement: Opt-in degradation tracking

Degradation tracking SHALL be disabled by default and enabled when a target
resolves `degrade.enabled: true` from `defaults.degrade` or its own `degrade`
block. Disabled targets SHALL emit no `target.degraded` events and record no
degraded state.

#### Scenario: Disabled by default

- **WHEN** a config omits `degrade` settings and a target moves from `direct`
  to `derp`
- **THEN** no `target.degraded` event is emitted and
  `tailwatch_target_degraded` is not set to 1

#### Scenario: Target override enables tracking

- **WHEN** `defaults.degrade.enabled` is `false` and target `nyc-nas` sets
  `degrade.enabled: true`
- **THEN** degradation tracking runs for `nyc-nas` only

### Requirement: Path relay fallback detection

For an enabled target that has observed at least one `direct` path sample,
`degrade.threshold` consecutive passing samples carrying path kind `derp` or
`peer_relay` SHALL emit one `target.degraded` event with `reason`
`path_relayed`, `path` set to the relayed path, and `previous_path` set to the
last `direct` path.

#### Scenario: Direct to DERP triggers degraded warning

- **WHEN** `nyc-router` has established a `direct` path and then reports `derp`
  in region `nyc` for 3 consecutive samples with `degrade.threshold: 3`
- **THEN** tail-watch emits one `target.degraded` event with
  `"reason": "path_relayed"`, `"path": {"kind": "derp", "derp_region": "nyc", ...}`
  and `"previous_path": {"kind": "direct", ...}`

#### Scenario: Direct to peer relay triggers degraded warning

- **WHEN** `nyc-router` has established a `direct` path and then reports
  `peer_relay` for `degrade.threshold` consecutive samples
- **THEN** tail-watch emits one `target.degraded` event with
  `"reason": "path_relayed"` and `"path.kind": "peer_relay"`

#### Scenario: Starting on DERP does not warn

- **WHEN** a target has never observed a `direct` path since startup and
  reports `derp` continuously
- **THEN** no `target.degraded` event with `reason` `path_relayed` is emitted

### Requirement: Per-check latency baseline

For each `(target, check)` pair of an enabled target, the tracker SHALL keep an
exponential moving average (EMA) baseline computed from passing probe latencies
with a warm-up of 5 samples before evaluating spikes. While a `latency_spike`
condition is active, offending samples SHALL NOT pull the baseline upward.

#### Scenario: Warm-up suppresses early spikes

- **WHEN** a new check receives fewer than 5 passing samples and sample 4 is 10x
  higher than sample 1
- **THEN** no `latency_spike` event is emitted

#### Scenario: Baseline published as metric

- **WHEN** a check completes its warm-up with baseline latency 12ms
- **THEN** `tailwatch_target_latency_baseline_seconds{target,check}` is 0.012

### Requirement: Latency spike detection

After warm-up, `degrade.threshold` consecutive passing samples whose latency is
both strictly greater than `baseline * degrade.latency_ratio` and at least
`degrade.latency_floor` SHALL emit one `target.degraded` event with `reason`
`latency_spike`, `baseline_latency_ms` set to the current baseline in
milliseconds, and `path` carrying the latest latency.

#### Scenario: Sustained latency spike emits warning

- **WHEN** a check has a 20ms baseline, `degrade.latency_ratio: 3`,
  `degrade.latency_floor: 50ms`, and `degrade.threshold: 3`, and records 90ms
  for 3 consecutive samples
- **THEN** one `target.degraded` event is emitted with
  `"reason": "latency_spike"` and `"baseline_latency_ms": 20`

#### Scenario: Below latency floor does not warn

- **WHEN** a check has a 2ms baseline, `degrade.latency_ratio: 3`, and
  `degrade.latency_floor: 50ms`, and records 12ms for 3 consecutive samples
- **THEN** no `latency_spike` event is emitted

### Requirement: Re-arming without duplicate warnings

Each degradation reason (`path_relayed`, `latency_spike`) SHALL emit once per
degraded episode and SHALL NOT re-emit on subsequent degraded samples. A reason
SHALL clear and re-arm after `recover_threshold` consecutive clean samples for
that reason. No `target.undegraded` event SHALL be emitted.

#### Scenario: Repeated DERP samples emit once

- **WHEN** `nyc-router` emits `target.degraded` for `path_relayed` and remains
  on DERP for 10 more samples
- **THEN** no second `target.degraded` event is emitted

#### Scenario: Return to direct re-arms path warning

- **WHEN** `nyc-router` is degraded with `path_relayed`, returns to `direct`
  for `recover_threshold` consecutive samples, and later falls back to `derp`
  for `degrade.threshold` consecutive samples
- **THEN** `tailwatch_target_degraded{target="nyc-router",reason="path_relayed"}`
  clears to 0 on recovery and a second `target.degraded` is emitted on the new
  fallback

### Requirement: Outage and silence suppression

Degradation tracking SHALL NOT emit `target.degraded` while a target's alert
state is `DOWN`, `SUPPRESSED`, or flapping, and SHALL withhold emission when
the target has an active maintenance silence. Entering `DOWN` or `SUPPRESSED`
SHALL reset pending degradation streaks without wiping the established direct
path or baseline.

#### Scenario: Down target does not emit degraded

- **WHEN** a target is in state `DOWN` or `SUPPRESSED`
- **THEN** no `target.degraded` event is emitted for it

#### Scenario: Silenced target withholds degraded warning

- **WHEN** a target has an active maintenance silence and crosses
  `degrade.threshold` on a relayed path
- **THEN** no `target.degraded` event is delivered to sinks while silenced

### Requirement: No paging or alert state change

A `target.degraded` event SHALL never change `tailwatch_target_state`, open or
close an incident, or trigger a page. PagerDuty sinks SHALL reject
`target.degraded` as unsupported.

#### Scenario: Target stays UP while degraded

- **WHEN** `nyc-router` is `UP` and emits `target.degraded`
- **THEN** `tailwatch_target_state{target="nyc-router"}` remains 1 and no
  incident is opened

### Requirement: Degradation metrics

The collector SHALL expose `tailwatch_target_degraded{target,reason}` (gauge, 1
while degraded and 0 otherwise),
`tailwatch_target_latency_baseline_seconds{target,check}` (gauge), and
`tailwatch_degraded_events_total{target,reason}` (counter).

#### Scenario: Metrics reflect degraded episode

- **WHEN** `nyc-router` emits one `target.degraded` with `reason` `path_relayed`
- **THEN** `tailwatch_target_degraded{target="nyc-router",reason="path_relayed"}`
  is 1 and `tailwatch_degraded_events_total{target="nyc-router",reason="path_relayed"}`
  increments by 1
