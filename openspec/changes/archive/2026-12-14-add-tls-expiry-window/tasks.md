# Tasks

## 1. Check syntax and window

- [x] 1.1 Parse `tls:<port>[|<window>[|<severity>]]` in `checks.go`; keep `String()` of a bare `tls:<port>` unchanged
- [x] 1.2 Use the check's window in the leaf date check; default 7 days
- [x] 1.3 Parse and round-trip table in `config_test.go`; per-check window subtest in `TestTLSCheck`

## 2. Severity order

- [x] 2.1 `downSeverity`: check severity, then live route, then target, in `event.go`
- [x] 2.2 Payload golden `target.down.check-severity`

## 3. Alert state machine

- [x] 3.1 Escalate a `DOWN` target to a higher-severity check with a `DOWN -> DOWN` transition
- [x] 3.2 Pick the highest-severity check at a shared threshold when entering `DOWN`
- [x] 3.3 `alert_escalate_test.go`: higher, lower, target-severity, restored, grace-hold and flapping cases
- [x] 3.4 `tlsCheck.severityFor(err)`: the check's severity only for an unexpired leaf inside the window; `certExpiryError.expired`
- [x] 3.5 Escalate on a check's latest failure, the tripping check included, and carry that failure in the trip
- [x] 3.6 `TestTiersFailingAlike` (refused, expired, not yet valid), `TestTLSSeverityFor`, same-check escalation, `TestWarnTierPortClosedPages`

## 4. Notifier

- [x] 4.1 `mapEscalate`; `escalateLocked` closes with `reason: escalated` and opens the higher down
- [x] 4.2 `notify_escalate_test.go`: per-sink routing with `min_severity: page`, no de-escalation, reconcile of a dropped escalation
- [x] 4.3 Payload golden `target.recovered.escalated`
- [x] 4.4 Ignore an escalation candidate that names no check (a restored snapshot); `TestRestoredWarnIncidentEscalates`

## 5. Slack and Teams

- [x] 5.1 Render an escalated close as `ESCALATED ... see the next alert` in the warning style
- [x] 5.2 Slack golden `recovered-escalated`; Teams golden `escalated` and its `teamsHeadlineColors` row

## 6. Monitor UI

- [x] 6.1 TLS row window field and severity select in `app.js`, with `7d` written for a severity with no window
- [x] 6.2 Conversion and round-trip cases in `ui_checks_test.go`
- [x] 6.3 Playwright: build tiers, edit round trip, bad window shown on its row

## 7. Docs

- [x] 7.1 `docs/reference/checks.md`, `docs/reference/payload.md`
- [x] 7.2 `docs/how-to/tls-expiry-tiers.md`, linked from `docs/README.md`
- [x] 7.3 `CHANGELOG.md`
- [x] 7.4 Root `README.md` "What you get": the `tls` checks bullet and the escalation on the "One alert per outage" bullet

## 8. Verification

- [x] 8.1 `mise run check`; mutation checks on escalation, trip choice, the notifier comparison, check severity, the window and the UI default
- [x] 8.2 Live run on the Docker live stack, with a real `*.ts.net` certificate and two Slack sinks:
  - a warn down
  - escalation to page when `tcp:8080` failed, with the page-only sink receiving just the page
  - a restart that restored the page incident and recovered it to both sinks
  - after D6: both tiers on a closed port opened one page incident with no escalation, and a warn-only tier
    whose port then closed escalated once to page on the same check (`pager` got only the page)
- [x] 8.3 Same-round tiers: decided as design D6 (a check's severity applies only to an in-window expiry)
- [x] 8.4 Reject equivalent `tls:` checks as duplicates (`probeKey`: port and effective window); `TestConfigValidation` cases and `TestUIBrowserTLSEquivalentRowsRejected`
- [x] 8.5 Local review (codex and grok) before the PR
- [x] 8.6 Archive the change and tick the ROADMAP.md item
