# notification-events Specification Delta

## MODIFIED Requirements

### Requirement: Event types

tail-watch SHALL emit these event types: `target.down`, `target.recovered`,
`target.flapping`, `target.degraded`, `collector.started`, `collector.impaired`,
`collector.recovered`, and `test`.

#### Scenario: Only the listed types

- **WHEN** the collector runs through any sequence of target transitions,
  degradations, starts, impairments, and a `notify-test`
- **THEN** every event it emits has one of those listed types

### Requirement: Events that are not emitted

Transitions into `SUPPRESSED` and `UNKNOWN -> UP` SHALL NOT emit events.

#### Scenario: Suppressed dependent

- **WHEN** `nyc-router` goes DOWN and its dependent `nyc-nas` moves to
  `SUPPRESSED`
- **THEN** no event is emitted for `nyc-nas`, and the `target.down` for
  `nyc-router` lists `nyc-nas` in `dependents`

#### Scenario: No degraded events

- **WHEN** degradation tracking is disabled for every target
- **THEN** no event the collector emits has type `target.degraded`

### Requirement: Severity of other events

`target.recovered` SHALL use the severity of the `target.down` it resolves.
`target.flapping` and `target.degraded` SHALL be `warn`. `collector.started` and
`test` SHALL be `info`.

#### Scenario: Recovery keeps the down's severity

- **WHEN** target `nyc-printer` emits a `target.down` with `"severity": "warn"` and
  later recovers with no escalation in between
- **THEN** its `target.recovered` event has `"severity": "warn"`

#### Scenario: Flapping and startup severities

- **WHEN** a `target.flapping` event and a `collector.started` event are emitted
- **THEN** the first has `"severity": "warn"` and the second `"severity": "info"`

#### Scenario: Degraded severity

- **WHEN** a `target.degraded` event is emitted
- **THEN** it has `"severity": "warn"`

### Requirement: Payload layer values

`layer` SHALL be one of `unrouted`, `control`, `tunnel`, `lan` or `service`
on `target.down` and `target.flapping`, and SHALL be omitted on all other
events, including `target.degraded`.

#### Scenario: Unrouted address

- **WHEN** a target goes DOWN because no peer handles its address
- **THEN** the payload has `"layer": "unrouted"`

#### Scenario: No layer on recovery

- **WHEN** a `target.recovered` is emitted
- **THEN** the payload has no `layer` field

#### Scenario: No layer on degraded

- **WHEN** a `target.degraded` is emitted
- **THEN** the payload has no `layer` field

## ADDED Requirements

### Requirement: Degraded event fields

`target.degraded` SHALL carry `target`, `check`, `reason` (`path_relayed` or
`latency_spike`), `since` (start of the degraded streak), and `path` when known.
`path_relayed` SHALL add `previous_path` when known; `latency_spike` SHALL add
`baseline_latency_ms`.

#### Scenario: Path relay payload

- **WHEN** `nyc-router` degrades from `direct` to `derp` in region `nyc`
- **THEN** the payload has `"type": "target.degraded"`, `"severity": "warn"`,
  `"reason": "path_relayed"`, `"path": {"kind": "derp", "derp_region": "nyc", ...}`,
  `"previous_path": {"kind": "direct", ...}`, and no `layer` field

#### Scenario: Latency spike payload

- **WHEN** `nyc-nas` degrades on `tcp:445` with a 20ms baseline
- **THEN** the payload has `"type": "target.degraded"`, `"severity": "warn"`,
  `"reason": "latency_spike"`, `"baseline_latency_ms": 20`, and no `layer` field

### Requirement: Degraded events never open incidents or page

`target.degraded` SHALL be routed through the sink filters and candidate routes
like other target events, SHALL bypass the incident book (opening and closing no
incident), and SHALL NOT be delivered to sinks with `min_severity: page`.

#### Scenario: Page-only sink drops degraded warning

- **WHEN** a sink has `min_severity: page` and a `target.degraded` event is emitted
- **THEN** that sink does not receive it

#### Scenario: Warn sink receives degraded warning

- **WHEN** a sink has `min_severity: warn` and accepts `target.degraded`
- **THEN** that sink receives the `target.degraded` payload without an open
  incident being created
