## ADDED Requirements

### Requirement: Silenced target events

The triggers under "Target event triggers" and "Escalation events" SHALL NOT emit a
`target.down`, an escalation or a `target.flapping` for a target while it is silenced, as
`maintenance-silences` describes. A `target.recovered` for an incident opened before the
silence SHALL still be emitted.

#### Scenario: Silenced target goes down

- **WHEN** `nyc-nas` is silenced and goes `UP -> DOWN`
- **THEN** no `target.down` is emitted until its silence ends

#### Scenario: Paged target recovers under a silence

- **WHEN** `nyc-nas` has an open incident, is then silenced, and recovers
- **THEN** one `target.recovered` is emitted
