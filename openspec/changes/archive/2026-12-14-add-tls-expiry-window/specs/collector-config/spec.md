# Delta for collector-config

## MODIFIED Requirements

### Requirement: Check syntax

Each entry in a target's `checks` list SHALL be one of: `icmp`; `tcp:<port>`;
`tls:<port>` optionally followed by `|<window>` and then `|<severity>`; `http:<url>`
optionally followed by `|<text>` where `<text>` must appear in the response body; or
`tsping`. `<port>` SHALL be an integer from 1 to 65535. `<window>` SHALL be a whole
number from 1 followed by `d` (days) or `h` (hours), at most 3650 days. `<severity>`
SHALL be `warn` or `page`. The config loader SHALL reject any other form, including a
`tls:` value that is not `tls:<port>`. It SHALL reject a target whose checks repeat a
probe: the same check string twice, or two `tls:` checks with the same port and the
same window, counting a missing window as 7 days, whatever their severities. The error
SHALL name the later check and, when the strings differ, the earlier one.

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
