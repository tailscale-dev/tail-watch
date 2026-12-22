# collector-health Specification

## Purpose

Defines how the collector watches its own tailscaled: which backend states and health
warnings count as an impairment, when an impairment is announced and cleared, and the
metrics and logs that report it, so that a cut-off collector does not page for its targets.

## Requirements

### Requirement: Collector health source

The collector SHALL follow its own tailscaled's backend state and health warnings
through a LocalAPI `WatchIPNBus` subscription with `NotifyInitialState` and
`NotifyInitialHealthState` and no peer bits, separate from the presence view. It SHALL
keep watching while the backend state is not `Running`. When the bus fails it SHALL
treat tailscaled as unreachable, retry with backoff capped at 30 seconds, and take state
and health afresh from the first message of the new session.

#### Scenario: Stopped tailscaled stays watched

- **WHEN** tailscaled moves from `Running` to `Stopped` and back to `Running`
- **THEN** the watch sees both changes on one subscription, without reconnecting

#### Scenario: tailscaled restarts

- **WHEN** the bus connection fails
- **THEN** the collector treats tailscaled as unreachable until a new session's
  initial message reports state and health

#### Scenario: Bus stays down

- **WHEN** the LocalAPI stays unreachable across several reconnect attempts
- **THEN** the waits grow to a base of at most 30 seconds, and with the backoff's
  0.5x to 1.5x jitter a single wait can reach 45 seconds

### Requirement: Impairing conditions

The collector SHALL count as impaired while the bus is unreachable, while the backend
state is anything but `Running`, or while tailscaled reports any of the health warnings
`network-status`, `no-derp-home`, `login-state`, `wantrunning-false` or `warming-up`.
No other warning SHALL impair it. `not-in-map-poll`, `mapresponse-timeout` and
`no-derp-connection` SHALL be watched for metrics only.

#### Scenario: Logged out

- **WHEN** the backend state becomes `NeedsLogin`
- **THEN** the collector is impaired

#### Scenario: No relay reachable

- **WHEN** tailscaled is `Running` and reports `no-derp-home`
- **THEN** the collector is impaired

#### Scenario: Control unreachable only

- **WHEN** tailscaled is `Running` and reports only `not-in-map-poll`
- **THEN** the collector is not impaired and
  `tailwatch_tailscaled_health_warning{warnable="not-in-map-poll"}` is 1

#### Scenario: Unrelated warning

- **WHEN** tailscaled is `Running` and reports only `update-available`
- **THEN** the collector is not impaired

### Requirement: Impairment timing

An impairment SHALL start as soon as an impairing condition is seen, and SHALL end only
after 30 seconds in which no impairing condition holds. A condition that returns within
those 30 seconds SHALL continue the same impairment.

#### Scenario: Recovery settles

- **WHEN** an impaired collector's tailscaled returns to `Running` with no impairing
  warning at 10:00:00 and stays that way
- **THEN** the impairment ends at 10:00:30

#### Scenario: Warning returns while settling

- **WHEN** tailscaled returns to `Running` at 10:00:00, reports `no-derp-home` at
  10:00:10 and clears it at 10:00:20
- **THEN** the collector stays impaired throughout, and the impairment ends at
  10:00:50 as one impairment

### Requirement: Collector health metrics

The collector SHALL export `tailwatch_collector_impaired` (1 while impaired, else 0),
`tailwatch_tailscaled_state{state}` with one series for each backend state name and for
`Unreachable`, the current one 1 and the rest 0, and
`tailwatch_tailscaled_health_warning{warnable}` with one series for each impairing and
watched warning code, 1 while tailscaled reports it and 0 otherwise.

#### Scenario: Logged out metrics

- **WHEN** the backend state is `NeedsLogin` and tailscaled reports `login-state`
- **THEN** `tailwatch_collector_impaired` is 1,
  `tailwatch_tailscaled_state{state="NeedsLogin"}` is 1,
  `tailwatch_tailscaled_state{state="Running"}` is 0, and
  `tailwatch_tailscaled_health_warning{warnable="login-state"}` is 1

#### Scenario: Bus unreachable metrics

- **WHEN** the bus connection fails
- **THEN** `tailwatch_tailscaled_state{state="Unreachable"}` is 1 and every other
  state series is 0

### Requirement: Collector impairment logs

When an impairment starts the collector SHALL log `collector impaired` at warn level
with its reasons. When it ends the collector SHALL log `collector recovered` at info
level with its duration and the number of targets released.

#### Scenario: Impairment logged

- **WHEN** the backend state becomes `Stopped` and later `Running` again
- **THEN** the log has one `collector impaired` line naming `tailscaled state Stopped`
  and, after the settle period, one `collector recovered` line

### Requirement: No health watch without tailscaled

With `collector.local_only` set, and in `--once` mode, the collector SHALL NOT start the
health watch, SHALL never count as impaired, and SHALL NOT export the collector health
metrics.

#### Scenario: Local-only sidecar

- **WHEN** the collector runs with `collector.local_only: true`
- **THEN** it opens no IPN bus subscription and `/metrics` has no
  `tailwatch_collector_impaired` series

### Requirement: Announced impairment survives a restart

With `collector.state_dir` set, the notification state SHALL record an impairment when its
`collector.impaired` is queued for at least one sink and clear it when the impairment
ends. At startup a recorded impairment SHALL be restored as impaired and already
announced, with its original start time and reasons, and then end as any impairment does.

#### Scenario: Restart with tailscaled healthy

- **GIVEN** PagerDuty accepted the `collector.impaired` trigger for an impairment that
  started at 10:00:00
- **WHEN** tail-watch restarts at 10:05:00 and tailscaled is `Running` with no impairing
  warning
- **THEN** tailnet targets stay `SUPPRESSED` until 10:05:30, and one
  `collector.recovered` with `since` 10:00:00 and the original `error` resolves the alert

#### Scenario: Restart while still impaired

- **WHEN** tail-watch restarts while the recorded impairment's condition still holds
- **THEN** no second `collector.impaired` is sent, and one `collector.recovered` is sent
  when the impairment ends

#### Scenario: Restart under a new name

- **WHEN** collector `monitor-nyc` announced an impairment and restarts as `monitor-nyc-2`
  with the same `state_dir`
- **THEN** the `collector.recovered` that ends it names `monitor-nyc`, so a PagerDuty
  sink resolves the alert keyed `tail-watch-collector:monitor-nyc`; a record saved
  without a name uses the current collector name

### Requirement: Health known before tailnet probes start

When the health watch is on, the collector SHALL start `network: local` targets at once
and SHALL start tailnet targets only after the watch's first message or first connection
error, or after 5 seconds, whichever comes first.

#### Scenario: Started with a broken network

- **WHEN** tail-watch starts while tailscaled is `Running` and reports `network-status`,
  and a tailnet target with `fail_threshold: 1` fails its first check
- **THEN** no `target.down` is emitted and the target is `SUPPRESSED`

#### Scenario: Local target not delayed

- **WHEN** the watch's first message takes 3 seconds to arrive
- **THEN** a `network: local` target's first check runs without waiting for it
