## MODIFIED Requirements

### Requirement: PagerDuty sink configuration

A sink with `type: pagerduty` SHALL require exactly one of `routing_key_env`,
`routing_key_file` or `routing_key_setec` naming the Events API v2 integration key,
and SHALL accept `region` (`us` or `eu`, default `us`), `status_url`, `events`, and
the shared routing and queue keys. `events`, when set, SHALL list only `target.down`,
`target.recovered`, `collector.impaired` and `collector.recovered`; when unset it SHALL
default to those four.

#### Scenario: Both key sources

- **WHEN** a PagerDuty sink sets both `routing_key_env` and `routing_key_file`
- **THEN** config loading fails with an error naming the sink

#### Scenario: Env and setec key sources

- **WHEN** a PagerDuty sink sets both `routing_key_env` and `routing_key_setec`
- **THEN** config loading fails with an error naming the sink and both keys

#### Scenario: No key source

- **WHEN** a PagerDuty sink sets none of `routing_key_env`, `routing_key_file`
  and `routing_key_setec`
- **THEN** config loading fails with an error naming the sink

#### Scenario: Key from setec

- **WHEN** a PagerDuty sink sets `routing_key_setec: prod/pd/key` and the setec
  server holds that secret
- **THEN** each request's `routing_key` is the secret's value, `check-config`
  prints `routing_key=setec:prod/pd/key`, and neither prints the value

#### Scenario: Setec key in local-only mode

- **WHEN** `collector.local_only` is `true` and a PagerDuty sink sets
  `routing_key_setec`
- **THEN** config loading fails naming `routing_key_setec` and the sink

#### Scenario: Flapping on PagerDuty

- **WHEN** a PagerDuty sink sets `events: [target.down, target.flapping]`
- **THEN** config loading fails with an error naming the sink and
  `target.flapping`

#### Scenario: Unknown region

- **WHEN** a PagerDuty sink sets `region: apac`
- **THEN** config loading fails with an error naming the sink and key

#### Scenario: Default events

- **WHEN** a PagerDuty sink sets no `events` and `target.flapping`,
  `collector.started` and `collector.impaired` events are emitted
- **THEN** the sink receives only the `collector.impaired`

## ADDED Requirements

### Requirement: Collector impairment alert

A `collector.impaired` SHALL be sent as a `trigger` and its `collector.recovered` as a
`resolve`, both with `dedup_key` `tail-watch-collector:<collector name>`. The trigger's
`payload.source` SHALL be the collector name and `payload.component` `tailscaled`;
its summary, details and link are set as the scenarios show.

#### Scenario: Collector logged out

- **WHEN** collector `monitor-nyc` emits `collector.impaired` with error
  `tailscaled state NeedsLogin`
- **THEN** the body has `event_action` `trigger`, `dedup_key`
  `tail-watch-collector:monitor-nyc`, `payload.severity` `critical` and a
  `payload.summary` that includes `monitor-nyc` and `tailscaled state NeedsLogin`

#### Scenario: Collector details

- **WHEN** that `collector.impaired` has 14 dependents
- **THEN** `custom_details` includes the tailscaled state and warnings, the
  impairment's start time, the event id, the collector name and the 14 target names

#### Scenario: Collector status link

- **WHEN** `status_url` is `https://monitor-nyc.example.ts.net:9109/`
- **THEN** `links` has one entry with `href`
  `https://monitor-nyc.example.ts.net:9109`

#### Scenario: Collector recovered

- **WHEN** that impairment's `collector.recovered` is delivered
- **THEN** the body has `event_action` `resolve` and `dedup_key`
  `tail-watch-collector:monitor-nyc`

#### Scenario: Collector key never matches a target key

- **WHEN** collector `icmp` emits `collector.impaired` while target
  `tail-watch-collector` is down on its `icmp` check
- **THEN** the two triggers carry different `dedup_key` values, because a target key
  never has a `:` before its first `/`

#### Scenario: Long collector name

- **WHEN** the collector name makes `tail-watch-collector:<name>` longer than 255
  characters
- **THEN** the `dedup_key` is `tail-watch-collector:` followed by the first 16 hex
  digits of the SHA-256 of the name
