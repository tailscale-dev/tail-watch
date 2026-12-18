## ADDED Requirements

### Requirement: Suppression while the collector is impaired

While the collector is impaired (see collector-health), every target whose `network` is
not `local` SHALL count as having a down ancestor. `UNKNOWN`, `UP`, held and releasing
targets SHALL move to `SUPPRESSED` with no transition, a move to `DOWN` SHALL go to
`SUPPRESSED` instead, and a target already `DOWN` SHALL stay `DOWN`. `network: local`
targets SHALL be unaffected.

#### Scenario: tailscaled stops

- **WHEN** 20 `UP` tailnet targets and one `UP` `network: local` target are configured
  and the collector's tailscaled moves to `Stopped`
- **THEN** the 20 tailnet targets become `SUPPRESSED` with no transition, and the local
  target stays `UP`

#### Scenario: Failures while impaired

- **WHEN** the collector is impaired and a tailnet target's check fails
  `fail_threshold` times
- **THEN** no transition is emitted and the target is `SUPPRESSED`

#### Scenario: Already down target

- **WHEN** `nyc-printer` is `DOWN` with an open incident and the collector becomes
  impaired
- **THEN** `nyc-printer` stays `DOWN` and emits one `target.recovered` when its own
  checks recover

#### Scenario: Local target under a tailnet parent

- **GIVEN** `lan-nas` has `network: local` and the tailnet target `nyc-router` as its
  parent
- **WHEN** the collector becomes impaired while `nyc-router` is `UP`, and `lan-nas`'s
  check then fails `fail_threshold` times
- **THEN** `nyc-router` becomes `SUPPRESSED`, and `lan-nas` stays `UP` until it emits
  `UP -> DOWN`; a tailnet ancestor that was already `DOWN` still suppresses it

### Requirement: Release when the collector recovers

When an impairment ends, each suppressed target with no other down ancestor SHALL be
released as under "Release when the parent recovers": counters reset, every check
enqueued for an immediate recheck, `UP` without a transition once each check succeeds,
and `SUPPRESSED -> DOWN` once a check reaches `fail_threshold` failures counted from the
release.

#### Scenario: One target really down

- **WHEN** the collector recovers with 20 suppressed tailnet targets, and `nyc-nas`'s
  `tcp:445` keeps failing with `fail_threshold: 3`
- **THEN** every target is rechecked, 19 become `UP` with no transition, and `nyc-nas`
  emits one `SUPPRESSED -> DOWN`

#### Scenario: Parent still down

- **WHEN** the collector recovers while `nyc-router` is `DOWN` and its dependent
  `nyc-nas` is `SUPPRESSED`
- **THEN** `nyc-nas` stays `SUPPRESSED` until `nyc-router` recovers
