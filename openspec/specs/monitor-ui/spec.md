# monitor-ui Specification

## Purpose

Gives an operator a small browser page, served by the collector itself, to see every
monitor and to add, edit and delete the ones created through the UI.

## Requirements

### Requirement: UI availability

The collector SHALL serve the monitor UI at `/ui/` only when the UI is on, and SHALL
serve `/` as the prober status page whether or not it is on. When the UI is off,
requests under `/ui/` and `/api/v1/` SHALL return 404 and change nothing. The UI SHALL be
part of the binary and SHALL NOT load scripts, styles, fonts or other resources from any
other origin.

#### Scenario: UI off

- **WHEN** the collector runs without `--ui` and `collector.ui` unset
- **THEN** `GET /ui/` and `POST /api/v1/targets` return 404, and `GET /` still returns
  the status page

#### Scenario: UI on

- **WHEN** the collector runs with `--ui` and a `state_dir`
- **THEN** `GET /ui/` returns the page and `GET /` still returns the status page

#### Scenario: No external requests

- **WHEN** the page is loaded
- **THEN** every request the page makes goes to the collector's own origin

### Requirement: UI response headers

When the UI is on, responses under `/ui/` SHALL send a `Content-Security-Policy` that
permits only
same-origin resources (`default-src 'self'; base-uri 'none'; form-action 'self';
frame-ancestors 'none'`), `X-Content-Type-Options: nosniff` and `Cache-Control: no-cache`.

#### Scenario: Page headers

- **WHEN** `GET /ui/` is served with the UI on
- **THEN** the response carries that `Content-Security-Policy`,
  `X-Content-Type-Options: nosniff` and `Cache-Control: no-cache`

### Requirement: Monitor list

The page SHALL list every monitor with its name, address, site, routing, checks, source
and current alert state, and SHALL refresh the list without a page reload. The routing
column SHALL show the route name and its severity, or the severity alone with "all sinks"
for an unrouted monitor. YAML monitors SHALL be shown as read-only, with no edit or
delete control.

#### Scenario: State updates

- **WHEN** a listed monitor goes `DOWN`
- **THEN** its row shows `DOWN` without the operator reloading the page

#### Scenario: YAML monitor is read-only

- **WHEN** a monitor has `source: config`
- **THEN** its row has no edit or delete control and is marked as coming from the config
  file

#### Scenario: Routing column

- **WHEN** monitor `pg-primary` names route `db-team` (`page`) and `nyc-printer` has
  `severity: warn` and no route
- **THEN** `pg-primary`'s row shows `db-team` and `page`, and `nyc-printer`'s row shows
  `warn` and "all sinks"

### Requirement: Add and edit form

The page SHALL provide a form to add a monitor and to edit a UI-created one, covering
`name`, `addr`, `site`, routing (a `route`, or a `severity` with no route), `parent`,
`network`, `insecure_tls`, `checks`, `interval`, `timeout`, `fail_threshold`,
`recover_threshold`, `flap_limit` and `flap_window`. The name field SHALL be read-only
when editing. Server validation errors SHALL be shown next to the field they name.

#### Scenario: Validation error shown per field

- **WHEN** the operator submits a TCP row with port `70000`
- **THEN** the form shows the server's error on that row and creates nothing

#### Scenario: Name is fixed on edit

- **WHEN** the operator edits an existing UI-created monitor
- **THEN** the name field cannot be changed

### Requirement: Parent field choices

The form's parent field SHALL offer only monitors that have exactly one `icmp` or one
`tsping` check.

#### Scenario: Only reachability monitors offered as parent

- **WHEN** monitor `lab-router` has the single check `icmp`, `lab-nas` has `tcp:445`,
  and the operator opens the form to add a monitor
- **THEN** the parent field offers `lab-router` and does not offer `lab-nas`

### Requirement: Check rows

The `checks` field SHALL be a list of check rows, not text in the check syntax. The list
SHALL start empty when the form opens to add a monitor. The operator SHALL add a row with
an "Add check" control and remove any row with its own control. A row SHALL have a type of
ICMP, TSPing, TCP, TLS, Node key expiry or HTTP, except a Custom row (see "Check rows
when editing"). A TCP row and a TLS row SHALL each have a port.

#### Scenario: Form opens with no checks

- **WHEN** the operator opens the form to add a monitor
- **THEN** the checks list has no rows and an "Add check" control

#### Scenario: Remove a row

- **WHEN** the operator adds two rows and removes the first
- **THEN** only the second remains and is the one sent

### Requirement: HTTP check rows

An HTTP row SHALL have a scheme (`http` or `https`), an optional port, a path and an
optional text the body must contain, and its host SHALL be taken from the address field
when the form is submitted, with an IPv6 address in brackets.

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

### Requirement: Expiry window and severity rows

A TLS row and a Node key expiry row SHALL each have an optional expiry window and a
severity of monitor severity, `warn` or `page`. On submit, a TLS or Node key expiry
severity with no window SHALL be sent as window `7d`.

#### Scenario: TLS row with a window and a severity

- **WHEN** the operator adds a TLS row with port `443`, window `14d` and severity
  `warn`, and another with port `443`, window `3d` and severity `page`
- **THEN** the form sends `tls:443|14d|warn` and `tls:443|3d|page`

#### Scenario: TLS severity without a window

- **WHEN** the operator adds a TLS row with port `443`, no window and severity `warn`
- **THEN** the form sends `tls:443|7d|warn`

#### Scenario: Node key expiry row with a window and a severity

- **WHEN** the operator adds a Node key expiry row with window `14d` and severity
  `warn`, and another with no window and severity `page`
- **THEN** the form sends `key-expiry:14d|warn` and `key-expiry:7d|page`

#### Scenario: Invalid TLS window reported on its row

- **WHEN** the operator saves a TLS row with port `443` and window `2w`
- **THEN** the server's invalid TLS window error is shown on that row and nothing is
  saved

### Requirement: Check rows on submit

On submit the form SHALL send each row, in order and without dropping any, as the
existing check string (`icmp`, `tsping`, `tcp:<port>`,
`tls:<port>[|<window>[|<severity>]]`, `key-expiry[:<window>[|<severity>]]`,
`http:<url>[|<text>]`). The form SHALL NOT reject an empty list itself: the server's
validation SHALL decide. A server error that carries a row index SHALL be shown on that
row, and one without an index SHALL be shown with the list.

#### Scenario: Empty checks fail, then a check succeeds

- **WHEN** the operator fills name and address, saves with no rows, then adds a TCP row
  with port `445` and saves
- **THEN** the first save creates nothing and shows the server's "checks must not be
  empty" message with the list, and the second save creates the monitor with `tcp:445`

#### Scenario: Incomplete row is reported on its row

- **WHEN** the operator adds an ICMP row and a TCP row with no port and saves
- **THEN** the error is shown on the second row and the first row is unmarked

### Requirement: Check rows when editing

When editing, the form SHALL show the monitor's existing check strings as rows. A string
that no row type can express, or an HTTP string whose host is not the address, SHALL be
shown as a Custom row holding the raw string and SHALL be sent unchanged.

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

### Requirement: Delete confirmation

Deleting from the page SHALL ask the operator to confirm. When the monitor is `DOWN`,
the confirmation SHALL say that deleting it closes its open incident.

#### Scenario: Confirm deleting a down monitor

- **WHEN** the operator deletes a monitor that is `DOWN`
- **THEN** the page states that its open incident will be closed and deletes only after
  confirmation

#### Scenario: Cancelled delete

- **WHEN** the operator cancels the confirmation
- **THEN** the monitor is unchanged

### Requirement: Address suggestions

The add and edit form SHALL offer the peers from the peer list as suggestions for the
address field. A suggestion SHALL show the peer's Tailscale IP, tags and online state so
the operator can tell peers apart. The suggestions SHALL be fetched when the form opens,
and free-text entry SHALL always remain possible: an empty list, an unseeded list, or a
failed fetch SHALL NOT block, change or delay submitting an address the operator typed.

#### Scenario: Suggestion shows what distinguishes peers

- **WHEN** two peers are offered
- **THEN** each suggestion shows its Tailscale IP, its tags and whether it is online

#### Scenario: Empty or unseeded list

- **WHEN** the peer list is empty or `seeded` is false
- **THEN** the form shows no suggestions and the operator can type any address and
  submit it

#### Scenario: Peer list cannot be fetched

- **WHEN** the request for the peer list fails
- **THEN** the form still opens, no error blocks it, and a typed address is submitted as
  usual

### Requirement: Choosing an address suggestion

Choosing a suggestion SHALL fill the address field with the peer's `name`, or with its
first Tailscale IP when the peer has no name, and SHALL also fill the name field with that
same value when the name field is empty or still holds a value the suggestions filled
earlier. A name the operator typed SHALL NOT be overwritten, and the name field of an
existing monitor SHALL NOT change.

#### Scenario: Pick a peer

- **WHEN** the operator opens the form and chooses the suggestion `lab-nas`
- **THEN** the address field holds `lab-nas` and the name field holds `lab-nas`

#### Scenario: Typed name is kept

- **WHEN** the operator types the name `nas` and then chooses the suggestion `lab-nas`
- **THEN** the address field holds `lab-nas` and the name field still holds `nas`

#### Scenario: Another suggestion replaces a filled name

- **WHEN** the operator chooses `lab-nas` and then chooses `nyc-router`
- **THEN** both fields hold `nyc-router`

#### Scenario: Editing keeps the name

- **WHEN** the operator edits an existing monitor and chooses a suggestion
- **THEN** the address field changes and the name field does not

### Requirement: Subnet router hint

When the typed address is an IP address that falls inside the `routes` of a peer, the
form SHALL show which peer handles it. The parent field SHALL be unchanged by
suggestions.

#### Scenario: Address behind a subnet router

- **WHEN** the operator types `10.20.0.50` and `nyc-router` is primary for `10.20.0.0/16`
- **THEN** the form shows that `nyc-router` handles that address, and the parent field
  is not changed

#### Scenario: Address handled by no peer

- **WHEN** the operator types `192.168.99.1` and no peer routes it
- **THEN** the form shows no handling peer

### Requirement: Probe-gated save

Before saving from the add or edit form, the page SHALL send the definition to
`POST /api/v1/probe`. When every check is `ok`, the page SHALL save without further
confirmation. When any check is not `ok`, the page SHALL ask the operator to confirm,
listing each failing check with its error, and SHALL save only on confirmation;
declining SHALL return to the form with every value intact and the rows of the failing
checks marked. The gate SHALL apply equally to adding and to editing a monitor.

#### Scenario: Passing probe saves immediately

- **WHEN** the operator saves a new monitor whose checks all pass the probe
- **THEN** the monitor is created with no extra confirmation and the list shows it

#### Scenario: Failing probe asks to confirm

- **WHEN** the probe reports `tcp:443` with `connection refused`
- **THEN** the page asks to confirm, naming `tcp:443` and its error, and saves only
  after the operator confirms

#### Scenario: Declining returns to the form

- **WHEN** the operator declines the confirmation
- **THEN** nothing is saved, the form keeps every entered value, and the row of the
  failing check is marked

#### Scenario: Edit is gated too

- **WHEN** the operator edits a UI-created monitor so its check would fail and saves
- **THEN** the same confirmation appears and the replace happens only after it

### Requirement: Probe-gated save errors

A static validation failure from the probe SHALL be shown as field and row errors and
SHALL save nothing, as a failed save does today. When the probe call itself cannot be
made or fails, the page SHALL show that error and SHALL save nothing.

#### Scenario: Invalid definition shows field errors

- **WHEN** the probe answers 422 for a TCP row with port `70000`
- **THEN** the error is shown on that row, no confirmation is offered, and nothing is
  saved

#### Scenario: Probe unreachable

- **WHEN** the probe request itself fails
- **THEN** the page shows the error and saves nothing

### Requirement: Check control probes

The form's check control SHALL send the definition to `POST /api/v1/probe` and show
the per-check results, each check with its outcome and latency, rather than only
whether the definition is well-formed. The results shown SHALL NOT block saving: they
inform, and the save gate decides.

#### Scenario: Check shows per-check results

- **WHEN** the operator uses the check control on a definition with `icmp` and
  `tcp:443`, `icmp` passing and `tcp:443` refused
- **THEN** the form shows `icmp` as passing with its latency and `tcp:443` as failing
  with `connection refused`

### Requirement: Route picker

The form's routing field SHALL be one control offering every route, YAML and UI, and
two unrouted choices, `page` and `warn`, which send to every sink. Each route option SHALL
show the route's name, severity and sink names. Choosing a route SHALL send `route` and no
`severity`; choosing an unrouted choice SHALL send `severity` and no `route`.

#### Scenario: Route option shows its destinations

- **WHEN** route `db-team` has severity `page` and sinks `pagerduty` and `ops-slack`
- **THEN** its option shows `db-team`, `page`, `pagerduty` and `ops-slack`

#### Scenario: Choosing a route

- **WHEN** the operator chooses `db-team` and saves
- **THEN** the definition sent has `route: db-team` and no `severity`

### Requirement: Route picker selection and fallback

When the form opens to add a monitor, the unrouted `page` choice SHALL be selected. When
editing, the monitor's stored route or severity SHALL be selected. If the routes cannot be
fetched, the unrouted choices SHALL still be offered and the form SHALL still save.

#### Scenario: Routes unavailable

- **WHEN** the request for routes fails
- **THEN** the routing field offers `page` and `warn` and the monitor can be saved

### Requirement: Severity explanation

The form SHALL explain, next to the routing field and without the operator opening
anything, what each severity means: `page` is for failures someone must act on now,
reaches sinks that accept page events, and carries a Slack mention when one is
configured; `warn` is for failures that should be seen but never wake anyone, and is
dropped by sinks whose `min_severity` is `page`. It SHALL also say that flapping is always
sent as `warn`, and that a recovery goes wherever its down went.

#### Scenario: Explanation visible

- **WHEN** the operator opens the add form
- **THEN** the text describing `page` and `warn` is shown beside the routing field

### Requirement: Routing preview in the form

The form SHALL show, for the current values, where a `target.down` and a
`target.flapping` would be sent, using `POST /api/v1/route-preview`. Each sink SHALL be
shown as sent, dropped with the reason in words (for example "not in route", "filtered by
site", "below this sink's minimum severity"), or unknown. The preview SHALL update when the
routing field, site, name or address changes, without the operator saving.

#### Scenario: Preview names a dropped sink

- **WHEN** the operator picks route `db-team` (`[pagerduty, ops-slack]`) for a monitor
  in site `lab`, and `pagerduty` matches only site `nyc`
- **THEN** the preview shows `ops-slack` as sent and `pagerduty` as filtered by site

#### Scenario: Preview follows edits

- **WHEN** the operator changes the site from `lab` to `nyc`
- **THEN** the preview updates and shows `pagerduty` as sent

### Requirement: Routing preview is advisory

When every sink drops the `target.down`, the form SHALL warn that this monitor's outage
would notify no one. The preview SHALL inform only: it SHALL NOT block or change saving,
and a failed preview SHALL NOT block the form.

#### Scenario: Nobody would be told

- **WHEN** every sink would drop the monitor's `target.down`
- **THEN** the form shows a warning that this monitor's outage would notify no one, and
  saving is still possible

### Requirement: Routes page

The UI SHALL provide a Routes page, reachable from the monitor page, that lists every
sink read-only with its name, type and filters, and every route with its name, severity,
sinks, mention, source and the monitors that use it. A route with `missing_sinks` SHALL
show those sinks as missing. YAML routes SHALL be read-only. The page SHALL say that
sinks are defined in the config file.

#### Scenario: YAML route is read-only

- **WHEN** a route has `source: config`
- **THEN** it has no edit or delete control and is marked as coming from the config file

#### Scenario: Missing sink shown

- **WHEN** a UI route reports `missing_sinks: ["db-hook"]`
- **THEN** its row marks `db-hook` as missing from the config

### Requirement: Route editing on the Routes page

The Routes page SHALL let the operator add a UI route, edit one (the name fixed), and
delete one, choosing sinks from the configured sink names. Server validation errors SHALL
be shown next to the field they name. Deleting SHALL ask to confirm; a refused delete
SHALL show the monitors that still use the route.

#### Scenario: Add a route

- **WHEN** the operator adds route `db-team` with severity `page` and sink `db-hook`
- **THEN** the route is created and appears as an option in the monitor form's routing
  field

#### Scenario: Route in use cannot be deleted

- **WHEN** the operator deletes `db-team` while `pg-primary` uses it
- **THEN** the page shows that `pg-primary` still uses it and the route remains

### Requirement: Role-aware controls

When the UI loads, it SHALL request `GET /api/v1/me` and adapt to the `role` it returns.
For `editor` the UI SHALL behave as it does with authorization off. For `viewer` it SHALL
list monitors, routes and sinks and SHALL hide or disable Add, Edit, Delete and Save
controls on monitors and routes. The UI SHALL show the caller's login, or node name for
a tagged node, and role.

#### Scenario: Viewer sees a read-only list

- **WHEN** a `viewer` opens the UI
- **THEN** the monitor list shows and there is no Add control

#### Scenario: Editor unchanged

- **WHEN** an `editor` opens the UI
- **THEN** Add, Edit and Delete work as with authorization off

### Requirement: UI without a role

For an empty role the UI SHALL show a message that the tailnet policy has not granted
this user a role, or, when `identified` is false, that the caller could not be
identified, and SHALL show no monitor data. While the role is empty, or a request for it
failed, the UI SHALL ask again on its refresh interval and SHALL NOT treat a failed
request as an empty role.

#### Scenario: No role

- **WHEN** a caller with no role opens the UI
- **THEN** the page shows that no role was granted and lists no monitors

### Requirement: Refused writes name the missing role

When authorization is on, a write the role check refuses with 403 SHALL be shown as an
error naming the missing role.

#### Scenario: Server refusal shown

- **WHEN** an `editor`'s save is refused with 403 because the policy changed
- **THEN** the form shows an error naming the missing role and the monitor is not saved

### Requirement: Degradation status in monitor list

When a monitor has an active degradation condition (`path_relayed` or
`latency_spike`), `GET /api/v1/targets` SHALL include a `degraded` array
describing each active condition, and the monitor list SHALL display a
`Degraded` badge and summary line for the monitor without changing its alert
state badge.

#### Scenario: Active relay warning shown beside UP state

- **WHEN** monitor `nyc-router` is `UP` and has an active `path_relayed`
  condition from `direct` to `derp` region `nyc`
- **THEN** `GET /api/v1/targets` includes `"degraded"` with `"reason": "path_relayed"`,
  and the monitor row keeps the `UP` state badge while showing a `Degraded`
  badge and `direct → derp (nyc)` note

#### Scenario: No degraded field when clear

- **WHEN** a monitor has no active degradation conditions
- **THEN** `GET /api/v1/targets` omits `degraded` for that monitor and the row
  shows no `Degraded` badge

### Requirement: Degradation overrides in monitor form

The monitor create/edit form SHALL provide optional `degrade` controls
(`enabled`, `threshold`, `latency_ratio`, `latency_floor`) persisted on UI
monitors in `targets.json`. Blank fields SHALL omit the override so
`defaults.degrade` applies.

#### Scenario: Create monitor with degrade override

- **WHEN** the operator enables degradation warnings with threshold `5` in the
  monitor form and saves
- **THEN** the monitor is saved with `degrade.enabled: true` and
  `degrade.threshold: 5`, and the live tracker applies those settings

#### Scenario: Default mode leaves override unset

- **WHEN** the operator leaves degradation fields at default/blank
- **THEN** `degrade` is omitted from the saved entry and the monitor inherits
  `defaults.degrade`
