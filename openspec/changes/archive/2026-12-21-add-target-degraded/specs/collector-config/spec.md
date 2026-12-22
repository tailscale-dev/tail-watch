# collector-config Specification Delta

## ADDED Requirements

### Requirement: Degradation configuration

Both `defaults` and each target SHALL accept an optional `degrade` block with
`enabled` (boolean, default `false`), `threshold` (positive integer, default
`3`), `latency_ratio` (float strictly greater than `1.0`, default `3.0`), and
`latency_floor` (positive Go duration, default `50ms`). Target fields SHALL
override `defaults.degrade`.

#### Scenario: Defaults apply when omitted

- **WHEN** `defaults.degrade` sets `enabled: true` and a target omits `degrade`
- **THEN** the target resolves `enabled: true`, `threshold: 3`,
  `latency_ratio: 3.0`, and `latency_floor: 50ms`

#### Scenario: Target overrides defaults

- **WHEN** `defaults.degrade` sets `enabled: true, threshold: 3` and target
  `nyc-nas` sets `degrade: {threshold: 5, latency_floor: 100ms}`
- **THEN** `nyc-nas` resolves `enabled: true`, `threshold: 5`,
  `latency_ratio: 3.0`, and `latency_floor: 100ms`

#### Scenario: Invalid degradation values rejected

- **WHEN** a config sets `degrade.threshold: 0`, `degrade.latency_ratio: 1.0`,
  or `degrade.latency_floor: -5ms`
- **THEN** config validation fails with an error naming each invalid field
