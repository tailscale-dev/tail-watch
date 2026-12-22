# collector-config Specification

## Purpose

Defines the single YAML file that configures a tail-watch collector: its listener,
per-check defaults, and the targets it polls, plus how invalid configs are
rejected before any check runs.

## Requirements

### Requirement: Config file location

The collector SHALL read its config from the path given by the `--config` flag,
falling back to the `TAIL_WATCH_CONFIG` environment variable, falling back to
`/etc/tail-watch/tail-watch.yaml`.

#### Scenario: Flag overrides environment

- **WHEN** `TAIL_WATCH_CONFIG=/a.yaml` is set and tail-watch runs with `--config /b.yaml`
- **THEN** the collector loads `/b.yaml`

#### Scenario: Missing file

- **WHEN** the resolved config path does not exist
- **THEN** tail-watch exits non-zero with an error naming the path, before contacting
  tailscaled

### Requirement: Collector section

The `collector` section SHALL accept `listen` (host:port for the HTTP server,
default `127.0.0.1:9109`), `state_dir` (optional directory path), `ui` (boolean,
default `false`), `local_only` (boolean, default `false`) and `setec` (a
mapping with `server` and `poll_interval`, defined by `setec-secrets`). The `--listen` flag SHALL
override `collector.listen`. The `--ui` flag SHALL override `collector.ui`, and
`--ui=false` SHALL turn it off.

#### Scenario: Default listen address

- **WHEN** the config omits `collector.listen` and no `--listen` flag is given
- **THEN** the HTTP server listens on `127.0.0.1:9109`

#### Scenario: UI off by default

- **WHEN** the config omits `collector.ui` and no `--ui` flag is given
- **THEN** the UI and its API are not served

#### Scenario: Flag overrides config

- **WHEN** `collector.ui: false` is set and tail-watch runs with `--ui`
- **THEN** the UI is on

#### Scenario: Setec section accepted

- **WHEN** the config sets `collector.setec.server: https://setec.example.ts.net`
- **THEN** the config loads and `poll_interval` is `5m`

### Requirement: UI requires a state directory

When the UI is on and `collector.state_dir` is unset, tail-watch SHALL exit non-zero
before contacting tailscaled, with an error saying the UI needs `collector.state_dir`
to store monitors.

#### Scenario: UI without a state directory

- **WHEN** the UI is on and `collector.state_dir` is unset
- **THEN** tail-watch exits non-zero with an error naming `collector.state_dir`

### Requirement: One-shot mode ignores the UI setting

With `--once`, the UI setting SHALL be ignored and only YAML targets run.

#### Scenario: One-shot mode ignores the UI

- **WHEN** tail-watch runs with `--once --ui`
- **THEN** it runs each YAML target's checks once and starts no HTTP server

### Requirement: Local-only collector

When `collector.local_only` is `true`, a target that sets no `network` SHALL default to
`local` instead of `tailnet`, and validation SHALL reject, with every problem listed and
each naming its field: a target with `network: tailnet` (`defaults` has no `network` key), any `tsping` or `key-expiry`
check, the UI being on from `collector.ui` or the `--ui` flag, and `collector.setec` or any
`*_setec` key. `tail-watch check-config` SHALL apply the same rules.

#### Scenario: Local-only defaults targets to local

- **WHEN** `collector.local_only: true` is set and a target sets no `network`
- **THEN** the target loads with `network: local`

#### Scenario: Local-only rejects tailnet targets and tsping

- **WHEN** `collector.local_only: true` is set, one target sets `network: tailnet` and
  another lists a `tsping` check
- **THEN** validation fails with an error for each, naming the target's `network` field
  and the `checks` entry

#### Scenario: Local-only rejects key-expiry

- **WHEN** `collector.local_only: true` is set and a target lists `key-expiry`
- **THEN** validation fails with an error naming the target and the `checks` entry

#### Scenario: Local-only rejects the UI

- **WHEN** `collector.local_only: true` is set and tail-watch runs with `--ui`
- **THEN** tail-watch exits non-zero with an error saying the UI is unavailable in
  local-only mode

#### Scenario: Local-only rejects setec

- **WHEN** `collector.local_only: true` is set and a sink sets `url_setec`
- **THEN** validation fails with an error naming the sink and the key

### Requirement: Defaults section

The `defaults` section SHALL accept `interval`, `timeout`, `fail_threshold`,
`recover_threshold`, `flap_limit` and `flap_window`. Omitted keys SHALL take the
values 30s, 5s, 3, 2, 4 and 15m respectively. Durations SHALL use Go duration
syntax (for example `30s`, `15m`).

#### Scenario: Built-in defaults

- **WHEN** the config has no `defaults` section
- **THEN** every target uses interval 30s, timeout 5s, fail_threshold 3,
  recover_threshold 2, flap_limit 4 and flap_window 15m

#### Scenario: Partial defaults

- **WHEN** `defaults` sets only `interval: 1m`
- **THEN** targets use interval 1m and the built-in values for all other keys

### Requirement: Target definition

Each entry in `targets` SHALL have a `name` and an `addr` and a non-empty
`checks` list, and MAY set `site`, `severity`, `route`, `parent`, `insecure_tls`,
`interval`, `timeout`, `fail_threshold`, `recover_threshold`, `flap_limit`,
`flap_window` and `network` (`tailnet` by default, or `local`). Per-target values SHALL override `defaults`. `addr` SHALL be an
IP address or a DNS name (including a MagicDNS short name). `severity` SHALL be
`page` or `warn` and, without a `route`, default to `page`.

#### Scenario: Per-target override

- **WHEN** `defaults.interval` is `30s` and target `nyc-subnet-router` sets
  `interval: 15s`
- **THEN** that target's checks run every 15s and other targets every 30s

#### Scenario: Missing addr

- **WHEN** a target omits `addr`
- **THEN** loading fails with an error naming that target

### Requirement: Target route

A target's `route` SHALL name a route defined in the `routes` section, and a target
SHALL NOT set both `route` and `severity`; a routed target's severity is the route's.

#### Scenario: Routed target

- **WHEN** a target sets `route: db-team` and the `routes` section defines `db-team`
  with `severity: warn`
- **THEN** the target loads with severity `warn`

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

### Requirement: Check port, window and severity

A check's `<port>` SHALL be an integer from 1 to 65535. Its `<window>` SHALL be a whole
number from 1 followed by `d` (days) or `h` (hours), at most 3650 days. Its
`<severity>` SHALL be `warn` or `page`.

#### Scenario: Invalid TCP port

- **WHEN** a target lists `tcp:70000`
- **THEN** loading fails with an error naming the target and the check

#### Scenario: Invalid TLS port

- **WHEN** a target lists `tls:70000`
- **THEN** loading fails with an error naming the target and the check

#### Scenario: TLS check with a window and a severity

- **WHEN** a target lists `tls:443|14d|warn` and `tls:443|3d|page`
- **THEN** the target loads with both checks, and the check strings are
  `tls:443|14d|warn` and `tls:443|3d|page`

#### Scenario: Invalid TLS window

- **WHEN** a target lists `tls:443|2w`, `tls:443|0d` or `tls:443|3651d`
- **THEN** loading fails with an error naming the target, the check, and an invalid
  TLS window

#### Scenario: Invalid TLS severity

- **WHEN** a target lists `tls:443|14d|info`
- **THEN** loading fails with an error naming the target, the check, and an invalid
  TLS severity

#### Scenario: Key-expiry checks with window and severity

- **WHEN** a target lists `key-expiry`, `key-expiry:14d|warn`, and `key-expiry:3d|page`
- **THEN** the target loads and the check strings are `key-expiry`, `key-expiry:14d|warn`,
  and `key-expiry:3d|page`

#### Scenario: Invalid key-expiry window or severity

- **WHEN** a target lists `key-expiry:`, `key-expiry:2w`, `key-expiry:0d`,
  `key-expiry:3651d`, or `key-expiry:14d|info`
- **THEN** loading fails with an error naming the target and the check

### Requirement: Key-expiry target address

The config loader SHALL reject `key-expiry` on a target whose `addr` is a literal
non-Tailscale IP address.

#### Scenario: Key-expiry rejects literal non-Tailscale IP

- **WHEN** a target sets `addr: 10.20.0.50` and lists `key-expiry`
- **THEN** loading fails with an error naming the target, check, and non-Tailscale IP

### Requirement: Duplicate checks

The config loader SHALL reject a target whose checks repeat a probe: the same check
string twice, two `tls:` checks with the same port and the same window, or two
`key-expiry` checks with the same window, counting a missing window as 7 days, whatever
their severities. The error SHALL name the later check and, when the strings differ, the
earlier one.

#### Scenario: Equivalent TLS checks are duplicates

- **WHEN** a target lists `tls:443` and `tls:443|7d`, or `tls:443|14d|warn` and
  `tls:443|336h`, or `tls:443|3d|warn` and `tls:443|3d|page`
- **THEN** loading fails with a duplicate-check error at the second check that names
  the first

#### Scenario: Equivalent key-expiry checks are duplicates

- **WHEN** a target lists `key-expiry` and `key-expiry:7d`, or `key-expiry:14d|warn` and
  `key-expiry:336h`, or `key-expiry:3d|warn` and `key-expiry:3d|page`
- **THEN** loading fails with a duplicate-check error at the second check that names
  the first

#### Scenario: Distinct tiers are allowed

- **WHEN** a target lists `tls:443|14d|warn`, `tls:443|3d|page` and `tls:8443`
- **THEN** the config loads

### Requirement: Config validation

The config loader SHALL reject unknown keys, duplicate target names, target
names outside `[A-Za-z0-9._-]`, non-positive intervals, a timeout greater than
or equal to the target's interval, thresholds below 1, and the invalid parents
listed under "Parent validation". It SHALL report every problem found in one
error, each prefixed with its location (for example `targets[2].checks[1]`), and
SHALL NOT start any check when validation fails.

#### Scenario: Several errors at once

- **WHEN** the config has a duplicate target name and an unknown key
  `colector`
- **THEN** tail-watch exits non-zero and the error lists both problems with their
  locations

#### Scenario: Timeout not below interval

- **WHEN** a target has `interval: 5s` and `timeout: 5s`
- **THEN** loading fails with an error naming that target

### Requirement: Parent validation

The config loader SHALL reject a `parent` that does not name another defined target,
a parent target whose checks are not exactly one `icmp` or one `tsping`, and `parent`
chains that form a cycle. A parent used for a learned tailnet routing dependency MUST
have exactly one `tsping` check; a separate target SHALL represent service health on
the same node.

#### Scenario: Parent cycle

- **WHEN** target `a` has `parent: b` and target `b` has `parent: a`
- **THEN** loading fails with an error naming the cycle

### Requirement: Config check command

tail-watch SHALL provide a `check-config` subcommand that loads and validates the
config, prints the effective per-target settings, and exits zero only when the
config is valid. It SHALL NOT contact tailscaled. It SHALL print each route with its
severity and sinks, and each target's route (or none) and its candidate sinks.

#### Scenario: Valid config

- **WHEN** an operator runs `tail-watch check-config --config ok.yaml` on a valid
  file
- **THEN** it prints each target with its resolved interval, timeout and checks
  and exits 0

#### Scenario: Routes printed

- **WHEN** the config defines route `db-team` with sinks `[db-hook]` and target
  `pg-primary` names it
- **THEN** the output lists `db-team` with severity `page` and sink `db-hook`, and
  `pg-primary` with route `db-team` and candidate sink `db-hook`

### Requirement: Authorization section

The `collector` section SHALL accept `authorization`, a mapping with `capability` (a
string, required when the mapping is present) and `service` (optional, a string starting
with `svc:`). Validation SHALL reject, listing every problem and naming each field: a
`capability` that is empty, that has no `/cap/` segment, or that is in the
`tailscale.com` domain; and a `service` that does not start with `svc:`.
`tail-watch check-config` SHALL apply the same rules.

#### Scenario: Valid section

- **WHEN** `collector.authorization.capability: example.com/cap/tail-watch` is set with
  `collector.ui: true`
- **THEN** the config loads

#### Scenario: Tailscale-owned capability name

- **WHEN** `collector.authorization.capability: tailscale.com/cap/tail-watch` is set
- **THEN** validation fails with an error naming `collector.authorization.capability`

#### Scenario: Bad service name

- **WHEN** `collector.authorization.service: tail-watch` is set
- **THEN** validation fails with an error naming `collector.authorization.service`

### Requirement: Authorization needs the UI

Validation SHALL reject, listing every problem and naming each field, authorization
with the UI off from `collector.ui` and the `--ui` flag, and authorization with
`collector.local_only` true. `tail-watch check-config` SHALL apply the same rules.

#### Scenario: Authorization without the UI

- **WHEN** `collector.authorization` is set and the UI is off
- **THEN** validation fails with an error naming `collector.authorization`

#### Scenario: Authorization under local_only

- **WHEN** `collector.local_only: true` and `collector.authorization` is set
- **THEN** validation fails with an error naming `collector.authorization`

### Requirement: DNS check syntax

A `dns:` check's `<name>` SHALL be a valid DNS name with an optional trailing dot, no
leading dot, and labels of 1 to 63 bytes. Its `<type>` SHALL be `A` or `AAAA` in any
letter case. Its `<expect>` SHALL be an IP address without a zone, IPv4 for `A` and
IPv6 for `AAAA`. Two `dns:` checks on one target SHALL be
duplicates when their names match ignoring case and a trailing dot, their types match
with a missing type counted as `A`, and their expected addresses are equal.

#### Scenario: Invalid DNS checks

- **WHEN** a target lists `dns:`, `dns:bad name`, `dns:nas.corp|MX`,
  `dns:nas.corp|A|fd00::50`, `dns:nas.corp|AAAA|10.0.0.5`, `dns:nas.corp|A|nas`,
  `dns:.nas.corp`, `dns:nas.corp|AAAA|fe80::1%eth0`, `dns:nas.corp|A|::ffff:10.0.0.5`,
  or a name with a 64-byte label
- **THEN** loading fails with an error naming the target and the check

#### Scenario: Equivalent DNS checks are duplicates

- **WHEN** a target lists `dns:nas.corp` and `dns:NAS.corp.|a`
- **THEN** loading fails with a duplicate-check error at the second check that names
  the first

#### Scenario: Different expected addresses are allowed

- **WHEN** a target lists `dns:nas.corp|A|10.0.0.5` and `dns:nas.corp|A|10.0.0.6`
- **THEN** the config loads

### Requirement: DNS check on the Tailscale resolver address

The config loader SHALL reject a `dns:` check on a target whose `addr` is
`100.100.100.100` or `fd7a:115c:a1e0::53` when the target is `network: local` or
`collector.local_only` is `true`, because only tailscaled answers there. A `dns:` check
on any other address SHALL be allowed on `network: local` targets and in local-only
mode.

#### Scenario: Tailscale resolver on a local target

- **WHEN** a `network: local` target with `addr: 100.100.100.100` lists
  `dns:nas.corp.example`
- **THEN** loading fails with an error naming the target and the check

#### Scenario: Tailscale resolver in local-only mode

- **WHEN** `collector.local_only: true` is set and a target with
  `addr: 100.100.100.100` lists `dns:nas.corp.example`
- **THEN** loading fails with an error naming the target and the check

#### Scenario: LAN resolver in local-only mode

- **WHEN** `collector.local_only: true` is set and a target with `addr: 10.0.0.53`
  lists `dns:nas.corp.example`
- **THEN** the config loads

### Requirement: Target HTTP headers key

A target MAY set `http_headers`, a map of header name to value, in addition to the keys
of "Target definition". The map SHALL follow "HTTP request headers" and "HTTP header
restrictions" in `reachability-checks`.

#### Scenario: Target with HTTP headers

- **WHEN** a target sets `http_headers: {Accept: text/html}` and lists an `http:` check
- **THEN** the target loads and its `http:` checks send `Accept: text/html`
