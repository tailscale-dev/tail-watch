# Design

## Context

tail-watch runs beside the tailscaled it probes through. When that tailscaled is not
working, every `network: tailnet` check fails at once: the tunnel layer is gone, disco
pings through the LocalAPI fail, and the classifier labels each failure `tunnel`,
`control` or `unrouted` from a view that is itself stale. Each target then pages on its
own.

What the collector reads from tailscaled today:

- `presence.go` watches the IPN bus with `NotifyInitialStatus|NotifyPeerPatches`. It
  reads `Notify.State` only in `apply` and `watchOnce`: a state other than `Running`
  marks the view unseeded and ends the watch, which reconnects with backoff capped at
  30 seconds. It never reads `Notify.Health`. It does not ask for `NotifyInitialState`,
  so the first message after a reconnect carries no `State`, and `seedLocked` marks the
  view seeded even when `InitialStatus.BackendState` is not `Running`. Presence's
  `seeded` flag is therefore not a health signal, and its watch loop cannot see a
  recovery sooner than its next reconnect.
- `main.go` `preflight` reads `Status().BackendState` once, at startup, and refuses to
  start unless it is `Running`.
- Nothing reads `Status().Health` or `Notify.Health`.

In `tailscale.com v1.106.4`, tailscaled sends every watcher a `Notify{State}` on each
backend state change and a `Notify{Health}` carrying the full current `health.State`
on each health change. `notifyForSessionLocked` strips only peer fields for a watcher
without peer bits. `NotifyInitialHealthState` is not one of the bits that produce an
initial message on its own, so it must be paired with `NotifyInitialState`. tailscaled
already debounces warnings: each `Warnable` has a `TimeToVisible` (5 s for
`network-status`, 10 s for `no-derp-home`, 8 minutes for `not-in-map-poll`), and for 5
seconds after `WantRunning` turns on, `warming-up` hides every other warning.

## Goals / Non-Goals

**Goals:**

- One collector-level signal instead of one page per target when the collector's own
  tailscaled is the fault.
- Never drop state silently: targets the collector cannot judge are visibly
  `SUPPRESSED`, are re-evaluated when the collector recovers, and page then if they are
  really down.
- Never suppress without saying so: an event, a log line and a level metric.

**Non-Goals:**

- Changing presence, the classifier's layer decisions, or the parent graph.
- Acting on tailscaled (CONTEXT.md: no acting on failures).

## Decisions

### D1. A separate self-only bus watch, not an extension of presence

`selfhealth.go` holds a `selfHealth` type with its own `WatchIPNBus` subscription,
mask `NotifyInitialState|NotifyInitialHealthState` and no peer bits, so it costs
tailscaled no peer serialization. It follows `Notify.State` and `Notify.Health` for as
long as the bus stays up, whatever the state. A bus error marks it unreachable and it
reconnects with `util/backoff` capped at 30 seconds, like presence (the cap applies before
its 0.5x to 1.5x jitter, so one wait can reach 45 seconds); the initial message
of the new session re-seeds state and health.

Presence is left alone. Its reconnect-on-not-`Running` contract is load-bearing for its
reseed and generation logic, and folding health into it would couple target lookups to
self-health and delay recovery detection by up to one backoff period.

### D2. Which conditions impair the collector

The collector is impaired while at least one of these holds:

| Condition | Why it counts |
| --------- | ------------- |
| Bus unreachable (watch failed or dropped) | tailscaled is down, restarting, or its LocalAPI is gone; nothing it reports can be trusted |
| Backend state not `Running` (`NoState`, `InUseOtherUser`, `NeedsLogin`, `NeedsMachineAuth`, `Stopped`, `Starting`) | the tunnel is down or not yet authorized |
| `network-status` | tailscaled sees no usable network (`ImpactsConnectivity`) |
| `no-derp-home` | no DERP region is reachable at all, so the node is cut off from every peer it cannot reach directly (`ImpactsConnectivity`) |
| `login-state`, `wantrunning-false` | logged out or turned off; redundant with the state but harmless |
| `warming-up` | for 5 s after start, tailscaled hides every other warning, so health cannot be judged |

Watched but not impairing (reported in the warning metric only):

- `not-in-map-poll`, `mapresponse-timeout`: control is unreachable, but established
  WireGuard sessions keep working and data-plane checks still answer truthfully.
  Suppressing on them would hide real outages for the length of a control outage.
- `no-derp-connection`: the home DERP region is unreachable while others may be; direct
  paths keep working and tailscaled rehomes. A partial impairment is not a reason to
  stop judging every target.

Ignored: update and unstable-version warnings, `ip-forwarding-off` (affects routing for
others, not this node's probes), `derp-region-error`, `derp-timed-out`, and every
`control-health.*` code (unbounded, control-authored text). Codes are taken from
`tailscale.com/tsconst`, not retyped.

### D3. The gate sits in the alerter, not in a new failure layer

The roadmap item says "a classifier input". Layers describe one failing result; the
problem here is per target state across all targets at once, and must also pull `UP`
targets that have not failed yet. A `collector` layer would change the payload layer
contract and `TestREADMEAgrees`, and on its own would still page N times. So the
impairment is an input to the alerter's suppression decision, next to the parent graph:

- `alerter.SetCollectorImpaired(on bool)` sets a flag under `a.mu`, runs
  `syncTopology` and `finishFalls`, and fires rechecks for released targets outside the
  lock, as `UpdateParents` does. It returns the released names.
- `ancestorDown(name)` reports true for a target whose `Network` is not `local` while the
  flag is set. That reuses the existing rules unchanged: `UNKNOWN`, `UP`, held and
  releasing targets move to `SUPPRESSED` with no event; a move to `DOWN` goes to
  `SUPPRESSED`; a `DOWN` target stays `DOWN` and still recovers on its own checks; the
  damped-recovery rules carry over.
- On recovery `syncTopology` releases each suppressed target with no other down
  ancestor: counters reset, every check is rechecked through the FIFO pool (eight in
  flight), the target goes `UP` silently or `SUPPRESSED -> DOWN` after
  `fail_threshold` failures.
- `escalate` returns early for a non-`local` target while the flag is set, so a
  failure caused by the collector never raises an open incident's severity.
- The collector is not modeled as a pseudo-target or parent edge: the classifier owns
  the parent graph, and a pseudo-target would appear in payloads, metrics and the UI.

Failures while impaired still count in `tailwatch_failure_layer_total` at their usual
layer. That is documented rather than hidden by a new label.

### D4. Timing: enter at once, leave after 30 s, announce after 1 minute

- **Enter immediately.** tailscaled already debounces warnings (`TimeToVisible`) and
  state changes are definitive. Adding a debounce here would let targets reach
  `fail_threshold` first and page, which is the failure this change exists to prevent.
- **Leave after 30 s clear** (`collectorSettle`). Right after `tailscale up`,
  `warming-up` hides other warnings for 5 s and `no-derp-home` becomes visible 10 s after
  it breaks, so health can look clear for a few seconds and then fail again. Releasing in
  that gap would recheck every target through a tunnel that is still coming up. 30 s
  covers both windows with margin. A condition that returns inside the settle window
  continues the same impairment.
- **Announce after 1 minute impaired** (`impairedEventDelay`), measured from the start
  of the impairment. A tailscaled restart or upgrade takes a few seconds and should not
  page anyone; with the 30-second default interval and `fail_threshold: 3`, a target
  would have paged after about 90 s, so the collector event arrives no later than the N
  pages it replaces.

`collector.recovered` is sent when an impairment that was announced ends. An impairment
that ends before its minute sends neither event; the log lines and metrics still record
it.

### D5. The collector-level signal

- **Events.** `collector.impaired` and `collector.recovered`, both severity `page`
  (`collector.recovered` keeps the severity of the event it ends, as `target.recovered`
  does). A sink with `min_severity: page` would have received the N target pages, so it
  must hear the one that replaces them. Like `collector.started` they have no target,
  open no incident in the book, and ignore routes and `match`; `events` and
  `min_severity` apply.
- **Payload.** No target fields. `since` is when the impairment started. `error` is one
  clause per condition, in a fixed order: `LocalAPI unreachable`, then
  `tailscaled state <State>`, then `health warning <code>` for each impairing warning in
  code order, joined by `; `. A new `tailscaled` object carries `state` (tailscaled's
  backend state name, or `Unreachable`) and `warnings` (the impairing codes, sorted).
  `dependents` lists the tailnet targets the impairment holds in `SUPPRESSED`.
  `collector.recovered` repeats the `since`, `error` and `tailscaled` of the event it
  ends, lists the released targets in `dependents`, and adds `duration_seconds`.
  Payload changes within version 1 only add fields, so `tailscaled` is additive.
- **PagerDuty.** A PagerDuty user would otherwise lose every page while the collector is
  blind and get nothing in its place. The PagerDuty sink accepts the two events and
  includes them in its default `events`. `collector.impaired` triggers and
  `collector.recovered` resolves, with `dedup_key` `tail-watch-collector:<collector name>`,
  `payload.source` the collector name and `payload.component` `tailscaled`, and a
  `status_url` link without a target fragment. The `:` keeps the key apart from every
  target key: target names match `^[A-Za-z0-9._-]+$`, and a target key is
  `<target>/<check>`, `<target>/<hash>` or a 64-digit hex hash, so none has a `:` before
  its first `/`. A name that would push the key past 255 characters is replaced by the
  first 16 hex digits of its SHA-256.
- **Logs.** `collector impaired` (warn) with `reasons` when an impairment starts;
  `collector recovered` (info) with `duration` and `released` when it ends; a debug
  `tailscaled health changed` on each raw change.
- **Metrics.** `tailwatch_collector_impaired` (0 or 1),
  `tailwatch_tailscaled_state{state}` (one series per state name plus `Unreachable`;
  the current one is 1) and `tailwatch_tailscaled_health_warning{warnable}` (one series
  per watched code from D2, 1 while reported). Every label set is fixed, so cardinality
  is bounded and an absent warning reads 0 rather than missing.
- **Heartbeat unchanged.** It goes out over the host network and says the process and
  its uplink to the sinks are alive. If the host cannot reach the sinks, the impaired
  event cannot be delivered either, and the stopped heartbeat is what pages. Pausing it
  while impaired is an open question below.

### D6. Concurrency and the single-mutex rules

- `selfHealth` owns its state under its own mutex. Its decisions are a pure function of
  (state, warnings, reachable, now), unit-tested with `tstest.Clock`. Settle and event
  timers use `clock.AfterFunc` and hand their work to a goroutine, as
  `alerter.afterFunc` does, because `tstest.Clock.Advance` holds the clock lock while
  callbacks run.
- It calls the alerter and the notifier outside its own mutex. `SetCollectorImpaired`
  takes `a.mu`; the notifier's new `collectorImpaired`/`collectorRecovered` take `n.mu`,
  enqueue, commit and wake, as `watchFirstRound` does. Neither touches
  `ObserveTransition`, which stays I/O-free, and nothing calls `UpdateParents`.
- Ordering: on recovery `selfHealth` clears its own flag, then calls the alerter, then
  the notifier, so release rechecks and the recovered event follow the decision.

### D7. Off where there is no tailscaled to judge

`collector.local_only` has no tailscaled and `--once` builds no alerter or notifier, so
neither starts the watch; the flag stays false and the metrics are not registered.

### D8. Restarts

An announced impairment is persisted; an unannounced one is not. The notifier records the
impairment (start time, error, tailscaled state and warnings, and the collector name) in
`notification-state.json` when it queues `collector.impaired`, in the same atomic commit,
when at least one sink queued it, and clears it when the impairment ends, whether or not
a sink takes `collector.recovered`. The file keeps version 1: the field
is additive and an older binary ignores it.

At startup a recorded impairment is restored into the health watch as impaired and
already announced, before any target is scheduled, so the alerter holds tailnet targets
from the start. If the first snapshot is clear, the usual 30-second settle ends it and
sends `collector.recovered` with the original `since`, reasons and collector name, which
resolves a PagerDuty alert that would otherwise stay open after a host reboot, even if
the collector was renamed in between (the dedup key is built from the name). If it is still
impaired, the impairment continues without a second `collector.impaired`.

Without `collector.state_dir` there is no state file, so nothing is restored. Startup
preflight still refuses a tailscaled that is not `Running`. A record left by a run that
was later switched to `collector.local_only` is kept and never resolved, because that
mode has no health watch.

### D9. Health known before tailnet probes start

A collector that boots with its network already broken is the case this change exists
for. With the watch started asynchronously and assumed healthy, a tailnet target with
`fail_threshold: 1` could page before the first health message arrived, and the later
impairment leaves a `DOWN` target `DOWN`. `startCollectors` therefore schedules
`network: local` targets first, then waits for the watch's first message or connection
error, at most 5 seconds (`selfHealthStartWait`), before it schedules tailnet targets.
The first message is applied, and any impairment set on the alerter, before the wait
ends, so tailnet targets are added already under the impairment. `--once` and
`collector.local_only` start no watch and do not wait.

## Boundaries

- No change to tailscaled or control: the watch is a LocalAPI `WatchIPNBus` client.
- No credentials, no new dependency, no shared state between collectors.
- No action on the tailnet: suppression is reporting state, not changing it.
- No existing spec is contradicted: collector impairment is an added source of "down
  ancestor" next to the parent graph, and existing parent behavior is unchanged.

## Risks / Trade-offs

- A target with `interval × fail_threshold` shorter than a warning's `TimeToVisible`
  (10 s for `no-derp-home`) can page before the warning is visible. The defaults are
  well above that; state changes and bus loss are seen at once.
- While impaired, a real outage of a tailnet target is not paged until the collector
  recovers. That is the intent: the collector cannot tell a real outage from its own,
  and it says so once.
- `no-derp-connection` is not impairing, so a collector whose home region is down may
  still page for DERP-only peers until tailscaled rehomes.
- A tailnet target whose checks pass while impaired (for example a direct path during
  `no-derp-home`) is still held in `SUPPRESSED` and does not recover until the
  impairment ends.
- tailscaled raises `network-status` only when no interface has a usable address. In
  the live check, taking the collector container's `eth0` down while it kept its
  address left tailscaled `Running` with no impairing warning for over two minutes
  (only `no-derp-connection` and `mapresponse-timeout`), so every tailnet target paged.
  Flushing the address raised `network-status` within 5 seconds. A collector whose
  uplink dies without the interface losing its address is not covered by this change.
- containerboot exits when tailscaled leaves `Running`, so in the container sidecar
  placement `tailscale down` or a logout restarts the tailscale container. A collector
  sharing that container's network namespace is then left in the old namespace and
  every check fails with `network is unreachable` after the release. That predates this
  change; the impairment still holds the pages through the restart itself.
- A target released after an impairment reports the release time as its `since`, not
  the moment it really failed, which the collector could not observe.

## Open questions for the owner

- Should the heartbeat pause while the collector is impaired, so a dead-man's switch
  pages even when no sink accepts `collector.impaired`? Kept unchanged: the heartbeat's
  spec is process and uplink liveness.
- Should the 30-second settle and 1-minute announce delay be config keys? Kept as
  constants until someone needs to tune them.
- `no-derp-connection` is report-only. If dogfooding shows page storms when a home DERP
  region fails, it can move to the impairing set.
- Without `collector.state_dir`, an impairment announced by a previous run that clears
  while tail-watch is stopped is never resolved by a `collector.recovered` (D8).
- A sink with an explicit `events` list that omits `collector.impaired` and
  `collector.recovered` (including a PagerDuty sink set to the old full list,
  `[target.down, target.recovered]`) hears nothing while the collector is impaired.
  The changelog and config reference say to add them; the config does not warn.
- A route's Slack `mention` applies only to a page-severity `target.down`, so it never
  applies to `collector.impaired`.
