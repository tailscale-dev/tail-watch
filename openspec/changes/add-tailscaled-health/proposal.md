# Proposal

## Why

The worst thing a monitor can do is page for every target when the real fault is its
own tailscaled. Today a collector whose tailscaled is `Stopped`, `NeedsLogin`, restarting,
or cut off from the network pages once per `network: tailnet` target, at whatever layer
the failure lands in, and nothing says the collector itself is blind.

`presence.go` already subscribes to the IPN bus, but it reads `Notify.State` only to mark
its peer view unseeded and drop the watch when tailscaled leaves `Running`. Its mask
(`NotifyInitialStatus|NotifyPeerPatches`) asks for neither the initial state nor health,
it never reads `Notify.Health`, and after a reconnect it seeds itself even when the
backend is not `Running`. Neither presence nor the classifier knows whether the collector
can reach the tailnet at all.

## What Changes

- Add a collector health watch (`selfhealth.go`): a second, self-only `WatchIPNBus`
  subscription (`NotifyInitialState|NotifyInitialHealthState`, no peer bits). Unlike
  presence, it keeps watching while tailscaled is not `Running`.
- The collector is **impaired** while any of these holds: the LocalAPI bus cannot be
  reached; the backend state is not `Running`; or tailscaled reports one of the health
  warnings `network-status`, `no-derp-home`, `login-state`, `wantrunning-false` or
  `warming-up`. Impairment starts at once and ends only after 30 seconds without any of
  these conditions.
- While impaired, every `network: tailnet` target is treated as having a down ancestor:
  `UNKNOWN` and `UP` targets move to `SUPPRESSED` with no event, a target that would go
  `DOWN` goes `SUPPRESSED` instead, `DOWN` targets stay `DOWN` and do not escalate.
  `network: local` targets keep alerting. When impairment ends, every suppressed target
  with no other down ancestor is released and rechecked through the existing release
  path, so a target that is really down then emits `SUPPRESSED -> DOWN`.
- One collector-level signal in place of N pages: new events `collector.impaired`
  (after 1 minute of continuous impairment, severity `page`) and `collector.recovered`
  (when an announced impairment ends), the log lines `collector impaired` and
  `collector recovered`, and new metrics `tailwatch_collector_impaired`,
  `tailwatch_tailscaled_state{state}` and `tailwatch_tailscaled_health_warning{warnable}`.
- The new events reach webhook, Slack and Teams sinks, and PagerDuty sinks by default,
  where `collector.impaired` triggers and `collector.recovered` resolves one alert keyed
  by the collector name.
- The watch is off with `collector.local_only` and in `--once`.

Delivers the ROADMAP.md `### Dogfooding Tailscale` item "Surface tailscaled's own health:
`Status().Health` and the backend state as a metric and as a classifier input".

## Capabilities

### New Capabilities

- `collector-health`: the self-only bus watch, which conditions impair the collector,
  enter and leave timing, metrics, logs, and when the watch is off.

### Modified Capabilities

- `dependency-suppression`: adds suppression of tailnet targets while the collector is
  impaired, and their release when it recovers.
- `alert-state-machine`: adds that a `DOWN` tailnet target does not escalate while the
  collector is impaired.
- `notification-events`: `Event types`, `Collector and test events`, `Severity of other
  events` and `Events exempt from filters` cover `collector.impaired` and
  `collector.recovered`; adds `Collector impairment event fields`.
- `pagerduty-sink`: `PagerDuty sink configuration` accepts and defaults to the two new
  events; adds `Collector impairment alert`.
- `slack-sink`, `teams-sink`: add how the two events render.

### Non-goals

- Related ROADMAP.md items not delivered: maintenance silences, the read-only status
  board, `target.degraded`, `tsnetEnv`, interactive diagnostics (`diagnose`), the
  declarative `tailscale serve` config, and HA subnet router visibility.
- A new failure layer. Failures while impaired keep their usual layer; the alerter gates
  them (see design D3).
- Pausing the heartbeat while impaired, a UI banner for impairment, and config keys for
  the 30-second settle and 1-minute event delay (open questions in the design).
- Changing presence's reconnect and seeding behavior.

## Impact

- **Code:** new `cmd/tail-watch/selfhealth.go`; `alert.go`, `alert_graph.go` (impairment
  flag, suppression, release, escalation gate); `event.go`, `config_sinks.go`,
  `notify.go`, `incidents.go`, `slack.go`, `teams.go`, `pagerduty.go` (new events);
  `main.go` (wiring, off in `local_only` and `--once`).
- **Tests:** `selfhealth_test.go`, `alert_suppression_test.go`, `alert_escalate_test.go`,
  `notify_test.go`, `event_test.go`, `config_sinks_test.go`, sink tests and goldens in
  `testdata/{payload,slack,teams,pagerduty}`, `teams_render_test.go`, `main_test.go`.
- **Docs:** `docs/reference/metrics.md`, `docs/reference/payload.md`,
  `docs/reference/config.md`, `docs/explanation/alert-state.md`,
  `docs/how-to/troubleshoot.md`, `docs/how-to/pagerduty-sink.md`, `CLAUDE.md`,
  `CHANGELOG.md`.
- **Root README.md:** the "Router-aware alerts" bullet in "What you get" gains one
  sentence: a collector whose own tailscaled is down sends one `collector.impaired`
  alert instead of paging for every target. No check type, sink type, failure layer or
  alert state is added, so `TestREADMEAgrees` is unaffected.
- **Dependencies:** none. `ipn.Notify.Health`, `health.State` and the `tsconst` warnable
  codes are in the pinned `tailscale.com v1.106.4`.
