## ADDED Requirements

### Requirement: Collector impairment cards

A `collector.impaired` card SHALL read `IMPAIRED tail-watch on <collector>` in color
`Attention`, with the error, the impairment's start time and, when it has dependents,
"N targets suppressed" with up to 10 names. A `collector.recovered` card SHALL read
`RECOVERED tail-watch on <collector> after <duration>` in color `Good`, with
"N targets rechecked" when it has dependents.

#### Scenario: Impaired card

- **WHEN** collector `monitor-nyc` emits `collector.impaired` with error
  `tailscaled state Stopped` and 3 dependents
- **THEN** the card shows `IMPAIRED`, `monitor-nyc`, `tailscaled state Stopped` and
  "3 targets suppressed", and the headline color is `Attention`

#### Scenario: Recovered card

- **WHEN** that impairment ends after 20 minutes
- **THEN** the card shows `RECOVERED`, `monitor-nyc` and `after`, and the headline
  color is `Good`
