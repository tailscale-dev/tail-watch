# Proposal

## Why

A target can still pass its reachability checks while its path quietly worsens: a
Tailscale tunnel falls back from direct UDP to DERP or a peer relay, or probe
latency jumps well above its normal baseline. Operators only hear about the
problem once checks time out and the target pages `DOWN`, which misses the
earlier warning signal.

`target.degraded` is already reserved in the version 1 event payload contract,
`config_sinks.go`, `incidents.go`, `slack.go`, `teams.go`, and `pagerduty.go`.
Enabling it lets operators receive non-paging `warn` notifications when a path
degrades or latency spikes without altering up/down alert states or paging
on-call.

## What Changes

- Add a `path-degradation` tracker (`cmd/tail-watch/degrade.go`) that consumes
  classified check results and tracks per-target path state (`direct`, `derp`,
  `peer_relay`) and an exponential moving average (EMA) latency baseline per
  `(target, check)` pair.
- Emit `target.degraded` with `severity: warn` when:
  - **Path relay fallback (`reason: path_relayed`)**: a target whose established
    path was `direct` observes `degrade.threshold` consecutive relayed samples
    (`derp` or `peer_relay`).
  - **Latency baseline spike (`reason: latency_spike`)**: after a warm-up window
    of successful samples, latency exceeds `degrade.latency_ratio` times the
    baseline and is at least `degrade.latency_floor` for `degrade.threshold`
    consecutive samples.
- Add opt-in configuration under `defaults.degrade` and per-target `degrade`
  (`enabled`, `threshold`, `latency_ratio`, `latency_floor`), defaulting to
  `enabled: false` so existing deployments see no unexpected warnings on
  upgrade.
- Never page or alter alert state: `target.degraded` always carries
  `severity: warn`, leaves `tailwatch_target_state` unchanged, opens no
  incident, closes no incident, is rejected by PagerDuty sinks (existing
  behavior), and is withheld while a target is `DOWN`, `SUPPRESSED`, flapping,
  or silenced.
- Re-arm each degradation reason independently only after the target records
  `recover_threshold` consecutive clean samples (back to `direct` for
  `path_relayed`, back within the latency threshold for `latency_spike`).
- Extend the version 1 `Event` payload additively with optional
  `baseline_latency_ms` and `previous_path`, and reuse existing `reason`,
  `path`, `check`, `since`, and `target` fields. Keep `layer` omitted.
- Format `target.degraded` cleanly in Slack and Teams sinks instead of falling
  through to the generic stub line.
- Surface active degradation warnings on `GET /api/v1/targets` and in the
  monitor UI list (amber `Degraded` badge and detail line while keeping the
  alert state `UP`), and add optional `degrade` override fields to `targets.json`
  and the monitor create/edit form.
- Export Prometheus metrics:
  - `tailwatch_target_degraded{target,reason}` (gauge, 1 while degraded, 0 otherwise)
  - `tailwatch_target_latency_baseline_seconds{target,check}` (gauge)
  - `tailwatch_degraded_events_total{target,reason}` (counter)

This delivers the ROADMAP.md near-term item "Emit `target.degraded`: path
warnings (direct to DERP or relay) with latency baselines, without paging".

Non-goals:

- Making tail-watch an NMS: no packet-loss histograms, interface counters,
  jitter graphs, or continuous SLA reporting.
- Changing `target.down` / `target.recovered` / `UP` / `DOWN` / `SUPPRESSED`
  state transitions or adding a `DEGRADED` alert state.
- Emitting a separate `target.undegraded` event type (recovery of the path or
  latency simply re-arms the tracker and clears the gauge).
- Sharing latency baselines or degradation state across collectors, or
  persisting baselines across restarts.
- Paging on `target.degraded` or sending it to PagerDuty.
- Related ROADMAP.md items this change does not deliver: `tsnetEnv` collector,
  HA subnet router redundancy visibility, Tailscale Services and Exit Node
  awareness, and interactive layered diagnostics (`tail-watch diagnose`).

## Capabilities

### New Capabilities

- `path-degradation`: per-target direct-to-DERP/relay detection, per-check EMA
  latency baselines, opt-in configuration, suppression during outages/silences,
  re-arming, and degradation metrics.

### Modified Capabilities

- `notification-events`: update "Event types" and "Events that are not emitted"
  so `target.degraded` is an emitted `warn` event (no longer reserved/unemitted),
  add its trigger and payload field requirements (`baseline_latency_ms`,
  `previous_path`, `reason`), and document that `layer` remains omitted.
- `collector-config`: add optional `degrade` configuration keys under
  `defaults` and per target, with validation rules.
- `monitor-ui`: show active degradation warnings on monitor rows without
  changing alert state, and support optional `degrade` overrides in the monitor
  form.

## Impact

- Code:
  - New `cmd/tail-watch/degrade.go` and `cmd/tail-watch/degrade_test.go`.
  - Modified `cmd/tail-watch/config.go` (`degrade` config on `Defaults`/`Target`
    and validation) and `config_test.go`.
  - Modified `cmd/tail-watch/event.go` (additive `baseline_latency_ms`,
    `previous_path`, `newDegradedEvent`, reason constants) and `event_test.go`.
  - Modified `cmd/tail-watch/notify.go` (degradation event intake/routing path
    respecting silences without touching `book`/incidents) and `slack.go`,
    `teams.go` (warning formatting).
  - Modified `cmd/tail-watch/main.go` (wire degradation tracker between
    classifier output and notifier, register metrics, skip under `--once`).
  - Modified `cmd/tail-watch/dynamic.go`, `cmd/tail-watch/monitor_api.go`,
    `cmd/tail-watch/ui/index.html`, `cmd/tail-watch/ui/app.js`, and
    `cmd/tail-watch/ui/style.css` (optional `degrade` override on dynamic
    targets, `degraded` field on `GET /api/v1/targets`, badge/detail line in the
    monitor list, and collapsible "Degradation warnings" section in the form).
- Dependencies: none.
- State / API: no new persisted files and no changes to `notification-state.json`.
  `targets.json` and `GET /api/v1/targets` gain optional `degrade` and
  `degraded` fields.
- Docs: update `docs/reference/config.md`, `docs/reference/metrics.md`,
  `docs/reference/payload.md`, `docs/reference/cli.md`, and `CHANGELOG.md`
  during implementation.
- Root README.md: no change required (no new check kind, sink type, failure
  layer, alert `State`, or deployment mode; `TestREADMEAgrees` is unaffected).
