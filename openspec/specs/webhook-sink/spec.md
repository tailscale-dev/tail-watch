# webhook-sink Specification

## Purpose

Defines how tail-watch delivers events to a generic HTTP receiver: request format,
HMAC signing compatible with Tailscale's own webhooks, retry and expiry policy,
and the optional batched mode for rate-limited receivers.

## Requirements

### Requirement: Webhook sink configuration

A sink with `type: webhook` SHALL require exactly one of `url_env`, `url_file` or
`url_setec`, and SHALL accept at most one of `secret_env`, `secret_file` or
`secret_setec` (HMAC key), `headers_env` (map of header name to environment variable
name) and `headers_setec` (map of header name to setec secret name), `max_age`
(default `1h`), `batch` (default `false`), `group_wait` (default `10s`) and
`max_batch` (default `100`), plus the shared routing and queue keys.

#### Scenario: Both URL sources

- **WHEN** a webhook sink sets both `url_env` and `url_file`
- **THEN** config loading fails with an error naming the sink

#### Scenario: URL from setec

- **WHEN** a webhook sink sets `url_setec: ops-url` and `collector.setec.server`
- **THEN** the sink posts to the URL stored in setec under `ops-url`

#### Scenario: Header from setec

- **WHEN** a webhook sink sets `headers_setec: {Authorization: ops-auth}`
- **THEN** each request carries `Authorization` with the value stored in setec

#### Scenario: No signing secret

- **WHEN** a webhook sink has none of `secret_env`, `secret_file` or `secret_setec`
- **THEN** tail-watch starts, logs a warning that the sink is unsigned, and sends
  requests without a `Tail-Watch-Signature` header

### Requirement: Webhook header sources do not overlap

A header name SHALL NOT appear in both `headers_env` and `headers_setec`.

#### Scenario: Header in both maps

- **WHEN** a webhook sink names `Authorization` in both `headers_env` and
  `headers_setec`
- **THEN** config loading fails with an error naming the sink and header

### Requirement: Sink names

Sink names SHALL be unique, match `[A-Za-z0-9._-]+`, and not be `incidents`,
`intake` or `state`.

#### Scenario: Reserved or repeated sink name

- **WHEN** a sink is named `state`, or two sinks share the name `ops`
- **THEN** config loading fails with an error naming the sink

### Requirement: Webhook request format

Each delivery SHALL be an HTTP `POST` to the sink URL with
`Content-Type: application/json`, `User-Agent: tail-watch/<version>`, the headers
from `headers_env`, and a body holding exactly one event payload. It SHALL set
`Tail-Watch-Event-Id: <id>`. It SHALL NOT follow redirects. Each request SHALL time
out after 10s.

#### Scenario: Single event

- **WHEN** a `target.down` is delivered to a non-batched webhook sink
- **THEN** the receiver gets one POST whose body is that event's JSON payload
  and whose `Tail-Watch-Event-Id` equals the payload `id`

#### Scenario: Extra auth header

- **WHEN** `headers_env: {Authorization: OPS_WEBHOOK_AUTH}` is set and
  `OPS_WEBHOOK_AUTH=Bearer abc`
- **THEN** each request carries `Authorization: Bearer abc`

### Requirement: Request signing

When the sink has a secret, each request SHALL carry
`Tail-Watch-Signature: t=<unix seconds>,v1=<hex>`, where `v1` is the lowercase hex
HMAC-SHA256, keyed by the secret, of the string `<t>.<body>`. `t` SHALL be the
time of that attempt, so a retry carries a fresh `t` over identical body bytes.

#### Scenario: Receiver verifies

- **WHEN** a receiver computes HMAC-SHA256 with the shared secret over
  `<t>.<body>` from the request
- **THEN** the result equals the `v1` value

#### Scenario: Wrong secret

- **WHEN** a receiver verifies with a different secret
- **THEN** the computed value differs from `v1`

#### Scenario: Independent signing vector

- **WHEN** signing a fixed timestamp and exact body with a fixed key
- **THEN** the signature equals a fixture computed independently of the sender's
  signing helper, and changing either timestamp or body changes the signature

### Requirement: Delivery result handling

A `2xx` response SHALL mark the event delivered. `408`, `429`, `5xx`, network
errors and timeouts SHALL be retried with increasing delay, capped at 5
minutes between attempts. On `429` with a `Retry-After` header (seconds or
HTTP date), the next attempt SHALL wait at least that long, capped at 5
minutes. Any other status, including `3xx` and other `4xx`, SHALL be a
permanent failure: logged once, counted, and not retried.

#### Scenario: Server error then success

- **WHEN** the receiver answers `500` then `200`
- **THEN** tail-watch sends the event twice and marks it delivered

#### Scenario: Rate limited

- **WHEN** the receiver answers `429` with `Retry-After: 30`
- **THEN** the next attempt is sent no sooner than 30 seconds later

#### Scenario: Bad request

- **WHEN** the receiver answers `400`
- **THEN** tail-watch does not retry, logs the failure once, and increments
  `tailwatch_notify_dropped_total{reason="permanent"}`

### Requirement: Webhook event expiry

An event older than the sink's `max_age` at the time of an attempt SHALL be
dropped and counted as expired instead of sent.

#### Scenario: Expired while retrying

- **WHEN** a receiver keeps answering `503` past the event's `max_age`
- **THEN** the event is dropped and counted with reason `expired`

### Requirement: Batched mode

With `batch: true`, the sink SHALL start a window on the first queued event
and send when `group_wait` elapses or `max_batch` events are waiting,
whichever comes first. The body SHALL be
`{"version": 1, "batch_id": "bat_<id>", "events": [ ... ]}` where each element
is exactly a single-event payload, in queue order. A `target.down` and its
`target.recovered` in the same window SHALL both be sent, in order.

#### Scenario: Large burst

- **WHEN** 250 events arrive within one `group_wait` window and `max_batch` is
  100
- **THEN** the receiver gets three batches of 100, 100 and 50 events, in
  order

#### Scenario: Blip inside a window

- **WHEN** `nyc-nas` goes down and recovers inside one window
- **THEN** the batch holds both events, down before recovered

### Requirement: Batch delivery and retries

A batch request SHALL carry `Tail-Watch-Batch-Id` instead of
`Tail-Watch-Event-Id`, and `Tail-Watch-Signature` SHALL cover the whole body. A
retry SHALL resend identical body bytes and `batch_id` with a fresh signature.
Events arriving during retries SHALL go into the next batch. A permanent failure
SHALL drop the whole batch and count every event in it.

#### Scenario: Batch retry

- **WHEN** a batch POST receives `503` and is retried
- **THEN** the retry has the same body bytes and `Tail-Watch-Batch-Id`, and a
  `Tail-Watch-Signature` with a newer `t`
