# Design

## Context

See `proposal.md` for motivation and scope.

Today the collector pipeline flows:
`prober -> publisher -> classifier -> alerter -> notifier`.

- `classifier` already attaches `pathInfo` (`direct`, `derp`, `peer_relay`,
  endpoint, DERP region, latency) to classified results via `pathFromPing` and
  exports `tailwatch_path{target,kind}`.
- `config_sinks.go` already defines `EventDegraded = "target.degraded"` and
  includes it in `knownEventTypes()`.
- `incidents.go` already treats `EventDegraded` as a non-incident event (does
  not open or close incidents).
- `pagerduty.go` already rejects `EventDegraded` via
  `unsupportedPagerDutyEvent`.
- `slack.go` and `teams.go` already have `case EventDegraded:` stubs that fall
  through to a generic line.

What is missing is:
1. A tracker that observes classified passing results and detects path
   fallback (`direct -> derp/peer_relay`) and latency spikes against a baseline.
2. Opt-in `degrade` configuration in `defaults` and per target.
3. A non-incident emission path into `notifier` that respects silences, routes,
   and `min_severity`.
4. Additive payload fields (`previous_path`, `baseline_latency_ms`) and proper
   Slack/Teams formatting.

## Goals / Non-Goals

**Goals:**

- Keep degradation tracking completely decoupled from `alerter`'s `UNKNOWN / UP /
  DOWN / SUPPRESSED` state machine so `tailwatch_target_state` and incident
  lifecycles cannot be disturbed by path warnings.
- Reuse existing `pathInfo`, `Event.Reason`, `silenceStore`, and `notifier`
  routing/delivery infrastructure with zero new Go dependencies.
- Keep everything in-memory and collector-local (no new disk state files).
- Make the tracker deterministic and testable using an injected `tstime.Clock`
  and table-driven tests.

**Non-Goals:**

- No new active probes (reuse latencies and `pathInfo` from existing checks).
- No `target.undegraded` event type in version 1.
- No persistence of baselines across restarts (5-sample warm-up is fast).
- No standalone silences-like lifecycle or endpoints for degradation state;
  `GET /api/v1/targets` carries read-only active degradation details, and
  `targets.json` / the monitor form accept optional `degrade` overrides.

## Decisions

### 1. Separate `degradeTracker` consumer alongside `alerter`

Create `cmd/tail-watch/degrade.go` with a `degradeTracker` type implementing
the classified result consumer interface (same input `alerter` receives).

- **Why over embedding inside `alert.go`**: `alert.go` is already 900+ lines
  focused on `UP`/`DOWN`/`SUPPRESSED`/escalation/flap transitions guarded by
  one mutex. A separate `degradeTracker` keeps degradation strictly isolated:
  it reads `alerter`'s current state/flapping status (via a small helper
  method `stateOf(name) (State, bool)`) only to suppress warnings during
  outages, and never mutates alert state.
- **Alternative considered**: emitting `target.degraded` as a synthetic
  `Transition` through `alerter`. Rejected because `Transition` carries
  `From`/`To`/`Sequence` semantics tied to `book`, dirty snapshots, and
  reconciliation.

### 2. Two independent reasons per target: `path_relayed` and `latency_spike`

Track state per target (for `path_relayed`) and per `(target, check)` (for
`latency_spike`):

- **`path_relayed`**:
  - Only considers passing results with a non-empty `pathInfo.Kind`.
  - Records `lastDirect` whenever `path.Kind == pathDirect`.
  - Before `lastDirect` is known, relayed paths do not trigger a warning (a
    node that has always used DERP has not degraded from direct).
  - After `lastDirect` is known, consecutive `derp` or `peer_relay` samples
    increment `relayStreak`; on reaching `degrade.threshold`, emit once with
    `reason: "path_relayed"`, `path`, `previous_path: lastDirect`, and
    `since: streakStart`.
  - Returning to `direct` for `recover_threshold` consecutive samples clears
    the degraded flag and gauge `tailwatch_target_degraded{target,reason}` to
    0, re-arming for a future fallback.
- **`latency_spike`**:
  - Only considers passing results with `Latency > 0`.
  - Uses an EMA baseline with smoothing factor `alpha = 0.2` (≈ 9-sample
    effective window): `baseline = alpha*sample + (1-alpha)*baseline`.
  - Warm-up: the first 5 passing samples initialize and update the baseline
    without evaluating spikes (first sample seeds `baseline = sample`).
  - A sample is a spike when `sample > baseline * latency_ratio` AND
    `sample >= latency_floor`.
  - On `degrade.threshold` consecutive spike samples, emit once with
    `reason: "latency_spike"`, `baseline_latency_ms`, `path`, and `since`.
  - Freeze baseline updates while a sample is above the spike threshold (or
    while `latency_spike` is active) so a sustained spike cannot slowly lift the
    baseline and silence itself.
  - Returning below the spike threshold for `recover_threshold` consecutive
    samples clears the degraded flag and gauge to 0.

### 3. Opt-in `degrade` config defaulting to `enabled: false`

Add `degradeConfig` under `defaults:` and per-target `degrade:`:

```yaml
defaults:
  degrade:
    enabled: false
    threshold: 3
    latency_ratio: 3.0
    latency_floor: 50ms
```

- **Why opt-in**: existing operators may already have Slack or webhook sinks
  with `min_severity: warn` and empty `events` (accept all). Defaulting
  `enabled: false` prevents an upgrade from suddenly flooding those channels
  with warnings they never opted into.

### 4. Direct non-incident intake on `notifier`

Add `ObserveDegraded(DegradedNotice)` (or a `Degraded` channel/enqueue method)
on `notifier` that constructs `Event` (`newDegradedEvent`), checks
`silenceStore` for the target, resolves candidate sinks via `routeTable`,
filters via `SinkConfig.accepts` (which naturally enforces `min_severity <=
warn` and `events`), and queues onto matching sink workers without touching
`book.open` or `notification-state.json`.

- **Alternative considered**: sending `target.degraded` through
  `ObserveTransition`. Rejected to avoid conflating stateless warnings with
  stateful incident transitions and reconciliation snapshots.

### 5. Additive version 1 payload fields

Add two optional pointer fields to `Event` in `event.go`:

- `PreviousPath *EventPath` (`json:"previous_path,omitempty"`)
- `BaselineLatencyMS *int64` (`json:"baseline_latency_ms,omitempty"`)

Reuse existing `Reason` (`"path_relayed"` or `"latency_spike"`), `Path`,
`Check`, `Since`, `Target`, and omit `Layer`.

### 6. Spec and `CONTEXT.md` boundary notes

- **Contradicts existing spec**: `openspec/specs/notification-events/spec.md`
  previously stated that `target.degraded` "SHALL NOT be emitted in phase 1".
  This change intentionally updates that requirement in the
  `notification-events` delta spec now that phase 2 path warnings are being
  enabled.
- **`CONTEXT.md` boundary check ("Not an NMS: up or down only")**: this
  change does not add interface counters, bandwidth graphs, SNMP polling, or
  extra probing traffic. It derives a lightweight degradation warning strictly
  from reachability probes tail-watch already runs, and never alters `UP`/`DOWN`
  alert states.

## Risks / Trade-offs

- **Noisy DERP transitions on mobile or NAT-churning peers** → Mitigated by
  `degrade.enabled: false` default, `degrade.threshold` consecutive samples
  (default 3), and per-episode deduplication until `recover_threshold` clean
  samples.
- **Short restart warm-up drops baseline** → Baselines are in-memory only; 5
  samples at default 30s interval is ~2.5 minutes, which is acceptable and
  avoids persisting volatile latency stats to disk.
- **Latency spike when a check's normal RTT shifts permanently** → Because
  baseline updates freeze during a spike, an operator moving a target to a
  farther region will see one `latency_spike` warning (or restart/re-baseline).
  This is preferable to silently masking real regressions.
- **Queue saturation on slow sinks** → Same bounded non-blocking enqueue rule
  as `ObserveTransition`; `tailwatch_degraded_events_total` and logs still
  record the event.
