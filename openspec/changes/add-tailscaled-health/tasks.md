# Tasks

## 1. Collector health watch

- [x] 1.1 Add `cmd/tail-watch/selfhealth.go`: the self-only `WatchIPNBus` watch (`NotifyInitialState|NotifyInitialHealthState`), reconnect with `util/backoff` capped at 30 s, the impairing and watched warning sets from `tailscale.com/tsconst`, the pure impairment decision, the 30 s settle and 1 minute announce timers, the three metrics, and the `collector impaired` / `collector recovered` / `tailscaled health changed` logs
- [x] 1.2 Add `cmd/tail-watch/selfhealth_test.go`: each impairing condition, each watched-only and ignored warning, unreachable bus, settle (including a condition returning inside the window), announce delay, short restart with no events, metric values, and the call order (own flag, then alerter, then notifier)

## 2. Alerter gate

- [x] 2.1 Add `alerter.SetCollectorImpaired` and the collector clause of `ancestorDown` for non-`local` targets in `cmd/tail-watch/alert_graph.go`; add the escalation gate and the consecutive-failure restart for `DOWN` non-`local` targets on recovery in `cmd/tail-watch/alert.go`; add a query for the targets the impairment holds in `SUPPRESSED`
- [x] 2.2 Add tests in `cmd/tail-watch/alert_suppression_test.go` (UP, UNKNOWN, held and releasing targets suppressed; local target unaffected; DOWN stays DOWN and recovers; release rechecks; one really-down target emits `SUPPRESSED -> DOWN`; a target with a down parent stays suppressed) and `cmd/tail-watch/alert_escalate_test.go` (no escalation while impaired; escalation counts only failures after recovery)

## 3. Events and sinks

- [x] 3.1 Add `collector.impaired` and `collector.recovered` to `EventType`, `knownEventTypes`, and PagerDuty's allowed and default `events` in `cmd/tail-watch/config_sinks.go`; add the event constructors and the `tailscaled` payload object in `cmd/tail-watch/event.go`
- [x] 3.2 Add the notifier entry points that enqueue the two events (no incident, routes and `match` ignored) in `cmd/tail-watch/notify.go`, and the new types in every `EventType` switch in `cmd/tail-watch/incidents.go`
- [x] 3.3 Render the two events in `cmd/tail-watch/slack.go`, `cmd/tail-watch/teams.go` and `cmd/tail-watch/pagerduty.go` (trigger/resolve, dedup key `tail-watch-collector:<collector>`)
- [x] 3.4 Add tests and goldens: `event_test.go`, `notify_test.go`, `config_sinks_test.go`, `slack_test.go`, `teams_test.go`, `pagerduty_test.go`, `testdata/{payload,slack,teams,pagerduty}/collector-*.json`, and rows for the new Teams goldens in `teamsHeadlineColors` in `teams_render_test.go`

## 4. Wiring

- [x] 4.1 Start the watch in `startCollectors` in `cmd/tail-watch/main.go` after the alerter and notifier exist, never with `collector.local_only` or `--once`
- [x] 4.2 Add `cmd/tail-watch/main_test.go` cases: no watch and no collector health metrics in local-only mode

## 5. Docs

- [x] 5.1 Update `docs/reference/metrics.md`, `docs/reference/payload.md`, `docs/reference/config.md` (event types, PagerDuty default events), `docs/explanation/alert-state.md` (collector impairment), `docs/how-to/troubleshoot.md` (the two log lines), `docs/how-to/pagerduty-sink.md`, `CLAUDE.md` (layout note for `selfhealth.go`) and `CHANGELOG.md` (Unreleased)
- [x] 5.2 Add the impairment sentence to the "Router-aware alerts" bullet of the root `README.md`

## 6. Validation

- [x] 6.1 `go build ./...`, `go vet ./...`, `go test ./...` (`mise run check`, including golangci-lint), `mise run vulncheck`
- [x] 6.2 `openspec validate add-tailscaled-health --strict`, `openspec validate --specs --strict`, markdownlint-cli2 0.24.2
- [x] 6.3 Live check on `scripts/live-stack.sh` with one fixture really down: impair the collector's tailscaled (`tailscale down` restarts the container under containerboot, so flush the collector's `eth0` address to raise `network-status`); expect `collector.impaired`, no `target.down`, the metrics, then after restoring the network `collector.recovered` and one `target.down` for the really-down target only

## 7. Review fixes

- [x] 7.1 PagerDuty collector `dedup_key` `tail-watch-collector:<name>` (hashed past 255 characters), with a collision test against a target named `tail-watch-collector`
- [x] 7.2 `resetImpairedDownLocked` gives each affected DOWN target a new generation, with a test of an in-flight failure crossing recovery at `fail_threshold: 1`
- [x] 7.3 Persist an announced impairment in `notification-state.json` and restore it at startup (D8), with a process-restart test whose trigger was acknowledged
- [x] 7.4 Schedule tailnet targets only after the health watch's first message or connection error, at most 5 seconds (D9), with tests for the broken-network start and an undelayed local target
- [x] 7.5 Save the collector name with the impairment record and use it for the restored `collector.recovered` (falling back to the current name for a record without one); test a rename across a restart, the connection-error startup path, and the restored tailscaled state and warnings
- [x] 7.6 Record the impairment only when a sink queued `collector.impaired`, and always clear it when the impairment ends; test the `nextDue` ordering under one overdue advance and the backoff reset after a long session
- [x] 7.7 Apply health deadlines already due before a new bus note or a lost bus, so a note cannot cancel an overdue settle; test that a `network: local` target still escalates while the collector is impaired
