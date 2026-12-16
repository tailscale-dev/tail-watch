## ADDED Requirements

### Requirement: No escalation while the collector is impaired

While the collector is impaired, a `DOWN` target whose `network` is not `local` SHALL
NOT escalate, whatever its checks' failures rank. When the impairment ends, its checks'
consecutive-failure counts SHALL restart, so escalation counts only failures observed
after the impairment.

#### Scenario: Port closes while impaired

- **WHEN** tailnet target `web` with `fail_threshold: 3` is `DOWN` on a warn
  `tls:443|14d|warn` trip and, while the collector is impaired, the check fails three
  times because the connection is refused
- **THEN** no `DOWN -> DOWN` transition is emitted

#### Scenario: Escalation after recovery

- **WHEN** the impairment ends and `web`'s check then fails with the refused error
  once
- **THEN** no transition is emitted until the third refused failure after the
  impairment, which escalates as under "Escalation while down"
