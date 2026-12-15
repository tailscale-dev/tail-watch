# Delta for alert-state-machine

## ADDED Requirements

### Requirement: Escalation while down

While a target is `DOWN` with an open incident, and is neither flapping nor being
released, a check at or above `fail_threshold` whose latest failure has a higher
severity than the trip SHALL become the tripping check, carrying that failure, even
when it already is the tripping check, and a `DOWN -> DOWN` transition SHALL be
emitted. A failure's severity SHALL be what its check sets for it, else the target's.
The transition SHALL keep `DownSince`. A restored incident SHALL rank below every
check.

#### Scenario: Page tier fails while the warn tier is down

- **WHEN** target `web` with `fail_threshold: 3` is `DOWN`, tripped by
  `tls:443|14d|warn`, and `tls:443|3d|page` fails a third time in a row because
  the leaf now expires in 2 days
- **THEN** a transition `DOWN -> DOWN` is emitted with check `tls:443|3d|page`,
  failures 3, and the `DownSince` of the original trip

#### Scenario: Port closes under a warn trip

- **WHEN** a `severity: page` target with only `tls:443|14d|warn` is `DOWN`,
  tripped because its leaf expires in 10 days, and the check then fails because the
  port refuses the connection
- **THEN** a `DOWN -> DOWN` transition is emitted with check `tls:443|14d|warn`
  and the refused error, and further refused failures emit nothing

#### Scenario: Lower severity does not re-trip

- **WHEN** a `severity: page` target is `DOWN`, tripped by `tcp:443`, and
  `tls:443|14d|warn` reaches its threshold
- **THEN** no transition is emitted

#### Scenario: Target severity outranks a warn trip

- **WHEN** a `severity: page` target is `DOWN`, tripped by `tls:443|14d|warn`, and
  `tcp:443` reaches its threshold
- **THEN** a `DOWN -> DOWN` transition is emitted with check `tcp:443`

#### Scenario: Flapping target does not escalate

- **WHEN** a flapping target is `DOWN` and a higher-severity check reaches its
  threshold
- **THEN** no transition is emitted

#### Scenario: Restored incident

- **WHEN** a target is restored as `DOWN` after a restart and `tls:443|14d|warn`
  reaches its threshold
- **THEN** a `DOWN -> DOWN` transition is emitted with check `tls:443|14d|warn`

### Requirement: Tripping check at a shared threshold

When a target moves to `DOWN` and more than one check has failed at least
`fail_threshold` times in a row with a failure as its latest result, the tripping
check SHALL be the one with the highest severity, keeping the check that reached the
threshold on a tie.

#### Scenario: Both tiers at the threshold after a grace hold

- **WHEN** `tls:443|14d|warn` and `tls:443|3d|page` both reach `fail_threshold`
  during a grace hold, because the leaf expires in 2 days, and the parent stays up
- **THEN** exactly one `-> DOWN` transition is emitted, with check
  `tls:443|3d|page`
