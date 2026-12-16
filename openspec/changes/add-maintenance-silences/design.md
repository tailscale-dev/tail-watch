# Design

## Context

See proposal.md for why. The behavior contract is
`specs/maintenance-silences/spec.md`, plus the deltas to
`notification-events`, `ui-authorization`, `monitor-management` and
`monitor-ui`.

Facts about the current code that shape this design:

- The notifier (`notify.go`) turns every alert transition into incident-book
  changes under one mutex in `applyLocked`. `mapTransition` picks down,
  escalate, recovered or flapping. Recovery eligibility per sink keys off the
  down's delivery phase (`closeIncident`, `dropItem`), so a down that was never
  queued has no recovery to send.
- `applyLocked` acknowledges the alerter's sequence for every transition, so
  `reconcile()` never returns a transition the notifier has already seen.
- `newDownEventIn` takes the event `time` from `tr.At`. A snapshot's `At` is
  when it was painted, which can be hours old; `expireStale` drops an
  unattempted event older than the sink's `max_age`, and `formLocked` marks
  one older than `lateAfter` as `late`.
- The monitor manager persists first and then applies, under its own mutex,
  and publishes the route table to the notifier through an
  `atomic.Pointer[routeTable]`, so the manager and notifier mutexes are never
  held together.
- `guard` audits with `r.PathValue("name")` and picks the log message from the
  op prefix (`route.` gives `route write`).

## Goals / Non-Goals

**Goals:**

- A silence withholds pages for one target for a bounded time, and the
  operator still gets paged when the silence ends if the target is still down.
- No change to the alert state machine, the incident book format, the
  notification snapshot or the payload.
- Every silence write is authorized, audited and attributed to a tailnet
  identity.

**Non-Goals:** see proposal.md.

## Decisions

### D1. A silence withholds notifications only

A silence changes what the notifier sends, nothing else. The alerter, the
classifier, dependency suppression, `tailwatch_target_state`, the prober
status page, the UI state column and the transition log keep tracking the
real state. There is no `SILENCED` alert state, so `TestREADMEAgrees` and the
state contract are untouched. A silenced `DOWN` target is shown as `DOWN` with
a silence note next to it.

Alternative considered: a `SILENCED` alert state. Rejected: it would hide the
real state from Prometheus and Grafana, which is exactly what an operator
watching a maintenance window wants to see, and it would change the state
contract every consumer depends on.

### D2. Withhold in `applyLocked`, before an incident opens

When `mapTransition` says down, escalate or flapping and the target is
silenced at `clock.Now()`, the notifier sends nothing and changes nothing in
the book: no incident opens, no intent is queued, the existing incident (if
any) is left as it is. It still advances `reconciled` and acknowledges the
sequence, as for any other handled transition. It counts the withheld event in
`tailwatch_notify_silenced_total{type}` (`target.down` for a down or an
escalation, `target.flapping` for flapping) and logs `notification silenced`
at info with the target, the event type and the silence's `ends_at`.

An escalation is withheld only when it would be sent: it names a check and
outranks the open incident (`wouldEscalate`, shared with `escalateLocked`).
A same-severity down on an open incident is not an event, so it is not
counted, not logged and not released, and a silence that saw only those logs
no `silence ended`.

The end of a silence is released on the tick before `reconcile` runs, so a
dirty snapshot waiting at expiry is sent by the release with `time` set to
now rather than applied by `reconcile` with its old `At`, which a short
`max_age` would expire.

Withholding in a sink worker instead would mark the down `dropped`, which
breaks recovery eligibility and counts as a delivery failure in
`tailwatch_notify_dropped_total`, which operators alert on.

Not recording an incident during a silence answers the restart question as
well: nothing silenced is ever restored as `DOWN`, so a silence that ended
while the collector was stopped needs no special handling (D6). The alerter is
the record of the outage while it is silenced, and the end of the silence
re-reads it (D4). The cost is that `tailwatch_open_incidents` does not count a
silenced outage; `tailwatch_target_state` does.

Events already queued when a silence is created are not recalled. A silence
applies to events created after it starts.

### D3. Recoveries are never withheld

A recovery closes an incident, so it is only ever sent for an incident whose
down was queued, which means it started before the silence. That recovery
still goes out: the pager already fired, and "Recoveries follow their pages"
requires it, or a PagerDuty incident would stay open forever. A target that
went down during the silence has no incident, so its recovery is `mapNone` and
nothing is sent. No new code is needed for either case.

A target that was already paged when the silence started keeps its open
incident. It gets no second down when the silence ends, because the end of
the silence goes through the escalation rule (D4), which needs a higher
severity.

### D4. The end of a silence re-reads the alerter

The notifier detects the end of a silence on its existing 1 s reconcile tick,
not with a timer. `withholdLocked` records each target it withheld an event
for in a `withheld` set guarded by the notifier mutex; on each tick, every
recorded target that is no longer silenced is released and removed from the
set. Expiry, `DELETE` and a replaced silence that ends sooner all go through
this one path, the clock stays injected, and there is no `AfterFunc` callback
to fight with `tstest.Clock.Advance`. A `POST` that replaces a silence keeps
the target silenced, so an extension never releases anything. Recording what
was withheld, rather than diffing the silenced set between ticks, also
releases a silence that started and ended between two ticks. A target that
was silenced but had nothing withheld needs no release.

For each target to release, the notifier reads
`Alerts.Snapshots()` (outside its mutex, as `reconcile` does) and, under its
mutex, in `releaseSilencedLocked`:

- for a snapshot that is still flapping, queues one `target.flapping` (warn),
  whether or not an incident is open, and opens or escalates nothing. While
  a target flaps the alerter paints its last non-flapping emitted state, so a
  down withheld before the flap shows as `DOWN`; paging it would open a page
  incident the target never earned outside the silence. The settle outcome
  is left to the normal path: settling `DOWN` repaints a dirty snapshot that
  `reconcile` opens as a down, settling `UP` sends nothing. This release
  neither acknowledges the snapshot nor advances the reconciled sequence.
  It records the sequence as a flap-release watermark: a down, escalation
  or flap at or below it, from the intake or from `reconcile` re-applying a
  dirty copy, is dropped, so neither an older down pages during damping nor
  the flap goes out twice. A recovery or a removal still applies, so a
  queued recovery, or a dirty `UP` copy left by a dropped recovery, closes
  its incident. The watermark is cleared once the reconciled sequence
  passes it, or when the target is removed;
- skips a target with no snapshot, a removed snapshot, or a state other than
  `DOWN` (an `UP` target recovered during the silence and gets nothing; a
  `SUPPRESSED` target is covered by its parent's page);
- builds a transition from the snapshot with `At` set to `clock.Now()` and
  `Flapping` false, keeping `Since` and `DownSince`;
- with no open incident, opens one exactly as `mapDown` does (one
  `target.down`, routed by the target's route and the live route table);
- with an open incident, calls `escalateLocked`, which escalates only when the
  snapshot's tripping check outranks the incident's severity and does nothing
  for a restored snapshot that names no check.

It does not go through `applyLocked`, whose sequence check would discard the
already-acknowledged snapshot and whose `mapTransition` puts flapping first.
It does apply the same bookkeeping only when the release queued a
notification (a down, an escalation or a flapping event): it advances the reconciled sequence to the snapshot's and
acknowledges it, so older transitions still in the intake are stale and
cannot close the released incident or page twice. A release that changes
nothing must not advance that sequence, or a queued recovery of a pre-silence
incident would be stale. That bookkeeping applies only to a `DOWN` snapshot
the release consumes. Advancing the sequence on an `UP` snapshot would make a
recovery still in the intake stale, so an incident paged before the silence
would never close; on a removed snapshot it would swallow the `reason: removed`
close that `reconcile` performs.
The event's `time` is the release time, so a silence longer than the sink's
`max_age` does not expire the held page and it is not marked `late`. `since`
stays the original down time, so the receiver sees how long the outage has
lasted. A release logs `silence ended` at info with the target and whether a
page was sent; a target that had nothing withheld is not released and logs
nothing.

Once a down, an escalation or a flap for a withheld target is sent
normally, after its silence ended and before the next tick, the target
leaves the withheld set: the normal path has taken over, and releasing it
too would send a flap twice.

At startup the withheld set is empty, so nothing is released on the first
tick: an outage under a silence that ended while the collector was stopped is
detected fresh (D6).

### D5. One silence per target, keyed by its name

The API is keyed by target name: `POST /api/v1/silences` with
`{"target", "reason", "duration" | "ends_at"}` creates or replaces the
target's silence, and `DELETE /api/v1/silences/{name}` ends it early. The path
parameter is named `{name}` so the audit wrapper picks it up; the `POST`
handler sets the audit name from the body. `guard` gains a `silence.` branch
that logs `silence write` with key `target`. A replace answers 200 and a
create 201; both are audited as `silence.create`.

Replacing rather than refusing a second silence lets an operator extend a
window that is overrunning with no gap. A `DELETE` followed by a `POST` would
leave up to one tick in which a down target pages.

Only monitors the list shows can be silenced: YAML and UI monitors, not
learned (implicit) routers. While a silenced parent is down, its
dependents are `SUPPRESSED`, which never pages, so they need no silence of
their own. A silence on a parent that stays up does not hide a dependent's
own failure.

### D6. Store: `silences.json`, published to the notifier

`silence.go` holds a `silenceStore` with a mutex for writes, the file
`silences.json` in `collector.state_dir` written with `writeJSONAtomic` (mode
0600), and an `atomic.Pointer` to an immutable map from target name to
silence. The notifier reads only the pointer, so it never takes the store's
mutex, and the manager never holds its own mutex while the notifier waits.
Writes persist first and publish after, like routes. A failed write answers
500 and changes nothing.

Each entry stores `target`, `reason`, `created_by`, `created_at` and
`ends_at` (RFC 3339, UTC, second precision). A silence is active while
`now < ends_at`. Expired entries are dropped from the published map and the
file on the next write, and are never listed or applied.

The file is read only when the UI is on, at startup after the dynamic
monitors are merged, like `routes.json`. `--once` never reads it. With the UI
off, a present file is left unread with a warning and nothing is silenced.
An entry that has expired, names no listed monitor, or fails validation is
skipped with a warning and is dropped from the file at the next write.

A file that cannot be decoded is logged at error and startup continues with
no silences. This differs on purpose from `targets.json` and `routes.json`,
which stop startup: a lost silence only means pages go out, while a collector
that refuses to start pages nobody. The next silence write replaces the file.

Silences survive a restart because the file does. Outages that started under
a silence were never recorded as incidents (D2), so after a restart the target
starts in `UNKNOWN` as usual: if the silence is still active, its down is
withheld again; if the silence ended while the collector was stopped, its
down pages as a fresh outage, which is the "alert on expiry if still down"
rule.

### D7. Mandatory end, at most 24 hours ahead

A silence takes exactly one of `duration` (a Go duration such as `90m`) or
`ends_at` (RFC 3339). The end must be in the future and no more than 24 hours
after the request. There is no silence without an end and no way to make one
permanent.

24 hours covers an overnight or a day-long maintenance window. A forgotten
silence then hides a real outage for at most a day, and a longer window is a
deliberate daily renewal by `POST`, which the audit log records. A target that
needs to be quiet for a week should be deleted or have its routing changed,
not silenced. See "Open questions for the owner".

### D8. Identity and reason

`created_by` is the login tailscaled reports for the caller, or the node name
for a tagged node, from the same resolver the audit log uses
(`monitorManager.authz`). The body is decoded with `DisallowUnknownFields`, so
a client cannot send `created_by`. With no resolver, or when tailscaled cannot
identify the caller (possible only with `collector.authorization` off, which
denies unidentified callers otherwise), `created_by` is empty and the UI
shows "unknown".

`reason` is required, trimmed, at most 200 characters, and free of control
characters. It is stored, listed, logged and shown to every viewer, so the
how-to says not to put secrets in it.

### D9. A deleted monitor takes its silence with it

`DELETE /api/v1/targets/{name}` that succeeds also removes the monitor's
silence, so a new monitor created later under the same name is not silently
muted. A failure to rewrite `silences.json` there is logged and does not fail
the monitor delete; the stale entry is skipped at the next load. Editing a
monitor keeps its silence. A YAML target removed from the config is handled
at load (D6).

### D10. Metrics and logs

- `tailwatch_silences_active`: a gauge of active silences, computed at scrape
  time from the published map and the clock, registered when the UI is on.
- `tailwatch_notify_silenced_total{type}`: events the notifier withheld, by
  event type. It has no `sink` label because a silence acts before routing,
  and it is separate from `tailwatch_notify_dropped_total` so silences do not
  trip alerts on dropped notifications.
- Logs: `silence write` (audit, from `guard`), `notification silenced` (D2)
  and `silence ended` (D4), all at info.

### D11. No payload change

A released down is an ordinary `target.down` with an older `since`. Adding a
field would change all four golden sets and every receiver's parser for
little gain; the `silence ended` log line and the audit log say why the page
was late. Version 1 only adds fields, so one can be added later.

### D12. UI

Every monitor row, YAML or UI, gets a Silence button for editors. It opens a
small dialog with a duration choice (1h, 2h, 4h, 8h, 24h; default 2h) and a
required reason, and posts `{"target", "reason", "duration"}`. A silenced row
shows "Silenced until <local time> by <who>: <reason>" and, for editors, an
End silence button that sends the `DELETE`. Viewers see the note and no
buttons. The state badge still shows the real state. Server field errors are
shown in the dialog, scoped to it, as the route form does.

The pure helpers (`silenceNote`, `silencePayload`) live in a
`// --- silence: pure, no DOM; ui_silences_test.go runs this block ---` block,
ended by `// --- end silence ---`, and are tested under bun or node like the
route form. Reason text is set with `textContent`, never `innerHTML`.

## Boundaries

No CONTEXT.md boundary is crossed. Silences live in this collector's
`state_dir` and are read by no other collector. They withhold reports; they do
not act on the tailnet or the workload. Identity comes from tailscaled `WhoIs`;
tail-watch adds no login. No dependency is added.

No existing spec is contradicted without a delta: a new "Silenced target
events" requirement in `notification-events` makes the silence an exception to
"Target event triggers" and "Escalation events", and the authorization and
audit requirements are extended to the new endpoints.

## Risks / Trade-offs

- A silence created while a down is already queued but not yet sent (for
  example inside a Slack `group_wait`) does not recall it. Acceptable: the
  silence starts when it is created.
- A target silenced for its whole outage shows no open incident in
  `tailwatch_open_incidents`. `tailwatch_target_state` still shows it down.
- The end of a silence is seen up to one reconcile tick (1 s) late.
- Turning the UI off drops every silence's effect. That fails toward paging,
  which is the safe direction.

## Open questions for the owner

- Is 24 hours the right maximum, and should it be configurable (for example
  `collector.max_silence`)? The conservative fixed value is used for now.
- Should a released down carry a payload field (for example
  `silenced_since`) so receivers can tell a held page from a new outage? None
  is added for now (D11).
