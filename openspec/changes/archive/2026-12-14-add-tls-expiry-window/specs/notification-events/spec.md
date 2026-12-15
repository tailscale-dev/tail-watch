# Delta for notification-events

## MODIFIED Requirements

### Requirement: Event types

tail-watch SHALL emit exactly these event types in phase 1:

- `target.down` on `UP -> DOWN`, on `UNKNOWN -> DOWN` (a target already
  failing at startup with no open incident), or on `SUPPRESSED -> DOWN` when a
  dependent is still failing after its parent recovers. An incident
  escalation also emits a `target.down` (see Incident escalation).
- `target.recovered` when a target with an open incident reaches `UP`,
  whatever state it came from, and when an escalation closes an incident.
- `target.flapping` when a target crosses `flap_limit`.
- `collector.started` once, when every configured target/check has produced
  at least one result.
- `test`, sent only by `tail-watch notify-test`.

The type `target.degraded` SHALL be reserved in the payload contract and SHALL
NOT be emitted in phase 1. Transitions into `SUPPRESSED` and `UNKNOWN -> UP`
SHALL NOT emit events.

#### Scenario: Down then recovered

- **WHEN** target `nyc-nas` goes `UP -> DOWN` and later `DOWN -> UP`
- **THEN** tail-watch emits one `target.down` and then one `target.recovered` for
  `nyc-nas`

#### Scenario: Suppressed dependent

- **WHEN** `nyc-router` goes DOWN and its dependent `nyc-nas` moves to
  `SUPPRESSED`
- **THEN** no event is emitted for `nyc-nas`, and the `target.down` for
  `nyc-router` lists `nyc-nas` in `dependents`

#### Scenario: Paged target's parent later fails

- **WHEN** `nyc-nas` is DOWN with an open incident and its parent goes DOWN
- **THEN** `nyc-nas` remains DOWN and emits exactly one recovery when its own
  checks meet the recovery threshold

#### Scenario: Down at startup

- **WHEN** the collector starts, `nyc-nas` has no open incident, and its checks
  fail `fail_threshold` times
- **THEN** tail-watch emits one `target.down` for `nyc-nas`

#### Scenario: Silent startup

- **WHEN** the collector starts and every target goes `UNKNOWN -> UP`
- **THEN** no `target.recovered` events are emitted and one
  `collector.started` event is emitted after the first full round

### Requirement: Event severity

Each event SHALL carry a `severity` of `info`, `warn` or `page`. `target.down`
SHALL use the severity its tripping check sets for the failure that tripped it (a
`tls:` check with `|<severity>` whose leaf expires inside the window), else the
severity of the target's `route` when it names one, and otherwise the target's
configured `severity` (default `page`).
`target.recovered` SHALL use the severity of the `target.down` it resolves.
`target.flapping` SHALL be `warn`. `collector.started` and `test` SHALL be
`info`.

#### Scenario: Warn-only target

- **WHEN** target `nyc-printer` has `severity: warn` and goes DOWN
- **THEN** its `target.down` event has `"severity": "warn"`

#### Scenario: Severity from the route

- **WHEN** target `lab-camera` has `route: cameras` and `cameras` has `severity: warn`
- **THEN** its `target.down` event has `"severity": "warn"`

#### Scenario: Severity from the check

- **WHEN** a `severity: page` target goes DOWN tripped by `tls:443|14d|warn`
  because its leaf expires in 10 days
- **THEN** its `target.down` event has `"severity": "warn"` and
  `"check": "tls:443|14d|warn"`

#### Scenario: Unreachable endpoint with tiers pages once

- **WHEN** a `severity: page` target with `tls:443|14d|warn` and `tls:443|3d|page`
  goes DOWN because its port refuses connections
- **THEN** exactly one `target.down` is emitted, with `"severity": "page"`, and no
  escalation follows

## ADDED Requirements

### Requirement: Incident escalation

When a `DOWN -> DOWN` transition (or a reconciled `DOWN` snapshot) arrives for a
target with an open incident and its `target.down` severity outranks the
incident's, the incident SHALL be closed by a `target.recovered` with
`"reason": "escalated"` and a new incident opened by a `target.down` at the higher
severity. Each SHALL be routed as its event type is. A severity that does not
outrank the incident's, or a snapshot that names no tripping check, SHALL change
nothing.

#### Scenario: Warn incident escalates to page

- **WHEN** `web` has an open `warn` incident from `tls:443|14d|warn`, a `DOWN -> DOWN`
  transition arrives with check `tls:443|3d|page`, sink `ops` has
  `min_severity: info` and sink `pager` has `min_severity: page`
- **THEN** `ops` receives the escalated `target.recovered`, whose `down_event_id` is
  the warn down's id, then a `target.down` with `"severity": "page"`, and `pager`
  receives only that `target.down`

#### Scenario: Recovery after escalation

- **WHEN** an escalated `web` later recovers
- **THEN** one `target.recovered` with no `reason` resolves the page down, and both
  `ops` and `pager` receive it

#### Scenario: No de-escalation

- **WHEN** `web` has an open `page` incident and a `DOWN -> DOWN` transition arrives
  with check `tls:443|14d|warn`
- **THEN** no event is emitted and the incident stays `page`

#### Scenario: Dropped escalation is reconciled

- **WHEN** the escalation transition for `web` is dropped from the intake and the
  alerter's dirty snapshot shows `DOWN` with check `tls:443|3d|page`
- **THEN** the next reconciliation closes the warn incident with
  `"reason": "escalated"` and opens the page incident

#### Scenario: Restored incident reconciled before any check trips

- **WHEN** a `warn` incident for a `severity: page` target is restored after a
  restart, and its snapshot, which names no tripping check, is reconciled
- **THEN** no event is emitted and the incident stays `warn`

#### Scenario: Escalation survives a restart

- **WHEN** the collector restarts with an escalated `page` incident open for `web`
- **THEN** the incident is restored at `page`, and its recovery reaches every sink
  that received the page down
