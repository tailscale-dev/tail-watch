# Delta for notification-events

## MODIFIED Requirements

### Requirement: Event severity

Each event SHALL carry a `severity` of `info`, `warn` or `page`. `target.down`
SHALL use the severity its tripping check sets for the failure that tripped it (a
`tls:` or `key-expiry:` check with `|<severity>` whose leaf or node key is unexpired
and inside the window), else the severity of the target's `route` when it names one,
and otherwise the target's configured `severity` (default `page`).
`target.recovered` SHALL use the severity of the `target.down` it resolves.
`target.flapping` SHALL be `warn`. `collector.started` and `test` SHALL be
`info`.

#### Scenario: Warn-only target

- **WHEN** target `nyc-printer` has `severity: warn` and goes DOWN
- **THEN** its `target.down` event has `"severity": "warn"`

#### Scenario: Severity from the route

- **WHEN** target `lab-camera` has `route: cameras` and `cameras` has `severity: warn`
- **THEN** its `target.down` event has `"severity": "warn"`

#### Scenario: Severity from the check

- **WHEN** a `severity: page` target goes DOWN tripped by `tls:443|14d|warn`
  because its leaf expires in 10 days
- **THEN** its `target.down` event has `"severity": "warn"` and
  `"check": "tls:443|14d|warn"`

#### Scenario: Unreachable endpoint with tiers pages once

- **WHEN** a `severity: page` target with `tls:443|14d|warn` and `tls:443|3d|page`
  goes DOWN because its port refuses connections
- **THEN** exactly one `target.down` is emitted, with `"severity": "page"`, and no
  escalation follows

#### Scenario: Severity and escalation from key-expiry tiers

- **WHEN** a `severity: page` target with `key-expiry:14d|warn` and
  `key-expiry:3d|page` goes DOWN at 10 days remaining and later enters 2 days
  remaining
- **THEN** the first `target.down` has `"severity": "warn"` and
  `"check": "key-expiry:14d|warn"`, and later escalates with `"reason": "escalated"`
  to a `target.down` with `"severity": "page"` and `"check": "key-expiry:3d|page"`
