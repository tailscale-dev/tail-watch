## MODIFIED Requirements

### Requirement: Event types

tail-watch SHALL emit exactly these event types in phase 1: `target.down`,
`target.recovered`, `target.flapping`, `collector.started`, `collector.impaired`,
`collector.recovered` and `test`.

#### Scenario: Only the listed types

- **WHEN** the collector runs through any sequence of target transitions, a start, an
  impairment of its own tailscaled and a `notify-test`
- **THEN** every event it emits has one of those seven types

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

## ADDED Requirements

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
