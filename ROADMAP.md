# tail-watch Strategic Roadmap

## Vision

Pingdom inside the tailnet: poll devices and services, alert on state changes, and use the
tailnet's own view to say why a check failed. Boundaries are in [CONTEXT.md](CONTEXT.md).

This repo does not use GitHub issues for the roadmap. `/roadmap sync` checks each item against
commit history and archived OpenSpec changes and specs, and never files issues or pushes labels.
LOE key: `[S]` 1-2 hours, `[M]` half a day to a day, `[L]` multi-day.

## Immediate Focus

- [x] Archive the `add-teams-sink` OpenSpec change so `openspec/specs/teams-sink` exists [S]
- [x] Delete `tailnet-reachability-monitor-design.md`; point `openspec/config.yaml` and
  `CLAUDE.md` at `openspec/specs/` [S]
- [x] Add `/api/v1/routes`, `/api/v1/sinks` and `/api/v1/route-preview` to the endpoint
  table in `docs/reference/cli.md` [S]

## Near-Term Vision

Phase 2 of the original design, ordered by value to an operator who already runs it.

- [x] PagerDuty sink: Events API v2, `dedup_key` set to `target/check` so recoveries
  auto-resolve [M]
- [ ] PagerDuty live check: run `tail-watch notify-test` and a real down and recovery
  against an Events API v2 integration (`us` and `eu` if the account allows), and record
  any difference from the archived `add-pagerduty-sink` design. Needs a PagerDuty
  account [S]
- [ ] incident.io sink: HTTP alert source, `firing` and `resolved` paired by
  `deduplication_key`. OpenSpec change `add-incidentio-sink` drafted [M]
- [x] TLS expiry check. Also covers the `*.ts.net`
  certificates that Tailscale Services and Serve use [M]
- [x] Per-check TLS expiry window (for example `tls:443|14d`) and tiered severity, so a
  leaf can warn at 14 days and page at 3. The `tls:` check has a fixed 7-day window [M]
- [ ] Emit `target.degraded`: path warnings (direct to DERP or relay) with latency
  baselines, without paging [L]
- [ ] `tsnetEnv` collector for hosts without a daemon or root. It also unlocks setec where
  `local_only` rejects it today, and identity from `WhoIs` on the connection instead of
  from headers [L]
- [ ] Decide: under `tsnetEnv`, is an `icmp` check a startup error, or skipped with a
  warning and an `unsupported` metric? Gates the `tsnetEnv` item [S]
- [ ] Tag discovery (`discover:`): build targets from peer tags [L]
- [ ] Slack bot-token mode with threaded recoveries [L]
- [x] Publish a container image [M]
- [x] DNS / MagicDNS and split-DNS check (`dns:`): probe internal split-DNS resolvers
  behind a subnet router (`golang.org/x/net/dns/dnsmessage` over `netEnv.Dial`) or
  tailscaled's MagicDNS/split-DNS path (`local.Client.QueryDNS`), inheriting
  subnet-router dependency suppression [M]. `add-dns-check` asks tailscaled at
  `100.100.100.100` instead, because LocalAPI `dns-query` needs write access
  (root or the operator); a read-only `dns-query` is a gap to report to
  Tailscale.
- [x] Richer `http:` check assertions: support expected HTTP status codes (for example
  `302` or `401` on internal admin UIs), `HEAD` requests, and non-secret request headers
  while staying up/down only [S]
- [ ] Interactive layered diagnostics (`tail-watch diagnose` and UI drawer): expose the
  classifier pipeline (`route -> control -> tunnel -> lan -> service`) as an on-demand
  CLI trace (human and `--json`) and a singleflight-throttled read-only UI drawer [S]
- [ ] GitOps config export (`tail-watch export-config` and UI YAML export): emit dynamic
  targets and routes from `targets.json` and `routes.json` as Git-ready YAML without
  ever exporting resolved secret values [S]
- [x] Time-bounded maintenance silences: local, `WhoIs`-audited, `editor`-gated
  per-target silences (`POST /api/v1/silences`, UI mute control, persisted in
  `state_dir`) with mandatory expiry and alert-on-expiry if still down. Strictly
  collector-local; multi-collector silences stay in Alertmanager [M]

### Dogfooding Tailscale

Items that use more of Tailscale's own features, per the "Dogfooding Tailscale" section of
[CONTEXT.md](CONTEXT.md).

- [x] Identity-based UI authorization: `collector.authorization` reads a
  `viewer` or `editor` role from tailscaled `WhoIs` (or `WhoIsForService` when
  `service` is set). Off by default. `GET /api/v1/me` reports the role. The
  2026-10-16 spike still stands: an app grant to the host node's tag was
  required before serve forwarded the capability, and the name must be in a
  domain the operator controls [M]
- [x] Harden the audit identity: create, replace and delete lines take `user`,
  `node` and `tags` from `WhoIs`, and record `identity_mismatch` when
  `Tailscale-User-Login` disagrees. A local process can still claim an
  editor's address; the Unix-socket listener is the open item below [S]
- [ ] Close the local-process gap in UI identity: listen on a Unix socket
  (`collector.listen: unix:/path`, mode `0600`) that only `tailscale serve` and the
  collector's user can open, so a process on the host cannot forge `X-Forwarded-For` for
  an editor. Confirm first that `serve` can proxy to a Unix socket on the pinned version.
  Matters most for shared-namespace deployments such as the Compose layout and the
  ProxyGroup sidecar. Follows Identity-based UI authorization; `tsnetEnv` is the other
  route [M]
- [x] Surface tailscaled's own health: `Status().Health` and the backend state as a metric
  and as a classifier input, so a collector that is itself partitioned does not page for
  its targets. Confirm what `presence.go` already reads first [M]
- [ ] Declarative `tailscale serve` config for the systemd deployment, in place of the
  imperative `tailscale serve --service ... --bg`. Check which Tailscale version added
  it [S]
- [x] Node key-expiry check (`key-expiry`): monitor `PeerStatus.KeyExpiry` /
  `Node.KeyExpiry` via LocalAPI using the `<window>|<severity>` and escalation model
  from `tls:`, warning before a router or gateway key expires and fails closed [M]
- [ ] HA subnet router redundancy visibility: track standby routers alongside the
  primary route so losing HA redundancy (dropping to N=1 or failing over) surfaces while
  LAN targets stay up. Run a short live-tailnet spike first to confirm how standby
  routes appear in `PeerStatus.AllowedIPs` vs `Hostinfo.RoutableIPs` [M]
- [ ] Tailscale Services and Exit Node awareness: surface `local.Client.GetServices()`
  (`svc:*` VIPs and ports) in the peer picker and classifier, and add an `exit-node`
  check verifying `PeerStatus.ExitNodeOption` (offered and approved) alongside
  `tsping` [M]

## Future Vision (Long-Term)

Phase 3 and deferred ideas.

- [ ] Multi-collector quorum with shared state. Crosses the "no shared state" boundary;
  today quorum lives in Alertmanager [L]
- [ ] Devices-API discovery. Needs a credential, which crosses a boundary unless it stays
  opt-in through `*_env` / `*_file` [L]
- [ ] SNMP `sysUpTime` check for devices that block ICMP [M]
- [ ] Routes shared across collectors [L]
- [ ] Host-header allow-list against DNS rebinding for the UI [S]
- [ ] ProxyGroup sidecar support in the Tailscale operator itself [L]
- [ ] Decide: should targets also come from node attributes or tags in the policy file? [M]
- [ ] Decide: propose `cmd/tail-watch` upstream to tailscale/tailscale? [S]
- [ ] `SIGHUP` hot config reload: re-parse YAML and apply target, route, and default
  diffs live through `targetRegistry` without dropping unchanged target state; warn when
  `collector` or `sinks` changes need a restart [M]
- [ ] Active exit-node egress check (gated on `tsnetEnv`): verify real internet egress
  through a specific exit node inside an isolated `tsnetEnv` node; gated on `tsnetEnv`
  so it never changes the host `tailscaled`'s exit node [L]
- [ ] Read-only Tailnet Status Board: auto-refreshing status view grouped by site
  (building on `collector.authorization`'s `viewer` role) so anyone on the tailnet can
  check health without operator edit controls [M]

## Completed Milestones

### 2026-Q4

- [x] `watch-the-watcher`: two collectors check each other's `/healthz` through Tailscale
  Services; how-to and live check. Closed 2026-11-02. [S]
- [x] `setec-secrets`: `*_setec` keys beside `*_env` / `*_file` for sink and heartbeat secrets.
  Closed 2026-10-17. [M]
- [x] `teams-sink`: Teams Workflows webhook sink with Adaptive Cards. Closed 2026-10-04. [L]
- [x] `notification-routes`: named routes from YAML or the UI. Closed 2026-10-02. [L]
- [x] `proxygroup-sidecar`: `local_only` collector as a ProxyGroup sidecar. Closed
  2026-10-01. [L]
- [x] `monitor-ui`: save gated on a live probe. Closed 2026-10-01. [M]
- [x] `docs`: systemd deployment guide, example unit and VM test. Closed 2026-10-01. [M]

### 2026-Q3

- [x] `monitor-ui`: peer picker, check builder and name fill. Closed 2026-09-30. [M]
- [x] `docs`: Diataxis documentation restructure under `docs/`. Closed 2026-09-29. [M]
- [x] `monitor-ui`: opt-in monitor UI and `/api/v1`. Closed 2026-09-29. [L]
- [x] `notification-delivery`: webhook and Slack sinks, queues, incidents, heartbeat.
  Closed 2026-09-29. [L]
- [x] `alert-state-machine`: states, flap damping, suppression, restore. Closed
  2026-09-29. [L]
- [x] `failure-classification`: presence, failure layers, dependency learning. Closed
  2026-09-28. [L]
- [x] `collector-runtime`: binary, config, four checks, prober, `/metrics`. Closed
  2026-09-28. [L]

## Boundary Safeguards

From [CONTEXT.md](CONTEXT.md). An item that crosses one needs that boundary revisited
first.

- Not an NMS: up or down only.
- No changes to tailscaled or the control server.
- No shared state between collectors.
- Secrets only in `*_env` / `*_file` keys (and `*_setec`);
  never logged, persisted or shown.
- No credentials for discovery.
- Reports failures; never acts on them.
- New Go dependencies must be Tailscale-owned; upgrade `tailscale.com` on its own and
  keep the gvisor pin.
- Prefer Tailscale's own software and services; a non-Tailscale choice needs a written
  reason.
