# Delta for teams-sink

## MODIFIED Requirements

### Requirement: Card content

A `target.down` card SHALL show `DOWN`, the target name, the check and the
layer, then the address, site, parent, path kind and latency, the error, and
the down-since time, failure count and collector name. The layer SHALL be the
payload `layer` value (`unrouted`, `control`, `tunnel`, `lan` or `service`).
An implicit target's name SHALL be followed by `(learned)`. The down headline
SHALL use Adaptive Card color `Attention`. A `target.recovered` card SHALL
read `RECOVERED <target> <check> after <duration>` and SHALL use color
`Good`, except that one with `"reason": "escalated"` SHALL read
`ESCALATED <target> <check> after <duration>, see the next alert` in color
`Warning`. A `target.down` with dependents SHALL add "and N targets behind it"
and list up to 10 dependent names. A `target.flapping` card SHALL show
`FLAPPING`, the target and the check, in color `Warning`. A
`collector.started` card SHALL show that tail-watch started and the collector
name. A `test` card SHALL show that it is a test notification and the
collector name. Detail lines SHALL be separated by a blank line (`\n\n`),
because Teams renders a single `\n` as a space.

#### Scenario: Down message

- **WHEN** `nyc-nas` goes DOWN on `tcp:445` at layer `service`
- **THEN** the card text includes `DOWN`, `nyc-nas`, `tcp:445`, `(service)`
  and the error `connection refused`, and the headline color is `Attention`

#### Scenario: Router with dependents

- **WHEN** `nyc-router` goes DOWN with 14 dependents
- **THEN** the card says "and 14 targets behind it" and names 10 of them

#### Scenario: Learned target

- **WHEN** an implicit target `nyc-router` goes DOWN
- **THEN** the card shows `nyc-router (learned)`

#### Scenario: Recovery

- **WHEN** `nyc-nas` recovers after 12 minutes
- **THEN** the card text includes `RECOVERED`, `nyc-nas` and `after`, and the
  headline color is `Good`

#### Scenario: Detail lines render apart

- **WHEN** a `target.down` card with an address, an error and a failure count
  is rendered with Teams markdown
- **THEN** the address, the error and the down-since line each show on their
  own line

#### Scenario: Escalated close

- **WHEN** an incident for `nyc-nas` closes with `"reason": "escalated"`
- **THEN** the card text includes `ESCALATED`, `nyc-nas` and `see the next alert`,
  and the headline color is `Warning`
