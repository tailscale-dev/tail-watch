# notification-events Specification

## Purpose

Defines the events tail-watch emits when alert state changes, their severities, the
versioned JSON payload that receivers depend on, and how each sink chooses
which events it receives.

## Requirements

### Requirement: Event types

tail-watch SHALL emit exactly these event types in phase 1: `target.down`,
`target.recovered`, `target.flapping`, `collector.started`, `collector.impaired`,
`collector.recovered` and `test`.

#### Scenario: Only the listed types

- **WHEN** the collector runs through any sequence of target transitions, a start, an
  impairment of its own tailscaled and a `notify-test`
- **THEN** every event it emits has one of those seven types

### Requirement: Target event triggers

The target events SHALL be emitted as follows, and also as described under
"Escalation events":

- `target.down` on `UP -> DOWN`, on `UNKNOWN -> DOWN` with no open incident (such as
  a target already failing at startup), or on `SUPPRESSED -> DOWN` when a dependent is
  still failing after its parent recovers.
- `target.recovered` when a target with an open incident reaches `UP`,
  whatever state it came from.
- `target.flapping` when a target crosses `flap_limit`.

#### Scenario: Down then recovered

- **WHEN** target `nyc-nas` goes `UP -> DOWN` and later `DOWN -> UP`
- **THEN** tail-watch emits one `target.down` and then one `target.recovered` for
  `nyc-nas`

#### Scenario: Paged target's parent later fails

- **WHEN** `nyc-nas` is DOWN with an open incident and its parent goes DOWN
- **THEN** `nyc-nas` remains DOWN and emits exactly one recovery when its own
  checks meet the recovery threshold

#### Scenario: Down at startup

- **WHEN** the collector starts, `nyc-nas` has no open incident, and its checks
  fail `fail_threshold` times
- **THEN** tail-watch emits one `target.down` for `nyc-nas` on
  `UNKNOWN -> DOWN`, as for any target already failing at startup with no open
  incident

### Requirement: Escalation events

An incident escalation SHALL also emit a `target.down` (see Incident escalation), and
a `target.recovered` SHALL also be emitted when an escalation closes an incident.

#### Scenario: Escalation emits a recovery and a down

- **WHEN** `web` has an open `warn` incident and escalates to `page`
- **THEN** tail-watch emits a `target.recovered` with `"reason": "escalated"` that
  closes the warn incident, then a `target.down` with `"severity": "page"`

### Requirement: Collector and test events

`collector.started` SHALL be emitted once, when every configured target/check
has produced at least one result. `collector.impaired` SHALL be emitted once per
impairment (see collector-health), when it has lasted one minute. `collector.recovered`
SHALL be emitted when an impairment that emitted `collector.impaired` ends. `test` SHALL
be sent only by `tail-watch notify-test`.

#### Scenario: Silent startup

- **WHEN** the collector starts and every target goes `UNKNOWN -> UP`
- **THEN** no `target.recovered` events are emitted and one
  `collector.started` event is emitted after the first full round

#### Scenario: Long impairment

- **WHEN** the collector's tailscaled is `NeedsLogin` from 10:00:00 to 10:20:00
- **THEN** one `collector.impaired` is emitted at 10:01:00 and one
  `collector.recovered` at 10:20:30, and no `target.down` is emitted for a tailnet
  target in between

#### Scenario: Short restart

- **WHEN** the collector's tailscaled restarts and is `Running` with no impairing
  warning 10 seconds after the bus dropped
- **THEN** neither `collector.impaired` nor `collector.recovered` is emitted

### Requirement: Events that are not emitted

The type `target.degraded` SHALL be reserved in the payload contract and SHALL
NOT be emitted in phase 1. Transitions into `SUPPRESSED` and `UNKNOWN -> UP`
SHALL NOT emit events.

#### Scenario: Suppressed dependent

- **WHEN** `nyc-router` goes DOWN and its dependent `nyc-nas` moves to
  `SUPPRESSED`
- **THEN** no event is emitted for `nyc-nas`, and the `target.down` for
  `nyc-router` lists `nyc-nas` in `dependents`

#### Scenario: No degraded events

- **WHEN** a phase 1 collector runs through any sequence of transitions
- **THEN** no event it emits has type `target.degraded`

### Requirement: Event severity

Each event SHALL carry a `severity` of `info`, `warn` or `page`. `target.down`
SHALL use the severity its tripping check sets for the failure that tripped it (a
`tls:` or `key-expiry:` check with `|<severity>` whose leaf or node key is unexpired
and inside the window), else the severity of the target's `route` when it names one,
and otherwise the target's configured `severity` (default `page`).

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

#### Scenario: Severity and escalation from key-expiry tiers

- **WHEN** a `severity: page` target with `key-expiry:14d|warn` and
  `key-expiry:3d|page` goes DOWN at 10 days remaining and later enters 2 days
  remaining
- **THEN** the first `target.down` has `"severity": "warn"` and
  `"check": "key-expiry:14d|warn"`, and later escalates with `"reason": "escalated"`
  to a `target.down` with `"severity": "page"` and `"check": "key-expiry:3d|page"`

### Requirement: Severity of other events

`target.recovered` SHALL use the severity of the `target.down` it resolves.
`target.flapping` SHALL be `warn`. `collector.impaired` SHALL be `page`, and
`collector.recovered` SHALL use the severity of the `collector.impaired` it ends.
`collector.started` and `test` SHALL be `info`.

#### Scenario: Recovery keeps the down's severity

- **WHEN** target `nyc-printer` emits a `target.down` with `"severity": "warn"` and
  later recovers with no escalation in between
- **THEN** its `target.recovered` event has `"severity": "warn"`

#### Scenario: Flapping and startup severities

- **WHEN** a `target.flapping` event and a `collector.started` event are emitted
- **THEN** the first has `"severity": "warn"` and the second `"severity": "info"`

#### Scenario: Impairment pages

- **WHEN** a sink has `min_severity: page` and the collector emits
  `collector.impaired` and later `collector.recovered`
- **THEN** the sink receives both, each with `"severity": "page"`

### Requirement: Payload contract

Every event SHALL be serialized as one JSON object with `version` (integer,
`1`), `id`, `type`, `severity`, `time` (RFC 3339 UTC) and `collector`
(`name`, `tailscale_ip`). Fields that do not apply SHALL be omitted, not sent
as null. Payload changes within `version: 1` SHALL only add fields.

#### Scenario: Collector start payload

- **WHEN** a `collector.started` event is emitted
- **THEN** the payload has `version`, `id`, `type`, `severity`, `time` and
  `collector`, and no target fields and no field set to null

### Requirement: Target event fields

Target events SHALL add, where they apply (see "Payload contract", "Recovered
event fields" and "Payload layer values"), `target` (`name`, `addr`, `site`,
`parent`, and `implicit: true` only for implicit targets), `check`, `layer`,
`error`, `since`, `failures`, `path` (`kind`, `endpoint`, `derp_region`,
`latency_ms`, each present only when known), and `dependents` (always an array on
`target.down` and `target.recovered`).

#### Scenario: Down payload

- **WHEN** `nyc-nas` goes DOWN on `tcp:445` at layer `service` over a direct
  path
- **THEN** the payload has `"type": "target.down"`, `"check": "tcp:445"`,
  `"layer": "service"`, `"path": {"kind": "direct", ...}`, `"failures": 3` and
  `"dependents": []`

#### Scenario: Implicit router

- **WHEN** the learned router `nyc-router`, which is not in the config, goes
  DOWN
- **THEN** the payload's `target` object has `"name": "nyc-router"` and
  `"implicit": true`

### Requirement: Recovered event fields

`target.recovered` SHALL add `duration_seconds` (from the outage's `since` to
recovery) and `down_event_id`, and MAY repeat the down's `check`, `error`,
`since`, `failures` and `path`.

#### Scenario: Recovered references its down

- **WHEN** `nyc-nas` recovers 12 minutes after a down event with id
  `evt_01JAB3K9T6M4X2Q8R7N5W0YZCD`
- **THEN** the recovered payload has
  `"down_event_id": "evt_01JAB3K9T6M4X2Q8R7N5W0YZCD"` and
  `"duration_seconds": 720`

### Requirement: Payload layer values

`layer` SHALL be one of `unrouted`, `control`, `tunnel`, `lan` or `service`
on `target.down` and `target.flapping`, and SHALL be omitted on all other
events.

#### Scenario: Unrouted address

- **WHEN** a target goes DOWN because no peer handles its address
- **THEN** the payload has `"layer": "unrouted"`

#### Scenario: No layer on recovery

- **WHEN** a `target.recovered` is emitted
- **THEN** the payload has no `layer` field

### Requirement: Event identifiers

Each event SHALL have an `id` of the form `evt_` followed by 26 Crockford
base32 characters whose leading characters encode the creation time in
milliseconds, so ids sort by creation time. The `id` SHALL stay the same across
every delivery attempt and every sink.

#### Scenario: Retries keep the id

- **WHEN** a webhook delivery of event `evt_X` is retried twice
- **THEN** all three requests carry `id` `evt_X`

#### Scenario: Ids sort by time

- **WHEN** event A is created 1 ms before event B
- **THEN** A's id sorts lexically before B's

### Requirement: Collector identity

The `collector.name` field SHALL be the collector node's Tailscale hostname,
and `collector.tailscale_ip` its first Tailscale IPv4 address (or IPv6 when it
has no IPv4), as reported by tailscaled at startup.

#### Scenario: Collector fields

- **WHEN** the collector node is `monitor-nyc` with IP `100.101.102.103`
- **THEN** every payload has
  `"collector": {"name": "monitor-nyc", "tailscale_ip": "100.101.102.103"}`

### Requirement: Sink routing filters

Each sink SHALL accept `events` (default all), `min_severity` (ordered
`info < warn < page`; default `info`), and `match` with optional `sites`, `targets`
(shell-style globs) and `tags`. Unless exempt (see "Events exempt from filters" and
"Recoveries follow their pages"), an event SHALL reach a sink only when the sink is a
candidate (see `notification-routes`), its type is listed, its severity is at
least `min_severity`, and it satisfies every `match` key given (any listed value
matches).

#### Scenario: Severity floor

- **WHEN** a sink has `min_severity: page` and a `target.flapping` (`warn`)
  event is emitted
- **THEN** that sink does not receive it

#### Scenario: Site match

- **WHEN** a sink has `match: {sites: [nyc, sfo]}` and a target in site `lon`
  goes DOWN
- **THEN** that sink does not receive the event

#### Scenario: Target glob

- **WHEN** a sink has `match: {targets: ["nyc-*"]}` and `nyc-nas` goes DOWN
- **THEN** that sink receives the event

#### Scenario: Sink outside the route

- **WHEN** a sink accepts every event but is not in the route of target `pg-primary`
- **THEN** that sink does not receive `pg-primary`'s `target.down`, because
  only the route's sinks are candidates for a routed target, and every sink is
  a candidate otherwise

### Requirement: Tag match

A sink's `match.tags` SHALL match the tags of the Tailscale node the target resolves to; a
target with no node tags never matches a `tags` filter.

#### Scenario: Untagged node

- **WHEN** a sink has `match: {tags: [tag:prod]}` and a target whose node has no
  tags goes DOWN
- **THEN** that sink does not receive the event

### Requirement: Events exempt from filters

Events without a target (`collector.started`, `collector.impaired` and
`collector.recovered`) SHALL ignore `match` and routes. `test` events SHALL bypass all
filters and routes.

#### Scenario: Collector start ignores routes

- **WHEN** routes are defined and the collector emits `collector.started`
- **THEN** every sink whose `events` and `min_severity` accept it receives it

#### Scenario: Impairment ignores match

- **WHEN** a sink has `match: {sites: [nyc]}` and the collector emits
  `collector.impaired`
- **THEN** that sink receives it

#### Scenario: Test bypasses filters

- **WHEN** `tail-watch notify-test` runs without `--sink` and sends a `test` event,
  and a sink has `min_severity: page` and `match: {sites: [nyc]}`
- **THEN** that sink receives the `test` event

### Requirement: Recoveries follow their pages

A recovery SHALL bypass current routing filters for sinks selected for its
matching down, subject to the per-sink delivery-state rules in
`notification-delivery`. It SHALL NOT go to sinks filtered out of the down or
whose down was dropped before any attempt. If an attempted down's acknowledgment
is uncertain, recovery SHALL still be eligible; receivers MUST tolerate resolves
for unknown down IDs.

#### Scenario: Filter would drop the recovery

- **WHEN** a sink with `events: [target.down]` acknowledged a down for `nyc-nas`
- **THEN** it also receives attempts for the matching recovery

#### Scenario: Sink skipped the down

- **WHEN** a sink filtered out the down because of `match.sites`
- **THEN** it receives no matching recovery

### Requirement: Pending downs hold their recoveries

Pending downs SHALL retain recovery intents until delivery or dropping
determines eligibility, except that an unattempted down and its recovery may
share one ordered batch/group with atomic attempt state.

#### Scenario: Recovery behind a pending down

- **WHEN** `nyc-nas` recovers while its down is still pending for a sink
- **THEN** the recovery intent is retained for that sink until the down is
  delivered or dropped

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

#### Scenario: Escalation keeps the outage start

- **WHEN** `web` went `DOWN` at a warn tier at 14:00 and escalates at 17:00
- **THEN** the page `target.down` has the `since` of 14:00, and its recovery's
  `duration_seconds` counts from 14:00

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

### Requirement: Silenced target events

The triggers under "Target event triggers" and "Escalation events" SHALL NOT emit a
`target.down`, an escalation or a `target.flapping` for a target while it is silenced, as
`maintenance-silences` describes. A `target.recovered` for an incident opened before the
silence SHALL still be emitted.

#### Scenario: Silenced target goes down

- **WHEN** `nyc-nas` is silenced and goes `UP -> DOWN`
- **THEN** no `target.down` is emitted until its silence ends

#### Scenario: Paged target recovers under a silence

- **WHEN** `nyc-nas` has an open incident, is then silenced, and recovers
- **THEN** one `target.recovered` is emitted

### Requirement: Collector impairment event fields

`collector.impaired` and `collector.recovered` SHALL carry no target fields. They SHALL
add `since` (when the impairment started), `error`, `dependents` (an array) and a
`tailscaled` object with `state` and `warnings`. `collector.recovered` SHALL repeat the
`since`, `error` and `tailscaled` of the `collector.impaired` it ends and add
`duration_seconds`.

#### Scenario: Logged-out collector

- **WHEN** the collector's tailscaled has been `NeedsLogin`, reporting `login-state`,
  for one minute while tailnet targets `nyc-nas` and `nyc-router` are suppressed
- **THEN** the `collector.impaired` payload has
  `"error": "tailscaled state NeedsLogin; health warning login-state"`,
  `"tailscaled": {"state": "NeedsLogin", "warnings": ["login-state"]}` and
  `"dependents": ["nyc-nas", "nyc-router"]`

#### Scenario: Unreachable LocalAPI

- **WHEN** the impairment is that the IPN bus cannot be reached
- **THEN** the payload has `"error": "LocalAPI unreachable"` and
  `"tailscaled": {"state": "Unreachable", "warnings": []}`

#### Scenario: Recovery lists released targets

- **WHEN** that impairment ends 20 minutes after it started, releasing `nyc-nas` and
  `nyc-router`
- **THEN** the `collector.recovered` payload has the same `since`, `error` and
  `tailscaled`, `"duration_seconds": 1200` and
  `"dependents": ["nyc-nas", "nyc-router"]`
