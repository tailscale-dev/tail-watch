# Spec Delta

## MODIFIED Requirements

### Requirement: Secret handling

Sink URLs, PagerDuty routing keys, HMAC secrets, `headers_env` and `headers_setec`
values and the heartbeat URL SHALL come only from `*_env`, `*_file` or `*_setec` keys;
`*_file` and setec values SHALL be whitespace-trimmed. tail-watch SHALL fail at
startup when a referenced variable is unset or empty, file unreadable, or setec secret
missing or its server unreachable, and SHALL re-read the value at send time. Logs and
errors SHALL show a URL only as scheme and host followed by `/…`.

#### Scenario: Unset variable

- **WHEN** a sink sets `url_env: SLACK_WEBHOOK_URL` and the variable is unset
- **THEN** tail-watch exits non-zero naming the sink and the variable

#### Scenario: Missing setec secret

- **WHEN** a sink sets `url_setec: slack-url` and the server has no such secret
- **THEN** tail-watch exits non-zero naming the sink and `slack-url`

#### Scenario: Unset routing key variable

- **WHEN** a PagerDuty sink sets `routing_key_env: PD_ROUTING_KEY` and the
  variable is unset
- **THEN** tail-watch exits non-zero naming the sink and the variable

#### Scenario: Rotation needs no restart

- **WHEN** the file named by a sink's `url_file` is rewritten with a new URL
  while tail-watch runs
- **THEN** the next send uses the new value without a restart

#### Scenario: Redacted log

- **WHEN** delivery to `https://hooks.slack.com/services/T0/B0/xyz` fails
- **THEN** the log line shows `https://hooks.slack.com/…` and not the path

## ADDED Requirements

### Requirement: Body secrets stay out of storage

A secret sent in a request body rather than a header or URL (the PagerDuty routing
key) SHALL be added to the body at send time and SHALL NOT appear in a queued body,
in `notification-state.json`, in logs or in errors.

#### Scenario: Body secret not persisted

- **WHEN** a PagerDuty event is queued with `queue: disk`
- **THEN** the persisted body does not contain the routing key
