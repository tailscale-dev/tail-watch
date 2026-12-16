## MODIFIED Requirements

### Requirement: Check syntax

Each entry in a target's `checks` list SHALL be one of: `icmp`; `tsping`;
`tcp:<port>`; `tls:<port>[|<window>[|<severity>]]`; `http:[<options> ]<url>[|<text>]`
where `<text>` must appear in the response body; `key-expiry[:<window>[|<severity>]]`;
or `dns:<name>[|<type>[|<expect>]]`. The config loader SHALL reject any other form,
including a `tls:` value that is not `tls:<port>` or a `key-expiry:` value with no
valid window.

#### Scenario: HTTP check with body match

- **WHEN** a target lists `"http:https://10.20.0.50:5001/|DSM"`
- **THEN** the check requests `https://10.20.0.50:5001/` and requires the body to
  contain `DSM`

#### Scenario: HTTP check with an expected status

- **WHEN** a target lists `"http:status=302 https://10.20.0.50:5001/"`
- **THEN** the check requests `https://10.20.0.50:5001/` and passes only on `302`

#### Scenario: TLS port check

- **WHEN** a target lists `tls:443`
- **THEN** the target loads and the check string is `tls:443`

#### Scenario: Phase 2 check type

- **WHEN** a target lists `tls:10.20.0.50:443`
- **THEN** loading fails with an error naming the target and the check

#### Scenario: DNS check

- **WHEN** a target lists `dns:nas.corp.example|AAAA|fd00::50`
- **THEN** the target loads and the check string is `dns:nas.corp.example|AAAA|fd00::50`

## ADDED Requirements

### Requirement: Target HTTP headers key

A target MAY set `http_headers`, a map of header name to value, in addition to the keys
of "Target definition". The map SHALL follow "HTTP request headers" and "HTTP header
restrictions" in `reachability-checks`.

#### Scenario: Target with HTTP headers

- **WHEN** a target sets `http_headers: {Accept: text/html}` and lists an `http:` check
- **THEN** the target loads and its `http:` checks send `Accept: text/html`
