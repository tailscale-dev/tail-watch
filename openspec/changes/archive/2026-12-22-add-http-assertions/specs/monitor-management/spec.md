## MODIFIED Requirements

### Requirement: Dynamic monitor store

When the UI is on, the collector SHALL persist monitors created through the API
("dynamic monitors") in `targets.json` inside `collector.state_dir`, using the same
field names as a YAML target (`name`, `addr`, `site`, `severity`, `route`, `parent`,
`insecure_tls`, `http_headers`, `interval`, `timeout`, `fail_threshold`,
`recover_threshold`, `flap_limit`, `flap_window`, `network`, `checks`). The file SHALL
be replaced atomically on every change and SHALL NOT be readable by group or others.

#### Scenario: Dynamic monitors survive a restart

- **WHEN** a monitor `lab-nas` is added through the API and the collector restarts
- **THEN** `lab-nas` is registered again and checked without further action

#### Scenario: Open incident survives a restart

- **WHEN** dynamic monitor `lab-nas` has an open incident and the collector restarts
- **THEN** the incident is restored and no second page is sent, as for a YAML target

## ADDED Requirements

### Requirement: HTTP options through the API

The monitor API SHALL accept and return `http_headers` as an object of header name to
value, for UI and YAML monitors alike, and SHALL validate it and the `http:` check
options as the config file does. `POST /api/v1/probe` SHALL run each `http:` check with
its status set, method and the definition's headers.

#### Scenario: Probe uses the expected status and headers

- **WHEN** `POST /api/v1/probe` sends `http_headers: {X-Tail-Watch-Probe: demo}` and the
  check `http:status=401 https://10.20.0.50/` and the server answers `401` to that header
- **THEN** the probe reports the check `ok`

#### Scenario: Rejected header reported on the field

- **WHEN** `POST /api/v1/targets` sends `http_headers: {Cookie: a=b}`
- **THEN** the response is 422 with an error for field `http_headers` that does not
  contain `a=b`, and nothing is saved

### Requirement: HTTP header values hidden from viewers

When `collector.authorization` is set, `GET /api/v1/targets` SHALL return each
`http_headers` name with the value `[redacted]`, in the monitor view and in its
`definition`, to a caller whose role is not `editor`. An `editor`, and every caller when
authorization is off, SHALL receive the values. A header value equal to `[redacted]`
SHALL be refused, so the placeholder is never saved.

#### Scenario: Viewer sees header names only

- **WHEN** authorization is on and a caller with role `viewer` requests
  `GET /api/v1/targets` for a monitor with `http_headers: {X-Tail-Watch-Probe: demo}`
- **THEN** the response lists `X-Tail-Watch-Probe` with the value `[redacted]` and does
  not contain `demo`

#### Scenario: Editor sees header values

- **WHEN** authorization is on and a caller with role `editor` requests the same list
- **THEN** the response lists `X-Tail-Watch-Probe` with the value `demo`

#### Scenario: Placeholder value refused

- **WHEN** `PUT /api/v1/targets/web` sends `http_headers: {X-Tail-Watch-Probe: "[redacted]"}`
- **THEN** the response is 422 with an error for field `http_headers`, and the stored
  definition is unchanged
