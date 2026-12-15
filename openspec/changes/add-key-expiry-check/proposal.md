# Proposal

## Why

An expired Tailscale node key on a subnet router, exit node, or gateway silently drops traffic because routes fail closed. Today `tail-watch` only notices after the node stops answering checks, even though `PeerStatus.KeyExpiry` and `tailcfg.Node.KeyExpiry` are already delivered over the LocalAPI without any API key or credential. Reusing the `<window>|<severity>` and escalation machinery from `add-tls-expiry-window` lets operators warn early on an expiring key and page only when renewal becomes urgent.

## What Changes

- Add the `key-expiry` check type with optional window and severity:
  `key-expiry`, `key-expiry:<window>`, and `key-expiry:<window>|<severity>`.
  `<window>` uses the same `1h`–`3650d` day/hour format as `tls:` (default `7d`);
  `<severity>` is `warn` or `page`.
- Look up the target's owning peer from the live IPN bus view (`presence`) with
  fallback to `Status()` (`statusCache`), including `Status.Self`, and never
  matching subnet routes. Update `presence` from `PeerChange.KeyExpiry` patches.
- Pass when key expiry is disabled or expires at or after `now + window`; fail with
  `node key expires <RFC3339>: <name>` when an unexpired key expires inside the
  window, and `node key expired ...` when already expired. Apply `|<severity>` only
  to an unexpired key inside its window, so already-expired keys and status errors
  take the target's or route's severity and open one incident.
- Reject `key-expiry` on `network: local` targets and under `collector.local_only`,
  and reject equivalent `key-expiry` checks on the same effective window as
  duplicates.
- Classify `key-expiry` failures in `classify.go` without sending supplemental
  disco pings or ICMP probes (`unrouted` when no peer matches, `control` otherwise).
- Add a "Node key expiry" row with optional window and severity controls to the
  monitor UI.

Delivers the ROADMAP.md `### Dogfooding Tailscale` item "Node key-expiry check
(`key-expiry`)".

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `collector-config`: `Check syntax` accepts `key-expiry[:<window>[|<severity>]]`
  and rejects duplicate effective windows; `Collector section` rejects `key-expiry`
  in `local_only` mode.
- `reachability-checks`: `Checks follow the declared network path` rejects
  `key-expiry` on `network: local`; adds `Node key expiry check`.
- `failure-classification`: adds `Node key expiry failures`.
- `notification-events`: `Event severity` covers `key-expiry:` checks with
  `|<severity>`.
- `monitor-ui`: `Add and edit form` adds the Node key expiry check row.

### Non-goals

- Related ROADMAP.md items: `dns:` check, `discover:` tag discovery, HA subnet
  router redundancy visibility, Tailscale Services and Exit Node checks,
  `target.degraded`, `tsnetEnv`, `Status().Health`, interactive diagnostics
  (`diagnose`), maintenance silences, GitOps export/`SIGHUP` reload, richer `http:`
  assertions, and Read-only Tailnet Status Board.
- Polling the Tailscale HTTP API or storing any API token/OAuth credential.
- Adding a dedicated Prometheus expiry-timestamp gauge beyond prober series.
- Matching subnet routes as key owners or automatically renewing/disabling keys.

## Impact

- **Code:** `cmd/tail-watch/checks.go`, `cmd/tail-watch/peerkey.go`,
  `cmd/tail-watch/presence.go`, `cmd/tail-watch/config.go`,
  `cmd/tail-watch/classify.go`, `cmd/tail-watch/ui/app.js`.
- **Tests:** `checks_test.go`, `presence_test.go`, `config_test.go`,
  `classify_test.go`, `alert_escalate_test.go`, `main_test.go`,
  `ui_checks_test.go`, `ui_checks_browser_test.go`.
- **Docs:** `docs/reference/checks.md`, `docs/reference/metrics.md`,
  `docs/how-to/monitor-ui.md`, `CLAUDE.md`, `CHANGELOG.md`.
- **Root README.md:** the "What you get" checks bullet becomes **Six checks.** and names
  `key-expiry` with its own window and severity, because `TestREADMEAgrees` ties it to
  `knownCheckKinds()`, which gains `key-expiry`. No sink type, failure layer or alert
  state is added.
- **Dependencies:** none (`PeerStatus.KeyExpiry` / `Expired` and
  `PeerChange.KeyExpiry` already exist in pinned `tailscale.com v1.106.4`).
