# monitor-ui Specification Delta

## ADDED Requirements

### Requirement: Degradation status in monitor list

When a monitor has an active degradation condition (`path_relayed` or
`latency_spike`), `GET /api/v1/targets` SHALL include a `degraded` array
describing each active condition, and the monitor list SHALL display a
`Degraded` badge and summary line for the monitor without changing its alert
state badge.

#### Scenario: Active relay warning shown beside UP state

- **WHEN** monitor `nyc-router` is `UP` and has an active `path_relayed`
  condition from `direct` to `derp` region `nyc`
- **THEN** `GET /api/v1/targets` includes `"degraded"` with `"reason": "path_relayed"`,
  and the monitor row keeps the `UP` state badge while showing a `Degraded`
  badge and `direct → derp (nyc)` note

#### Scenario: No degraded field when clear

- **WHEN** a monitor has no active degradation conditions
- **THEN** `GET /api/v1/targets` omits `degraded` for that monitor and the row
  shows no `Degraded` badge

### Requirement: Degradation overrides in monitor form

The monitor create/edit form SHALL provide optional `degrade` controls
(`enabled`, `threshold`, `latency_ratio`, `latency_floor`) persisted on UI
monitors in `targets.json`. Blank fields SHALL omit the override so
`defaults.degrade` applies.

#### Scenario: Create monitor with degrade override

- **WHEN** the operator enables degradation warnings with threshold `5` in the
  monitor form and saves
- **THEN** the monitor is saved with `degrade.enabled: true` and
  `degrade.threshold: 5`, and the live tracker applies those settings

#### Scenario: Default mode leaves override unset

- **WHEN** the operator leaves degradation fields at default/blank
- **THEN** `degrade` is omitted from the saved entry and the monitor inherits
  `defaults.degrade`
