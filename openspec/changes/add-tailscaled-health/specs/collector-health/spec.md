## ADDED Requirements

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
