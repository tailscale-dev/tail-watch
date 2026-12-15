# Delta for collector-config

## MODIFIED Requirements

### Requirement: Collector section

The `collector` section SHALL accept `listen` (host:port for the HTTP server,
default `127.0.0.1:9109`), `state_dir` (optional directory path), `ui` (boolean,
default `false`), `local_only` (boolean, default `false`) and `setec` (a
mapping with `server` and `poll_interval`, defined by `setec-secrets`). The `--listen` flag SHALL
override `collector.listen`. The `--ui` flag SHALL override `collector.ui`, and
`--ui=false` SHALL turn it off. When the UI is on and `collector.state_dir` is unset,
tail-watch SHALL exit non-zero before contacting tailscaled, with an error saying the UI
needs `collector.state_dir` to store monitors. With `--once`, the UI setting SHALL be
ignored and only YAML targets run.

When `collector.local_only` is `true`, a target that sets no `network` SHALL default to
`local` instead of `tailnet`, and validation SHALL reject, with every problem listed and
each naming its field: a target with `network: tailnet` (`defaults` has no `network` key), any `tsping` or `key-expiry`
check, the UI being on from `collector.ui` or the `--ui` flag, and `collector.setec` or any
`*_setec` key. `tail-watch check-config` SHALL apply the same rules.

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

#### Scenario: UI without a state directory

- **WHEN** the UI is on and `collector.state_dir` is unset
- **THEN** tail-watch exits non-zero with an error naming `collector.state_dir`

#### Scenario: One-shot mode ignores the UI

- **WHEN** tail-watch runs with `--once --ui`
- **THEN** it runs each YAML target's checks once and starts no HTTP server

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

### Requirement: Check syntax

Each entry in a target's `checks` list SHALL be one of: `icmp`; `tcp:<port>`;
`tls:<port>` optionally followed by `|<window>` and then `|<severity>`; `http:<url>`
optionally followed by `|<text>` where `<text>` must appear in the response body;
`tsping`; or `key-expiry` optionally followed by `:<window>` and then `|<severity>`.
`<port>` SHALL be an integer from 1 to 65535. `<window>` SHALL be a whole
number from 1 followed by `d` (days) or `h` (hours), at most 3650 days. `<severity>`
SHALL be `warn` or `page`. The config loader SHALL reject any other form, including a
`tls:` value that is not `tls:<port>` or a `key-expiry:` value with no valid window. It
SHALL reject `key-expiry` on a target whose `addr` is a literal non-Tailscale IP
address. It
SHALL reject a target whose checks repeat a probe: the same check string twice, two
`tls:` checks with the same port and the same window, or two `key-expiry` checks with
the same window, counting a missing window as 7 days, whatever their severities. The
error SHALL name the later check and, when the strings differ, the earlier one.

#### Scenario: HTTP check with body match

- **WHEN** a target lists `"http:https://10.20.0.50:5001/|DSM"`
- **THEN** the check requests `https://10.20.0.50:5001/` and requires the body to
  contain `DSM`

#### Scenario: Invalid TCP port

- **WHEN** a target lists `tcp:70000`
- **THEN** loading fails with an error naming the target and the check

#### Scenario: TLS port check

- **WHEN** a target lists `tls:443`
- **THEN** the target loads and the check string is `tls:443`

#### Scenario: Invalid TLS port

- **WHEN** a target lists `tls:70000`
- **THEN** loading fails with an error naming the target and the check

#### Scenario: Phase 2 check type

- **WHEN** a target lists `tls:10.20.0.50:443`
- **THEN** loading fails with an error naming the target and the check

#### Scenario: TLS check with a window and a severity

- **WHEN** a target lists `tls:443|14d|warn` and `tls:443|3d|page`
- **THEN** the target loads with both checks, and the check strings are
  `tls:443|14d|warn` and `tls:443|3d|page`

#### Scenario: Invalid TLS window

- **WHEN** a target lists `tls:443|2w`, `tls:443|0d` or `tls:443|3651d`
- **THEN** loading fails with an error naming the target, the check, and an invalid
  TLS window

#### Scenario: Equivalent TLS checks are duplicates

- **WHEN** a target lists `tls:443` and `tls:443|7d`, or `tls:443|14d|warn` and
  `tls:443|336h`, or `tls:443|3d|warn` and `tls:443|3d|page`
- **THEN** loading fails with a duplicate-check error at the second check that names
  the first

#### Scenario: Distinct tiers are allowed

- **WHEN** a target lists `tls:443|14d|warn`, `tls:443|3d|page` and `tls:8443`
- **THEN** the config loads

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

#### Scenario: Equivalent key-expiry checks are duplicates

- **WHEN** a target lists `key-expiry` and `key-expiry:7d`, or `key-expiry:14d|warn` and
  `key-expiry:336h`, or `key-expiry:3d|warn` and `key-expiry:3d|page`
- **THEN** loading fails with a duplicate-check error at the second check that names
  the first

#### Scenario: Key-expiry rejects literal non-Tailscale IP

- **WHEN** a target sets `addr: 10.20.0.50` and lists `key-expiry`
- **THEN** loading fails with an error naming the target, check, and non-Tailscale IP
