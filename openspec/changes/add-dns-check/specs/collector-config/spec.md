# Delta for collector-config

## MODIFIED Requirements

### Requirement: Check syntax

Each entry in a target's `checks` list SHALL be one of: `icmp`; `tsping`;
`tcp:<port>`; `tls:<port>[|<window>[|<severity>]]`; `http:<url>[|<text>]` where
`<text>` must appear in the response body; `key-expiry[:<window>[|<severity>]]`; or
`dns:<name>[|<type>[|<expect>]]`. The config loader SHALL reject any other form,
including a `tls:` value that is not `tls:<port>` or a `key-expiry:` value with no
valid window.

#### Scenario: HTTP check with body match

- **WHEN** a target lists `"http:https://10.20.0.50:5001/|DSM"`
- **THEN** the check requests `https://10.20.0.50:5001/` and requires the body to
  contain `DSM`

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
