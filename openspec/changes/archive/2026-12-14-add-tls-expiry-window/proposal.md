# Proposal

## Why

The `tls:` check fails at a fixed 7 days before expiry and pages at the
target's severity. Operators want a renewal that stalls to warn early and page
only when it is urgent, for example a `warn` at 14 days and a `page` at 3. Today
that takes two targets on one address. A target that is already `DOWN` also stays
silent when a second, more urgent check fails, so a warn incident never becomes a
page.

## What Changes

- A `tls:` check takes an optional expiry window and an optional severity:
  `tls:<port>|<window>` and `tls:<port>|<window>|<severity>`. The window is a whole
  number of days or hours (`14d`, `36h`, 1 hour to 3650 days); the severity is `warn`
  or `page`. A bare `tls:<port>` keeps the 7-day window and its exact check string.
- A `target.down` takes its severity from the tripping check when that check sets one,
  ahead of the target's route and the target's own `severity`. A check's severity
  applies only when the leaf expires inside its window: an unreachable endpoint or a
  certificate that does not verify fails every tier alike and takes the target's
  severity, so it opens one incident.
- **Escalation.** While a target is `DOWN`, a check that reaches `fail_threshold` with a
  higher severity than the open incident's replaces that incident:
  - a `target.recovered` with `"reason": "escalated"` closes the open incident
  - a new `target.down` opens at the higher severity
  - each event is routed on its own, and an incident never drops in severity before
    recovery
- When several checks are at their threshold at the moment the target goes `DOWN`, the
  down takes the highest severity among them.
- Slack and Teams show an escalated close as `ESCALATED ... see the next alert`, in the
  warning style.
- The monitor UI's TLS row gains an expiry-window field and a severity select.

No breaking changes. The new values of `reason` and `check` are additive within
payload `version: 1`.

This is a large change: it adds a transition to the alert state machine as well as a
check option.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `collector-config`: `Check syntax` accepts the window and severity on `tls:`.
- `reachability-checks`: `TLS expiry check` uses the check's window instead of a fixed
  7 days.
- `alert-state-machine`: a `DOWN -> DOWN` escalation transition, and the tripping check
  chosen by severity when several checks trip together.
- `notification-events`:
  - event severity takes a check's own severity first
  - event types cover escalation
  - a new incident-escalation requirement
- `slack-sink`: `Message content` renders an escalated close.
- `teams-sink`: `Card content` renders an escalated close.
- `monitor-ui`: `Add and edit form` gives the TLS row a window and a severity.

Delivers the ROADMAP.md Near-Term item "Per-check TLS expiry window (for example
`tls:443|14d`) and tiered severity".

### Non-goals

- A severity suffix on check kinds other than `tls:`. `http:` already uses `|` for
  its body text.
- Lowering an incident's severity while the target stays `DOWN`.
- `target.degraded`: path warnings and latency baselines (a separate ROADMAP item).
- A per-check `fail_threshold`.
- Per-check severities in the monitor UI's routing preview. It still previews the
  monitor's own severity, so a `|warn` tier's down may reach fewer sinks than shown.

## Impact

- **Code:**
  - `cmd/tail-watch/checks.go`: parse, window, check severity
  - `event.go`: severity order, `mapEscalate`, `reasonEscalated`
  - `alert.go`: trip choice and escalation
  - `notify.go`: `escalateLocked`
  - `slack.go` and `teams.go`
  - `ui/app.js` and `ui/style.css`
- **Tests:**
  - parse and window tables
  - `alert_escalate_test.go` and `notify_escalate_test.go`
  - new payload, Slack and Teams goldens, and a `teamsHeadlineColors` row
  - UI conversion tables and three Playwright tests
- **Docs:**
  - `docs/reference/checks.md` and `docs/reference/payload.md`
  - the new `docs/how-to/tls-expiry-tiers.md`, linked from `docs/README.md`
  - `CHANGELOG.md`
- **Receivers:** a webhook receiver keyed on `down_event_id` sees one incident closed
  with `reason: escalated` and a new one opened. The PagerDuty and incident.io sinks in
  `add-pagerduty-sink` and `add-incidentio-sink` dedup on `<target>/<check>`, so each
  tier is its own alert there and each one resolves.
- **Root README.md:** two "What you get" bullets change. The checks bullet says a `tls`
  check has its own window and severity, and the "One alert per outage" bullet says an
  open warning escalates to a page. No check kind, sink type, failure layer or alert
  state is added.
- **Dependencies:** none.
