# Design

## Context

Severity belongs to a target, or to its route, and a target is only `UP` or
`DOWN`. The notifier keeps one open incident per target. A `target.recovered`
copies the severity, check and id of the down it closes, and goes only to the sinks
that took that down. Once a target was `DOWN`, a second failing check emitted
nothing (the "Partial recovery" scenario in `alert-state-machine`). Tiered TLS
expiry therefore needs a way for a `DOWN` target to become more urgent.

This design was prototyped and tested before the specs were written.

## Goals / Non-Goals

**Goals:**

- Set the window per `tls:` check, and the severity of the down that check trips.
- Escalate a `DOWN` target to a higher severity without new event types, and
  without new per-sink delivery state.
- Repair a dropped escalation from the alert snapshot, as dropped downs and
  recoveries already are.

**Non-Goals:**

- A severity on other check kinds.
- De-escalation within an incident.
- Changing the alerter's `UP`/`DOWN` model or adding a `degraded` state.

## Decisions

### D1. Syntax: `tls:<port>|<window>|<severity>`, positional

The window comes before the severity, so a severity needs a window: write
`tls:443|7d|warn` to keep the default. A bare `tls:443` keeps `String() == "tls:443"`.

That string matters because it is:

- the alerter's per-check key
- the metric label
- the incident's `check`
- what the goldens record

so existing state and dashboards do not move. `tls:443` and `tls:443|7d` are distinct
strings that probe alike, so config validation rejects the second as a duplicate
(`probeKey`: port and effective window). Two severities on one port and window are
rejected too: they always fail together, which is the three-message case D6 avoids.
The UI shows the error on the second row.

The window is days or hours only, from 1 hour to 3650 days, the cap keeping
`now + window` from overflowing. Go duration syntax is not accepted, because `14d`
is not a Go duration and `336h` reads worse.

The UI's TLS row writes `7d` when the operator picks a severity and leaves the window
empty.

*Alternatives:*

- A YAML mapping per check: it breaks the "a check is one string" contract that the
  API, `targets.json` and the UI rows rely on.
- A generic `@severity` suffix on every kind: `@` appears in `http:` URLs and body
  text.

### D2. Severity order: check, then route, then target

`target.down` takes the tripping check's severity when it sets one. Otherwise it
takes the live route's, then the target's (default `page`). The check is the most
specific statement, and an operator who writes `|warn` on a page target means it.

The alerter cannot see the live route table, so it estimates severity from the
check (for the failure in hand, see D6) and then `Target.Severity`. Config load copies a route's severity into that
field. The notifier decides with the live table.

### D3. Escalation is close-then-open, decided by the notifier

- **Alerter:** while a target has an open incident, is not flapping and is not being
  released, a check at or above `fail_threshold` whose latest failure has a higher
  estimated severity than the trip becomes the tripping check, and the alerter emits
  `DOWN -> DOWN`. The new trip carries that latest failure, not the error frozen when
  the check first opened, because the notifier ranks the error the transition carries;
  ranking one error and sending another would emit candidates the notifier refuses.
  This includes the tripping check itself: a warn tier whose port then closes now
  fails at the target's severity and escalates. `downSince` does not move. A restored incident has no tripping
  check, so it ranks below every check, and its first threshold crossing emits a
  candidate.
- **Notifier:** a down for a target with an open incident is now an escalation
  candidate (`mapEscalate`); before this change it was ignored. If its severity outranks
  the open incident's, the notifier:
  1. closes that incident with a `target.recovered` and `reason: escalated`
  2. opens a new incident with a fresh `target.down`, routed as any down is

  Otherwise nothing happens.
- **Reconcile:** a dirty `DOWN` snapshot goes through the same comparison, so a
  dropped escalation is repaired. A snapshot that names no tripping check (a restored
  incident before any check trips) is never a candidate: the notifier would read the
  target's severity and escalate a restored `warn` incident to a `page` with an empty
  check.

Why close-then-open:

- Per-sink delivery state, the persisted `notification-state.json`, restore, and
  "Recoveries follow their pages" all work unchanged.
- A sink with `min_severity: page` never saw the warn, so it gets no escalated close;
  it gets the page down and later its recovery.
- The PagerDuty and incident.io sinks dedup on `<target>/<check>`, so each tier is
  its own alert there and each one resolves.

*Alternative:* raise the open incident's severity in place, with a new event type
or a re-sent down. That needs per-sink escalation state (a page-only sink must get
the escalation and then a recovery for a down it never saw) and a new persisted
field. A receiver filtering `events: [target.down]` would also drop a new event type.
Rejected as larger and riskier.

*Cost:* for a moment the warn incident shows as resolved before the page opens.
Slack and Teams render that close as `ESCALATED ... see the next alert`, in the
warning style, not as a green recovery.

### D4. Highest severity at trip time

When a target goes `DOWN`, the alerter picks, among checks whose latest result failed
at or above `fail_threshold`, the one with the highest estimated severity. On a tie it
keeps the check that tripped. This matters after a grace hold or a suppression
release, where several checks may already be at the threshold.

### D6. A check's severity applies only to an in-window expiry

`tls:443|14d|warn` sets the severity of a failure only when the leaf is still valid
and expires inside the window (`certExpiryError` with `expired` false). Every other
failure takes the route's or target's severity: a refused or timed-out dial, a chain
or name that does not verify, a leaf not yet valid, and a leaf already expired (with
`insecure_tls`; without it the handshake fails verification).

The window is the only thing that differs between tiers on one port, so only an
in-window expiry can fail one tier and not another. Any other failure fails every
tier alike; giving it a tier's severity made the warn tier trip first and the page
tier escalate 77 ms later (seen live on 2026-12-14), three notifications for one
outage. With D6 every tier failing alike ranks equal, D4 keeps the first, and the
target opens one incident at its own severity.

The rule lives on the check (`severityFor(err)`), and both the alerter and the
notifier call it with the error the transition carries.

*Alternatives:* let an escalation replace a down no sink has attempted (it still
sends three messages to a sink without batching, which has already sent the warn), or
accept and document the three messages.

### D5. No de-escalation

A lower-severity check, or the page tier passing while the warn tier still fails,
never lowers the open incident. It stays at its severity until the target recovers.

## Risks / Trade-offs

- **[A new monitor already inside the page window → three notifications]** Both
  tiers fail on expiry, each counts to `fail_threshold` on its own probe, and the
  warn tier can get there a moment first. D6 removes the common case (an unreachable
  endpoint); this one is rare and documented in the how-to.
- **[One failure of another kind escalates]** The check is already at its threshold,
  so a single refused dial during a warn incident escalates to page without counting a
  fresh `fail_threshold`. The check has been failing throughout, and severity only
  rises, so a blip cannot oscillate the incident.
- **[A live route edit can escalate]** A route raised from `warn` to `page` during an
  incident escalates it at the next candidate, such as a dirty reconcile or another
  check's threshold crossing. Before this change the route was read only when the
  incident opened.

## Migration Plan

None. A config with only bare `tls:<port>` behaves exactly as before. Rolling back
to a binary without this change fails to load a config that uses the new syntax, and
names the check.

## Open Questions

None.
