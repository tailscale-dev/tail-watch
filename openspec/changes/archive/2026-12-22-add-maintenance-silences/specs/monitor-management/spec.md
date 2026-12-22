## MODIFIED Requirements

### Requirement: Write audit log

The collector SHALL log every create, replace and delete, accepted or refused, at info
level with the operation, the monitor name, the outcome, the caller's remote address
and the verified identity fields defined by `ui-authorization`. Silence writes SHALL be
logged the same way as `silence write`, with op `silence.create` or `silence.delete` and
the target name.

#### Scenario: Accepted write is logged

- **WHEN** a monitor is created from `100.64.0.7`
- **THEN** a log line records the create, the name and `100.64.0.7`

#### Scenario: Identity in the log

- **WHEN** a monitor is created by a user whose device tailscaled resolves
- **THEN** the log line also carries that user and node

#### Scenario: Silence write is logged

- **WHEN** an editor silences `web`
- **THEN** a `silence write` line records op `silence.create`, target `web`, the outcome
  and the caller

### Requirement: Cross-site request rejection

A request that changes a monitor, a route or a silence SHALL carry `Content-Type:
application/json`; any other type SHALL return 415. A request whose `Origin` header names
a host different from its `Host` header SHALL return 403. Both checks SHALL run before the
authorization decision and before any change.

#### Scenario: Form post from another site

- **WHEN** a browser submits a cross-site HTML form to `POST /api/v1/targets`
- **THEN** the response is 415 and nothing changes

#### Scenario: Mismatched origin

- **WHEN** a `POST` carries `Origin: https://example.com` and `Host: tail-watch:9109`
- **THEN** the response is 403 and nothing changes

#### Scenario: Cross-site silence

- **WHEN** a `DELETE /api/v1/silences/web` carries `Origin: https://example.com`
- **THEN** the response is 403 and the silence stays
