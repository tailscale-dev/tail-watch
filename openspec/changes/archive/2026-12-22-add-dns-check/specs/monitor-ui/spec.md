# Delta for monitor-ui

## MODIFIED Requirements

### Requirement: Check rows

The `checks` field SHALL be a list of check rows, not text in the check syntax. The list
SHALL start empty when the form opens to add a monitor. The operator SHALL add a row with
an "Add check" control and remove any row with its own control. A row SHALL have a type of
ICMP, TSPing, TCP, TLS, Node key expiry, DNS lookup or HTTP, except a Custom row (see
"Check rows when editing"). A TCP row and a TLS row SHALL each have a port.

#### Scenario: Form opens with no checks

- **WHEN** the operator opens the form to add a monitor
- **THEN** the checks list has no rows and an "Add check" control

#### Scenario: Remove a row

- **WHEN** the operator adds two rows and removes the first
- **THEN** only the second remains and is the one sent

### Requirement: Check rows on submit

On submit the form SHALL send each row, in order and without dropping any, as the
existing check string (`icmp`, `tsping`, `tcp:<port>`,
`tls:<port>[|<window>[|<severity>]]`, `key-expiry[:<window>[|<severity>]]`,
`dns:<name>[|<type>[|<expect>]]`, `http:<url>[|<text>]`). The form SHALL NOT reject an
empty list itself: the server's validation SHALL decide. A server error that carries a
row index SHALL be shown on that row, and one without an index SHALL be shown with the
list.

#### Scenario: Empty checks fail, then a check succeeds

- **WHEN** the operator fills name and address, saves with no rows, then adds a TCP row
  with port `445` and saves
- **THEN** the first save creates nothing and shows the server's "checks must not be
  empty" message with the list, and the second save creates the monitor with `tcp:445`

#### Scenario: Incomplete row is reported on its row

- **WHEN** the operator adds an ICMP row and a TCP row with no port and saves
- **THEN** the error is shown on the second row and the first row is unmarked

## ADDED Requirements

### Requirement: DNS check rows

A DNS lookup row SHALL have a name, a record type of `A` or `AAAA` (default `A`) and an
optional expected address, and the resolver SHALL be the address field. On submit the
row SHALL send `dns:<name>`, adding `|<type>` when the type is `AAAA` or an expected
address is set, and `|<expect>` when one is set. When editing, a stored `dns:` string
that a DNS lookup row would send back unchanged SHALL be shown as that row, and any
other `dns:` string SHALL be a Custom row.

#### Scenario: DNS row with defaults

- **WHEN** the operator adds a DNS lookup row with name `nas.corp.example`, type `A`
  and no expected address
- **THEN** the form sends `dns:nas.corp.example`

#### Scenario: DNS row with a type and an expected address

- **WHEN** the operator adds a DNS lookup row with name `nas.corp.example`, type `A`
  and expected address `10.20.0.50`, and another with type `AAAA` and no expected
  address
- **THEN** the form sends `dns:nas.corp.example|A|10.20.0.50` and
  `dns:nas.corp.example|AAAA`

#### Scenario: Edit shows a DNS row

- **WHEN** the operator edits a monitor stored with `dns:nas.corp.example|AAAA|fd00::50`
- **THEN** the form shows a DNS lookup row with name `nas.corp.example`, type `AAAA`
  and expected address `fd00::50`, and sends the same string

#### Scenario: Strings a row would rewrite are kept as Custom rows

- **WHEN** the operator edits a monitor stored with `dns:nas.corp.example|aaaa` and
  `dns:nas.corp.example|A`
- **THEN** the form shows two Custom rows holding those strings and sends them unchanged
