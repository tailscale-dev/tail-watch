# maintenance-silences Specification

## Purpose

Defines time-bounded maintenance silences for a single target: the API to create, list
and end them, who may do so, how they are stored and restored, which notifications they
withhold, and what is sent when one ends while its target is still down.

## Requirements

### Requirement: Silence API

With the UI on, tail-watch SHALL serve `GET /api/v1/silences`, `POST /api/v1/silences` and
`DELETE /api/v1/silences/{name}`. `GET` SHALL return the active silences as a JSON list
sorted by target, never `null`. Each entry SHALL carry `target`, `reason`, `created_by`,
`created_at` and `ends_at`. With the UI off, these paths SHALL answer 404 like the rest of
`/api/v1/`.

#### Scenario: List active silences

- **WHEN** `web` and `nas` are silenced and a viewer requests `GET /api/v1/silences`
- **THEN** the response is 200 with two entries, `nas` first, each with `target`,
  `reason`, `created_by`, `created_at` and `ends_at`

#### Scenario: No silences

- **WHEN** nothing is silenced and a viewer requests `GET /api/v1/silences`
- **THEN** the response is 200 with `[]`

#### Scenario: UI off

- **WHEN** the UI is off and a client requests `GET /api/v1/silences`
- **THEN** the response is 404

### Requirement: Silence creation

`POST /api/v1/silences` SHALL take `target`, `reason` and exactly one of `duration` (a Go
duration) or `ends_at` (RFC 3339), and SHALL reject unknown fields. It SHALL answer 201 with
the stored silence. A target SHALL have at most one silence: a `POST` for a target that
already has an active one SHALL replace it and answer 200, so a window can be extended with
no gap.

#### Scenario: Silence a monitor for two hours

- **WHEN** an editor posts `{"target": "web", "reason": "kernel upgrade", "duration": "2h"}`
  at 10:00 UTC
- **THEN** the response is 201 and the silence for `web` ends at 12:00 UTC

#### Scenario: Extend a silence

- **WHEN** `web` is silenced until 12:00 and an editor posts a silence for `web` that ends
  at 14:00
- **THEN** the response is 200, `GET /api/v1/silences` lists one silence for `web` ending
  at 14:00, and no notification is released in between

#### Scenario: created_by in the body

- **WHEN** a `POST` body carries a `created_by` field
- **THEN** the response is 400 and nothing is stored

### Requirement: Silence validation

A silence SHALL be refused with 422 and one error per field, each prefixed with the field
name, when `target` names no listed monitor (learned routers are not listed), `reason` is
empty after trimming, longer than 200 characters or holds a control character, both or
neither of `duration` and `ends_at` are given, or the end is not in the future or is more
than 24 hours after the request.

#### Scenario: No end

- **WHEN** a `POST` gives `target` and `reason` but neither `duration` nor `ends_at`
- **THEN** the response is 422 with an error naming `duration` and nothing is stored

#### Scenario: Too long

- **WHEN** a `POST` gives `"duration": "25h"`
- **THEN** the response is 422 with an error that the silence may last at most 24 hours

#### Scenario: Unknown target

- **WHEN** a `POST` names target `ghost`, which is not a listed monitor
- **THEN** the response is 422 with an error naming `target`

#### Scenario: Missing reason

- **WHEN** a `POST` gives `"reason": "  "`
- **THEN** the response is 422 with an error naming `reason`

### Requirement: Silence identity

`created_by` SHALL be the login tailscaled reports for the caller, or the node name when the
caller is a tagged node, resolved the same way as the audit identity. It SHALL NOT be read
from the request. When the caller cannot be resolved, `created_by` SHALL be empty.

#### Scenario: User creates a silence through tailscale serve

- **WHEN** `alice@example.com` creates a silence through `tailscale serve`
- **THEN** the stored silence has `created_by` `alice@example.com`

#### Scenario: Unresolved caller with authorization off

- **WHEN** authorization is off and tailscaled cannot identify the caller of a valid `POST`
- **THEN** the silence is stored with an empty `created_by`

### Requirement: Early end

`DELETE /api/v1/silences/{name}` SHALL end the target's silence at once and answer 204. It
SHALL answer 404 when the target has no active silence. The end of a silence by `DELETE`
SHALL be handled exactly like its expiry.

#### Scenario: End a silence early

- **WHEN** `web` is silenced and an editor sends `DELETE /api/v1/silences/web`
- **THEN** the response is 204 and `web` is no longer silenced

#### Scenario: Nothing to end

- **WHEN** `web` has no active silence and an editor sends `DELETE /api/v1/silences/web`
- **THEN** the response is 404

### Requirement: Silence store

Silences SHALL be stored in `silences.json` in `collector.state_dir`, mode 0600, replaced
atomically like `targets.json`. A write SHALL be persisted before it takes effect; a failed
write SHALL answer 500 and change nothing. Expired silences SHALL never be listed or
applied, and SHALL be dropped from the file at the next write.

#### Scenario: Write fails

- **WHEN** `silences.json` cannot be written during a `POST`
- **THEN** the response is 500 and the target is not silenced

#### Scenario: Expired silence

- **WHEN** a silence's `ends_at` has passed
- **THEN** `GET /api/v1/silences` does not list it and the next silence write removes it
  from `silences.json`

### Requirement: Silences at startup

With the UI on, tail-watch SHALL read `silences.json` at startup after the dynamic monitors
are merged, skipping with a warning any entry that has expired, names no listed monitor or
is invalid. A file that cannot be decoded SHALL be logged at error and startup SHALL go on
with no silences. With the UI off it SHALL leave a present file unread with a warning, and
`--once` SHALL not read it.

#### Scenario: Stored silence too long

- **WHEN** `silences.json` holds a silence whose `ends_at` is more than 24 hours after the
  current time, even though it is within 24 hours of its `created_at`
- **THEN** it is skipped with a warning and the target is not silenced

#### Scenario: Silence survives a restart

- **WHEN** `web` is silenced until 12:00 and tail-watch restarts at 11:00
- **THEN** `web` is still silenced until 12:00

#### Scenario: Corrupt file

- **WHEN** `silences.json` holds invalid JSON at startup
- **THEN** tail-watch logs an error naming the file, starts, and silences nothing

#### Scenario: UI off

- **WHEN** the UI is off and `silences.json` exists
- **THEN** tail-watch logs a warning, leaves the file unread and silences nothing

### Requirement: Silenced notifications

A silence SHALL withhold notifications only. While a target is silenced, a down,
escalation or flapping event for it SHALL NOT be sent and SHALL NOT open or change an
incident. The alert state, `tailwatch_target_state`, the UI state and the transition logs
SHALL keep tracking the real state. Events queued before the silence started SHALL still be
delivered.

#### Scenario: Down during a silence

- **WHEN** `web` is silenced and goes `UP -> DOWN`
- **THEN** no `target.down` is queued for any sink, no incident opens, and `web` shows
  `DOWN` in `GET /api/v1/targets` and `tailwatch_target_state`

#### Scenario: Flapping during a silence

- **WHEN** a silenced target crosses `flap_limit`
- **THEN** no `target.flapping` is sent

#### Scenario: Escalation during a silence

- **WHEN** `web` has an open `warn` incident, is silenced, and its down would escalate to
  `page`
- **THEN** no recovery with `"reason": "escalated"` and no new down are sent, and the
  `warn` incident stays open

### Requirement: Recoveries during a silence

A recovery for an incident whose down was queued before the silence started SHALL be sent
as usual. A target that went down and recovered during a silence SHALL get no event.

#### Scenario: Paged before the silence

- **WHEN** `web` has an open incident from a page, is then silenced, and recovers
- **THEN** its `target.recovered` is sent with the original `down_event_id`

#### Scenario: Down and up inside the silence

- **WHEN** `web` goes DOWN and back UP while silenced
- **THEN** no event is sent for `web`

### Requirement: Silence end

When a silence ends, by expiry or `DELETE`, a target that is still `DOWN` with no open
incident SHALL get one `target.down`, and one that has an open incident SHALL escalate when
its tripping check now outranks the incident. The down's `time` SHALL be when the silence
ended and its `since` the original down time. A target still flapping SHALL get one
`target.flapping` and no down. A target that is `UP` or `SUPPRESSED` SHALL get nothing.

#### Scenario: Still down at expiry

- **WHEN** `web` went DOWN at 10:30 under a silence that expires at 12:00, and is still
  DOWN at 12:00
- **THEN** exactly one `target.down` for `web` is queued at 12:00 with `since` 10:30 and
  without `late`, even when the sink's `max_age` is shorter than 90 minutes

#### Scenario: Recovered during the silence

- **WHEN** `web` went DOWN and back UP during its silence
- **THEN** nothing is sent when the silence ends

#### Scenario: Paged before the silence and still down

- **WHEN** `web` was paged before its silence, stays DOWN at the same severity, and the
  silence ends
- **THEN** no second `target.down` is sent and the incident stays open

#### Scenario: Still flapping at expiry

- **WHEN** `web` crossed `flap_limit` under its silence and is still flapping when the
  silence ends
- **THEN** one `target.flapping` is queued, no `target.down` is sent and no incident opens

#### Scenario: Ended early

- **WHEN** a DOWN `web`'s silence is ended by `DELETE`
- **THEN** one `target.down` for `web` is queued within one reconcile interval

### Requirement: Silences across a restart

An outage that started under a silence SHALL NOT be restored as an open incident after a
restart. When a silence ended while tail-watch was stopped, a target that is still failing
SHALL page as a fresh outage after `fail_threshold` failures.

#### Scenario: Silence ended while stopped

- **WHEN** `web` went DOWN under a silence, tail-watch stopped, the silence expired, and
  tail-watch started again with `web` still failing
- **THEN** `web` goes `UNKNOWN -> DOWN` and one `target.down` is sent

### Requirement: Deleted monitor's silence

Deleting a monitor through `DELETE /api/v1/targets/{name}` SHALL also remove its silence.
Editing a monitor SHALL keep its silence.

#### Scenario: Re-created monitor is not silenced

- **WHEN** UI monitor `web` is silenced, deleted, and created again with the same name
- **THEN** the new `web` is not silenced

### Requirement: Silence in the monitor list

`GET /api/v1/targets` SHALL carry, on each monitor with an active silence, a `silence`
object with the same fields as `GET /api/v1/silences`, and SHALL omit it otherwise.

#### Scenario: Silenced row

- **WHEN** YAML target `web` is silenced and a viewer requests `GET /api/v1/targets`
- **THEN** the `web` entry has a `silence` object with its reason and `ends_at`

### Requirement: Silence metrics

tail-watch SHALL export `tailwatch_silences_active`, the number of active silences, when
the UI is on, and `tailwatch_notify_silenced_total{type}`, the events withheld by a
silence, with `type` `target.down` (downs and escalations) or `target.flapping`. Withheld
events SHALL NOT count in `tailwatch_notify_dropped_total`.

#### Scenario: Withheld down counted

- **WHEN** a silenced target goes DOWN
- **THEN** `tailwatch_notify_silenced_total{type="target.down"}` increases by 1 and
  `tailwatch_notify_dropped_total` does not change

#### Scenario: Active silences

- **WHEN** two targets are silenced and one silence expires
- **THEN** `tailwatch_silences_active` goes from 2 to 1

### Requirement: Silence logs

tail-watch SHALL log at info `notification silenced` with the target, event type and
`ends_at` for each withheld event, and `silence ended` with the target and `paged`, whether a
notification was queued, when a silence that withheld an event ends. A silence that withheld nothing logs
no `silence ended`.

#### Scenario: Held page released

- **WHEN** a DOWN target's silence expires
- **THEN** a `silence ended` line names the target with `paged` true

#### Scenario: Nothing withheld

- **WHEN** a silence on a target that stayed `UP` expires
- **THEN** no `silence ended` line is logged
