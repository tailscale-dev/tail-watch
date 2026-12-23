## ADDED Requirements

### Requirement: Collector impairment messages

A `collector.impaired` line SHALL read
`:red_circle: IMPAIRED tail-watch on <collector>: <error>`, followed by the
impairment's start time and, when it has dependents, "N targets suppressed" with up to
10 names. A `collector.recovered` line SHALL read
`:large_green_circle: RECOVERED tail-watch on <collector> after <duration>`, followed,
when it has dependents, by "N targets rechecked".

#### Scenario: Impaired message

- **WHEN** collector `monitor-nyc` emits `collector.impaired` with error
  `tailscaled state Stopped` and 14 dependents
- **THEN** the message text starts with
  `:red_circle: IMPAIRED tail-watch on monitor-nyc: tailscaled state Stopped`, says
  "14 targets suppressed" and names 10 of them

#### Scenario: Recovered message

- **WHEN** that impairment ends after 20 minutes
- **THEN** the message text starts with
  `:large_green_circle: RECOVERED tail-watch on monitor-nyc after 20m`
