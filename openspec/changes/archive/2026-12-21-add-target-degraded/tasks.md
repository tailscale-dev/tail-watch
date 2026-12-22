# Tasks

## 1. Configuration

- [x] 1.1 Add `degradeConfig` (`enabled`, `threshold`, `latency_ratio`, `latency_floor`), defaults (`false`, `3`, `3.0`, `50ms`), target overrides, and validation in `cmd/tail-watch/config.go`, and verify `go test ./cmd/tail-watch -run TestConfig` passes.
- [x] 1.2 Add table-driven tests for `defaults.degrade`, target overrides, and invalid values (`threshold <= 0`, `latency_ratio <= 1.0`, `latency_floor <= 0`) in `cmd/tail-watch/config_test.go`, and verify `go test ./cmd/tail-watch -run TestConfig` passes.
- [x] 1.3 Document `degrade` keys under `defaults` and targets in `docs/reference/config.md`, and verify markdownlint reports no errors on the edited file.

## 2. Event Payload and Sink Formatting

- [x] 2.1 Add `PreviousPath` (`previous_path`) and `BaselineLatencyMS` (`baseline_latency_ms`), reason constants (`path_relayed`, `latency_spike`), and `newDegradedEvent` (always `severity: warn`, omitting `layer`) in `cmd/tail-watch/event.go`, and verify `go test ./cmd/tail-watch -run TestEvent` passes.
- [x] 2.2 Add payload serialization and golden tests for `path_relayed` and `latency_spike` `target.degraded` events in `cmd/tail-watch/event_test.go` and `cmd/tail-watch/testdata/payload/`, and verify `go test ./cmd/tail-watch -run 'TestPayloadGolden|TestEvent'` passes.
- [x] 2.3 Update `EventDegraded` formatting in `cmd/tail-watch/slack.go` and `cmd/tail-watch/teams.go` to display target, reason, path change, and latency vs baseline, and verify `go test ./cmd/tail-watch -run 'TestSlack|TestTeams'` passes.
- [x] 2.4 Add Slack and Teams unit tests for `target.degraded` (and confirm PagerDuty continues to reject `EventDegraded`) in `cmd/tail-watch/slack_test.go`, `cmd/tail-watch/teams_test.go`, and `cmd/tail-watch/pagerduty_test.go`, and verify those tests pass.
- [x] 2.5 Document `target.degraded`, `previous_path`, `baseline_latency_ms`, and `reason` values in `docs/reference/payload.md`, and verify markdownlint reports no errors on the edited file.

## 3. Degradation Tracker and Metrics

- [x] 3.1 Implement `degradeTracker`, `DegradedNotice`, `path_relayed` detection, per-check EMA latency baseline (5-sample warm-up, alpha 0.2, frozen during spikes), `recover_threshold` re-arming, outage/flapping suppression, and Prometheus metrics (`tailwatch_target_degraded`, `tailwatch_target_latency_baseline_seconds`, `tailwatch_degraded_events_total`) in `cmd/tail-watch/degrade.go`, and verify `go build ./cmd/tail-watch` succeeds.
- [x] 3.2 Add a read-only `stateOf(name string) (State, bool)` helper on `alerter` in `cmd/tail-watch/alert.go` so `degradeTracker` can suppress warnings while `DOWN`, `SUPPRESSED`, or flapping without mutating alert state, and verify `go test ./cmd/tail-watch -run TestAlert` passes.
- [x] 3.3 Add table-driven tests using `tstest.Clock` covering opt-in disabled default, direct-to-DERP, direct-to-peer-relay, starting on DERP, warm-up suppression, latency floor, baseline freeze during spike, duplicate suppression, `recover_threshold` re-arming, `DOWN`/`SUPPRESSED`/flapping suppression, and metric values in `cmd/tail-watch/degrade_test.go`, and verify `go test -race ./cmd/tail-watch -run TestDegrade` passes.
- [x] 3.4 Document `tailwatch_target_degraded`, `tailwatch_target_latency_baseline_seconds`, and `tailwatch_degraded_events_total` in `docs/reference/metrics.md`, and verify markdownlint reports no errors on the edited file.

## 4. Notifier and Runtime Wiring

- [x] 4.1 Add `ObserveDegraded(DegradedNotice)` on `notifier` in `cmd/tail-watch/notify.go` that checks `silenceStore`, resolves candidate sinks via `routeTable`, filters via `SinkConfig.accepts` (never delivering to `min_severity: page`), and enqueues without touching `book` or `notification-state.json`, and verify `go test ./cmd/tail-watch -run TestNotify` passes.
- [x] 4.2 Wire `degradeTracker` into `startCollectors` in `cmd/tail-watch/main.go` (registering its metrics and skipping it under `--once`), and verify `go test ./cmd/tail-watch -run TestMain` passes.
- [x] 4.3 Add notifier integration tests confirming `target.degraded` reaches `min_severity: warn` sinks, is dropped by `min_severity: page` sinks, is withheld while silenced, and never opens or closes an incident in `cmd/tail-watch/degrade_notify_test.go`, and verify `go test -race ./cmd/tail-watch -run TestDegradeNotify` passes.

## 5. Web UI and Monitor API

- [x] 5.1 Add `degradedView` and `activeOf`/`setTargetConfig`/`removeTarget` methods on `degradeTracker` in `cmd/tail-watch/degrade.go`, and verify `go test -race ./cmd/tail-watch -run TestDegrade` passes.
- [x] 5.2 Add optional `dynamicDegrade` on `dynamicTarget` (`cmd/tail-watch/dynamic.go`), wire `degrade` into `monitorManager` (`cmd/tail-watch/monitor_api.go`) so `GET /api/v1/targets` returns `degraded` and create/edit/delete updates live tracker configs, and wire `m.degrade = degrade` in `cmd/tail-watch/main.go`.
- [x] 5.3 Add `Degraded` badge/summary line and collapsible "Degradation warnings" form controls in `cmd/tail-watch/ui/index.html`, `cmd/tail-watch/ui/app.js`, and `cmd/tail-watch/ui/style.css`.
- [x] 5.4 Add API tests for `degraded` on `GET /api/v1/targets` and `degrade` overrides on create/replace in `cmd/tail-watch/monitor_degrade_test.go`, and verify `go test -race ./cmd/tail-watch -run TestMonitorDegrade` passes.
- [ ] 5.5 Update `docs/reference/cli.md` if needed for the new optional `degrade`/`degraded` API fields, and run markdownlint.

## 6. Validation

- [x] 6.1 Run `mise run build` and verify `bin/tail-watch` builds cleanly.
- [x] 6.2 Run `go vet ./...` and verify zero issues.
- [ ] 6.3 Run `go test -race ./...` and verify all tests pass (including `TestREADMEAgrees`).
- [x] 6.4 Run `mise run lint` and verify golangci-lint passes.
- [x] 6.5 Run `mise run vulncheck` and verify govulncheck passes.
- [x] 6.6 Run `mise exec -- bunx markdownlint-cli2@0.24.2 "docs/**/*.md" "examples/**/*.md" "*.md"` and verify zero markdownlint errors.

## Workflow follow-up

- Review and archive `add-target-degraded` after implementation and validation pass, and update `ROADMAP.md` when it lands on `main`.
