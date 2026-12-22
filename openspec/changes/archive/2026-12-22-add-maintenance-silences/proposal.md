# Proposal

## Why

Planned maintenance pages people. A router reboot, a NAS firmware update or a
Service migration takes a target down on purpose, and tail-watch sends the same
`target.down` it sends for a real outage. Today the only ways to stop that are
to delete the monitor, edit the YAML, or turn a sink off. Each loses
monitoring for longer than the window and is easy to forget to undo. Operators
who get paged for their own maintenance learn to ignore pages.

A silence withholds a target's pages for a bounded time and then hands the
target back to normal alerting. If the target is still down when the silence
ends, the page that was held goes out then.

## What Changes

- Add per-target maintenance silences to the monitor API:
  `GET /api/v1/silences`, `POST /api/v1/silences` and
  `DELETE /api/v1/silences/{name}`. `GET` needs `viewer`; writes need
  `editor`, go through the existing Content-Type, Origin and audit guard, and
  log as `silence write` with ops `silence.create` and `silence.delete`.
- A silence names one listed monitor (from the config file or the UI), a
  required reason, and an end: a `duration` or an `ends_at`, at most 24 hours
  ahead. There is no silence without an end. A target has at most one silence;
  a second `POST` replaces it, so a window can be extended with no gap.
- `created_by` is the caller's login, or node name for a tagged node, as
  tailscaled `WhoIs` reports it. It is never read from the request body.
- Silences are stored in `silences.json` under `collector.state_dir` with the
  same atomic write as `targets.json` and `routes.json`, and survive a restart.
- A silence withholds notifications only. While a target is silenced, a down,
  an escalation or a flapping event for it is not sent and opens no incident.
  The alert state, `tailwatch_target_state`, the UI state and the logs keep
  tracking the real state. A recovery for an incident that was paged before
  the silence still goes out.
- When a silence ends, by expiry or by `DELETE`, a target that is still `DOWN`
  gets one `target.down` (or the escalation it would have had). A target that
  recovered during the silence gets nothing.
- `GET /api/v1/targets` carries each silenced monitor's silence. The monitor
  UI gets a Silence control on every row for editors, and shows who silenced a
  monitor, why, and when the silence ends.
- New metrics `tailwatch_silences_active` and
  `tailwatch_notify_silenced_total{type}`.

This delivers the ROADMAP.md near-term item "Time-bounded maintenance
silences".

Non-goals:

- Silences shared across collectors. They are collector-local by design
  (CONTEXT.md: no shared state between collectors); multi-collector silences
  stay in Alertmanager.
- Silences by site, tag, route or name pattern, recurring maintenance
  schedules, and silencing learned (implicit) routers by name. While a
  silenced parent is down, its dependents are `SUPPRESSED` and do not page.
- Silences in the YAML config file or from the CLI. The UI and its API are
  the only way to create one.
- A new payload field or event type. Receivers see an ordinary `target.down`.
- Related ROADMAP.md items this change does not deliver: exporting UI targets
  and routes as YAML, and any acting on failures.

## Capabilities

### New Capabilities

- `maintenance-silences`: the silence store, the silence API and its
  validation, which notifications a silence withholds, what is sent when it
  ends, restart behavior, logs and metrics.

### Modified Capabilities

- `notification-events`: a new "Silenced target events" requirement makes the
  silence an exception to "Target event triggers" and "Escalation events".
- `ui-authorization`: "Roles and what they allow" lists the silence endpoints
  under `viewer` and `editor`.
- `monitor-management`: "Write audit log" covers silence writes, and
  "Cross-site request rejection" covers every `/api/v1` write, not only
  monitor changes.
- `monitor-ui`: a new "Silence control" requirement, and "Role-aware controls"
  hides the Silence control from viewers.

## Impact

- Code: new `cmd/tail-watch/silence.go` (store, file, validation) and
  `cmd/tail-watch/monitor_silences.go` (handlers), with tests next to them.
  `notify.go` withholds silenced events and releases them when a silence
  ends; `notify_metrics.go` adds the counter; `monitor_guard.go` registers the
  routes and audit message; `monitor_api.go` adds the silence to the list
  view and drops it when a monitor is deleted; `main.go` loads the store and
  wires it to the notifier and the manager. `ui/app.js`, `ui/index.html` and
  `ui/style.css` add the control.
- State: new `silences.json` in `collector.state_dir`, mode 0600. The
  notification snapshot format is unchanged.
- API: three new endpoints and an optional `silence` object on monitor list
  rows. Existing endpoints are unchanged.
- Dependencies: none.
- Docs: a how-to page, `docs/reference/cli.md` (endpoints and roles),
  `docs/reference/metrics.md`, `docs/README.md`, `docs/how-to/monitor-ui.md`
  and `CHANGELOG.md`.
- Root README.md: the "An opt-in monitor UI" bullet under "What you get"
  gains silences, and the docs table's "Get alerts" row links the new how-to.
  No check kind, sink type, failure layer or alert state changes.
