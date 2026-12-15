# Delta for slack-sink

## MODIFIED Requirements

### Requirement: Message content

Each Slack message SHALL contain Block Kit blocks and a plain-text `text`
fallback with the same information. A `target.down` line SHALL show a red
marker, `DOWN`, target name, check and layer, then the address, site, parent,
path kind and latency, the error, and the down-since time, failure count and
collector name. The layer SHALL be the payload `layer` value (`unrouted`,
`control`, `tunnel`, `lan` or `service`); an implicit target's name SHALL be
followed by `(learned)`. A `target.recovered` line SHALL read
`:large_green_circle: RECOVERED <target> <check> after <duration>`, except that one
with `"reason": "escalated"` SHALL read
`:warning: ESCALATED <target> <check> after <duration>, see the next alert`. A
`target.down` with dependents SHALL add "and N targets behind it" and list up
to 10 dependent names.

#### Scenario: Down message

- **WHEN** `nyc-nas` goes DOWN on `tcp:445` at layer `service`
- **THEN** the message text starts with
  `:red_circle: DOWN  nyc-nas  tcp:445  (service)` and includes the error
  `connection refused`

#### Scenario: Router with dependents

- **WHEN** `nyc-router` goes DOWN with 14 dependents
- **THEN** the message says "and 14 targets behind it" and names 10 of them

#### Scenario: Escalated close

- **WHEN** a `warn` incident for `nyc-nas` on `tls:443|14d|warn` closes with
  `"reason": "escalated"` after 13 minutes 30 seconds
- **THEN** the message text is
  `:warning: ESCALATED nyc-nas tls:443|14d|warn after 13m30s, see the next alert`
