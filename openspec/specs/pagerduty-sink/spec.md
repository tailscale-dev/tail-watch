# pagerduty-sink Specification

## Purpose

Defines how tail-watch opens and resolves PagerDuty alerts through the Events
API v2: sink configuration, request format, dedup and resolve behavior,
severity mapping, and the same delivery policy as the other sinks.

## Requirements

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

### Requirement: Keys that belong to one sink type

A PagerDuty sink SHALL NOT accept `url_env`, `url_file`, `url_setec`, `secret_env`,
`secret_file`, `secret_setec`, `headers_env`, `headers_setec`, `batch`, `max_batch`,
`group_wait` or `mention_on_page`, and the other sink types SHALL NOT accept
`routing_key_env`, `routing_key_file`, `routing_key_setec` or `region`.

#### Scenario: Routing key on another sink

- **WHEN** a webhook sink sets `routing_key_setec`
- **THEN** config loading fails with an error naming the sink and key

#### Scenario: Webhook URL on PagerDuty

- **WHEN** a PagerDuty sink sets `url_env`
- **THEN** config loading fails with an error naming the sink and key

### Requirement: PagerDuty request format

Each delivery SHALL be an HTTP `POST` of one JSON object to
`https://events.pagerduty.com/v2/enqueue` (`https://events.eu.pagerduty.com/v2/enqueue`
for `region: eu`) with `Content-Type: application/json` and
`User-Agent: tail-watch/<version>`. The body SHALL carry `routing_key`,
`event_action`, `dedup_key`, and, for a `trigger`, a `payload` with `summary`,
`source`, `severity`, `timestamp`, `component`, `group`, `class` and
`custom_details`.

#### Scenario: Down becomes a trigger

- **WHEN** a `target.down` for `nyc-nas` on check `tcp:445` is delivered
- **THEN** the body has `event_action` `trigger`, `dedup_key` `nyc-nas/tcp:445`,
  and a `payload.summary` that includes `nyc-nas`, `tcp:445` and the error

#### Scenario: Recovery becomes a resolve

- **WHEN** the `target.recovered` for that down is delivered
- **THEN** the body has `event_action` `resolve` and `dedup_key`
  `nyc-nas/tcp:445`

#### Scenario: EU region

- **WHEN** a PagerDuty sink sets `region: eu`
- **THEN** requests go to `events.eu.pagerduty.com`

### Requirement: PagerDuty request limits

A PagerDuty request SHALL NOT carry `Tail-Watch-Signature` and SHALL NOT follow
redirects. Each request SHALL time out after 10s.

#### Scenario: No signature

- **WHEN** a PagerDuty sink delivers an event
- **THEN** the request has no `Tail-Watch-Signature` header

### Requirement: Dedup key

The `dedup_key` of every request for a target and check SHALL be
`<target name>/<check>`, shortened as "Long dedup keys" describes when that string is
longer than 255 bytes. A `trigger` and the `resolve` for the same incident SHALL carry
the same `dedup_key`, including a `resolve` with `reason: removed` or
`reason: escalated`.

#### Scenario: Target removed

- **WHEN** a configured target with an open incident is deleted from config
- **THEN** the sink sends a `resolve` with the dedup key of its down

#### Scenario: Escalation

- **WHEN** a target's warn incident on `tls:443|14d|warn` escalates to a page
  on `tls:443|3d|page`
- **THEN** the sink sends a `resolve` with `dedup_key`
  `<target>/tls:443|14d|warn`, then a `trigger` with `dedup_key`
  `<target>/tls:443|3d|page` and severity `critical`

#### Scenario: Escalation on the same check

- **WHEN** a warn incident escalates to a page on the same check, because its
  port closed
- **THEN** the sink sends the `resolve` before the `trigger`, both with that
  check's `dedup_key`, so PagerDuty opens a new alert at `critical`

### Requirement: Long dedup keys

When `<target name>/<check>` is longer than 255 bytes, the check part of the
`dedup_key` SHALL be replaced by the first 16 hex characters of the SHA-256 of the
check. When the result is still longer than 255 bytes, the whole `dedup_key` SHALL be
the 64 hex characters of the SHA-256 of `<target name>/<check>`. The key thus stays
stable and under the PagerDuty limit.

#### Scenario: Long check

- **WHEN** the check string makes `<target>/<check>` longer than 255 bytes,
  and `<target>/` plus 16 hex characters fits in 255 bytes
- **THEN** the `dedup_key` is `<target>/` followed by 16 hex characters, and
  the recovery for the same check carries the same value

#### Scenario: Long target name

- **WHEN** the target name alone makes `<target>/` plus 16 hex characters
  longer than 255 bytes
- **THEN** the `dedup_key` is the 64 hex characters of the SHA-256 of
  `<target>/<check>`, and the recovery carries the same value

### Requirement: Severity and details

A `trigger` SHALL set `payload.severity` to `critical` for an event of severity
`page`, `warning` for `warn`, and `info` for `info`. It SHALL set `payload.source` to
the target name, `payload.component` to the check, `payload.group` to the target's
site when it has one, `payload.class` to the payload `layer`, and `payload.timestamp`
to the event time.

#### Scenario: Page severity

- **WHEN** a `target.down` with severity `page` is delivered
- **THEN** `payload.severity` is `critical`

#### Scenario: Warn severity

- **WHEN** a `target.down` with severity `warn` is delivered
- **THEN** `payload.severity` is `warning`

### Requirement: PagerDuty custom details

A `trigger`'s `custom_details` SHALL include the address, parent, path kind,
latency, error, down-since time, failure count, dependents, event id and collector
name when the event has them. An error longer than 300 bytes SHALL be cut to at most
300 bytes, on a UTF-8 character boundary, and followed by `…`.

#### Scenario: Router with dependents

- **WHEN** `nyc-router` goes DOWN with 14 dependents
- **THEN** `custom_details` lists the 14 dependent names

#### Scenario: Long error

- **WHEN** the error is longer than 300 bytes
- **THEN** `custom_details.error` is at most the first 300 bytes, ending on a
  character boundary, followed by `…`

### Requirement: PagerDuty status link

When `status_url` is set, a `trigger`'s `links` SHALL contain one entry whose
`href` is `<status_url>/#<target>`, with trailing slashes trimmed from
`status_url`.

#### Scenario: Status link

- **WHEN** `status_url` is `https://monitor-nyc.example.ts.net:9109/`
- **THEN** `links` has one entry with `href`
  `https://monitor-nyc.example.ts.net:9109/#nyc-nas`

### Requirement: Routing key stays out of queues

The routing key SHALL be read from its `*_env` or `*_file` source when a
request is sent and SHALL be added to the body at that moment. A queued or
persisted body, `notification-state.json`, logs and errors SHALL NOT contain
the key.

#### Scenario: Disk queue

- **WHEN** a PagerDuty sink uses `queue: disk` and an event is queued
- **THEN** `notification-state.json` does not contain the routing key

#### Scenario: Rotated key

- **WHEN** the routing key file changes between two attempts of the same event
- **THEN** the second attempt sends the new key

#### Scenario: Key missing at send time

- **WHEN** the variable named by `routing_key_env` is empty at send time
- **THEN** the attempt is retried as a transient failure and the error
  names the sink and the variable, not its value

### Requirement: PagerDuty delivery policy

The PagerDuty sink SHALL apply the same retry, `Retry-After`, permanent-failure
and `max_age` rules as the webhook sink, and SHALL count `2xx` (PagerDuty
answers `202`) as delivered. A `400` SHALL be permanent. A delivery error
SHALL NOT include the routing key.

#### Scenario: Accepted

- **WHEN** PagerDuty answers `202`
- **THEN** the event is delivered and counted in `tailwatch_notify_sent_total`

#### Scenario: Rate limit

- **WHEN** PagerDuty answers `429`
- **THEN** the sink retries the same body after the backoff, honoring
  `Retry-After` when present

#### Scenario: Bad request

- **WHEN** PagerDuty answers `400`
- **THEN** tail-watch does not retry and increments
  `tailwatch_notify_dropped_total{reason="permanent"}`

#### Scenario: Server error

- **WHEN** PagerDuty answers `503`
- **THEN** the sink retries the same body

#### Scenario: Key stays out of the error

- **WHEN** a request fails with a transport error
- **THEN** the logged error contains the scheme and host and not the routing key

### Requirement: Notify-test opens and resolves an alert

`notify-test` against a PagerDuty sink SHALL send a `trigger` with
`payload.severity` `info`, `dedup_key` `tail-watch-test/<collector name>`
and a summary that says it is a tail-watch test, and, once that is accepted,
SHALL send a `resolve` for the same `dedup_key`. It SHALL report success only
when both requests answer `2xx`.

#### Scenario: Both accepted

- **WHEN** PagerDuty answers `202` to both requests
- **THEN** notify-test prints `202` for the sink and exits 0

#### Scenario: Trigger rejected

- **WHEN** PagerDuty answers `400` to the trigger
- **THEN** notify-test prints `400` for the sink, sends no resolve, and exits 1

#### Scenario: Resolve fails

- **WHEN** the trigger is accepted and the resolve is rejected
- **THEN** notify-test prints an error naming the resolve and the alert key
  `tail-watch-test/<collector name>`, and exits 1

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
