## MODIFIED Requirements

### Requirement: Add and edit form

The page SHALL provide a form to add a monitor and to edit a UI-created one, covering
`name`, `addr`, `site`, routing (a `route`, or a `severity` with no route), `parent`,
`network`, `insecure_tls`, `http_headers`, `checks`, `interval`, `timeout`,
`fail_threshold`, `recover_threshold`, `flap_limit` and `flap_window`. The name field
SHALL be read-only when editing. Server validation errors SHALL be shown next to the
field they name.

#### Scenario: Validation error shown per field

- **WHEN** the operator submits a TCP row with port `70000`
- **THEN** the form shows the server's error on that row and creates nothing

#### Scenario: Name is fixed on edit

- **WHEN** the operator edits an existing UI-created monitor
- **THEN** the name field cannot be changed

### Requirement: HTTP check rows

An HTTP row SHALL have a scheme (`http` or `https`), an optional port, a path, an
optional text the body must contain, an optional expected status set and a method of
`GET` or `HEAD`, and its host SHALL be taken from the address field when the form is
submitted, with an IPv6 address in brackets.

#### Scenario: HTTP row takes its host from the address

- **WHEN** the address is `10.20.0.50` and the operator adds an HTTP row with scheme
  `https`, port `5001`, path `/` and text `DSM`
- **THEN** the form sends `http:https://10.20.0.50:5001/|DSM`

#### Scenario: HTTP host follows an address change

- **WHEN** the operator adds an HTTP row and then changes the address from `nas` to `nas2`
- **THEN** the form sends a URL whose host is `nas2`

#### Scenario: IPv6 address is bracketed

- **WHEN** the address is `fd7a:115c:a1e0::1` and the operator adds an HTTP row with path
  `/`
- **THEN** the form sends `http:http://[fd7a:115c:a1e0::1]/`

#### Scenario: HTTP row with expected status and HEAD

- **WHEN** the address is `10.20.0.50` and the operator adds an HTTP row with scheme
  `https`, path `/admin`, expected status `302,401` and method `HEAD`
- **THEN** the form sends `http:status=302,401 method=HEAD https://10.20.0.50/admin`

### Requirement: Check rows on submit

On submit the form SHALL send each row, in order and without dropping any, as the
existing check string (`icmp`, `tsping`, `tcp:<port>`,
`tls:<port>[|<window>[|<severity>]]`, `key-expiry[:<window>[|<severity>]]`,
`http:[status=<set> ][method=HEAD ]<url>[|<text>]`). The form SHALL NOT reject an empty
list itself: the server's validation SHALL decide. A server error that carries a row
index SHALL be shown on that row, and one without an index SHALL be shown with the list.

#### Scenario: Empty checks fail, then a check succeeds

- **WHEN** the operator fills name and address, saves with no rows, then adds a TCP row
  with port `445` and saves
- **THEN** the first save creates nothing and shows the server's "checks must not be
  empty" message with the list, and the second save creates the monitor with `tcp:445`

#### Scenario: Incomplete row is reported on its row

- **WHEN** the operator adds an ICMP row and a TCP row with no port and saves
- **THEN** the error is shown on the second row and the first row is unmarked

#### Scenario: HEAD with body text reported on its row

- **WHEN** the operator adds an HTTP row with method `HEAD` and text `ok` and saves
- **THEN** the server's error is shown on that row and nothing is saved

### Requirement: Check rows when editing

When editing, the form SHALL show the monitor's existing check strings as rows. A string
that no row type can express, or an HTTP string whose host is not the address, SHALL be
shown as a Custom row holding the raw string and SHALL be sent unchanged. An HTTP string
whose options are not `status=<set>` then `method=HEAD`, each optional and in that
order, SHALL be a Custom row.

#### Scenario: Edit shows rows

- **WHEN** the operator edits a monitor stored with `icmp`, `tcp:445` and
  `http:https://10.20.0.50:5001/|DSM` at address `10.20.0.50`
- **THEN** the form shows an ICMP row, a TCP row with port `445`, and an HTTP row with
  scheme `https`, port `5001`, path `/` and text `DSM`

#### Scenario: Edit shows a TLS row

- **WHEN** the operator edits a monitor whose stored check is `tls:443`
- **THEN** the form shows a TLS row with port `443` and sends `tls:443`

#### Scenario: Unparseable check kept as a Custom row

- **WHEN** the operator edits a monitor whose stored check is `snmp:1`
- **THEN** the form shows a Custom row holding `snmp:1` and sends it unchanged, and the
  server's error for it is shown on that row

#### Scenario: HTTP check for another host kept as a Custom row

- **WHEN** a stored check is `http:http://other.lab/` and the address is `nas.lab`
- **THEN** the form shows it as a Custom row, not as an HTTP row with a different host

#### Scenario: Edit shows TLS tiers

- **WHEN** the operator edits a monitor stored with `tls:443|14d|warn`
- **THEN** the form shows a TLS row with port `443`, window `14d` and severity `warn`

#### Scenario: Edit shows Node key expiry tiers

- **WHEN** the operator edits a monitor stored with `key-expiry` and `key-expiry:14d|warn`
- **THEN** the form shows a Node key expiry row with empty window and monitor severity,
  and a Node key expiry row with window `14d` and severity `warn`

#### Scenario: Edit shows HTTP options

- **WHEN** the operator edits a monitor stored with
  `http:status=401 method=HEAD https://10.20.0.50/admin` at address `10.20.0.50`
- **THEN** the form shows an HTTP row with expected status `401` and method `HEAD`, and
  sends the string unchanged

#### Scenario: Non-canonical HTTP options kept as a Custom row

- **WHEN** a stored check is `http:method=HEAD status=401 https://10.20.0.50/` or
  `http:method=GET https://10.20.0.50/`
- **THEN** the form shows it as a Custom row and sends it unchanged

## ADDED Requirements

### Requirement: HTTP headers field

The form SHALL have an HTTP headers field holding one `Name: value` line per header,
sent as the `http_headers` object and omitted when blank. Editing SHALL show the stored
headers one per line. A non-blank line with no `:` SHALL be shown as an error on the
field without sending a request.

#### Scenario: Headers round trip

- **WHEN** the operator enters `X-Tail-Watch-Probe: demo` and `Accept: text/html` and
  saves, then edits the monitor
- **THEN** the save sends `http_headers` with both entries and the edit form shows both
  lines

#### Scenario: Malformed header line

- **WHEN** the operator enters the line `X-Probe demo` and saves
- **THEN** the field shows an error and no request is sent
