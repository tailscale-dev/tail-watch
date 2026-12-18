# Changelog

<!-- markdownlint-disable MD024 -->

## 0.4.0 - 2026-12-18

### Added

- The collector watches its own tailscaled. While that daemon is unreachable,
  not `Running`, or reporting an impairing health warning, tailnet targets are
  suppressed and one `collector.impaired` alert replaces a page per target.
  `collector.recovered` is sent when an announced impairment ends. A restart
  restores that record and sends one `collector.recovered` with the original
  `since`, `error`, and collector name once tailscaled is healthy, so a rename
  still resolves the alert. A record saved without a name uses the current
  collector name. A tailscaled that is still impaired does not send a second
  `collector.impaired`. At startup, tailnet targets wait for the first health
  message or connection error, at most 5 seconds. Targets on `network: local`
  are unaffected. See
  [Alert state](docs/explanation/alert-state.md).
- A maintenance silence withholds `target.down`, escalation and flapping for one
  monitor for up to 24 hours. Create it in the monitor UI or with
  `POST /api/v1/silences`. A monitor that is still down when the silence ends
  pages then, and `since` stays at the original failure. See
  [Silence a monitor](docs/how-to/silence-a-monitor.md).
- An `http:` check can expect a status set (`status=401`, `status=2xx,302`)
  and send `HEAD`. A target's `http_headers` adds non-secret request headers
  to every `http:` check on it. With `collector.authorization` on, viewers
  see header names with the value `[redacted]`. A failed body text check on
  a target with `http_headers` reports no body excerpt, since the server may
  echo a header value. Redirects are still not followed. See
  [Checks](docs/reference/checks.md).
- `dns:<name>[|<type>[|<expect>]]` looks a name up at the target, which is the
  resolver (`A` or `AAAA`, default `A`). An expected address must be one of the
  answers. `100.100.100.100` or `fd7a:115c:a1e0::53` asks tailscaled, including
  split DNS when the node accepts tailnet DNS. The monitor UI has a DNS lookup
  row. See [Checks](docs/reference/checks.md).
- A `pagerduty` sink opens a PagerDuty alert through the Events API v2 on
  `target.down` and resolves it on `target.recovered`, with `dedup_key`
  `<target>/<check>`. The integration key comes from `routing_key_env`,
  `routing_key_file` or `routing_key_setec`, is added at send time and is never
  queued. `region: eu` posts to the EU endpoint. See
  [Send alerts to PagerDuty](docs/how-to/pagerduty-sink.md).
- `tls:<port>` checks the certificate a service presents. It fails when the leaf expires
  within 7 days or is not yet valid, and it verifies the owning peer's MagicDNS name, so a
  Tailscale IP, a short name and a `*.ts.net` name all work. `insecure_tls` skips chain and
  name verification but still checks the leaf dates. The monitor UI has a TLS certificate
  row. See [Checks](docs/reference/checks.md).
- A `tls:` check takes an expiry window and a severity: `tls:443|14d|warn` and
  `tls:443|3d|page` on one target warn at 14 days and page at 3. A check's severity
  applies only when the leaf expires inside its window; an unreachable server or a
  certificate that does not verify takes the target's severity, so it pages once. While
  a target is `DOWN`, a failure with a higher severity escalates the incident: a
  `target.recovered` with `"reason": "escalated"` closes it and a new `target.down`
  opens at the higher severity, keeping the outage's `since`. A parent's outage does
  not escalate its children. Two `tls:` checks on one target with the same port and
  window, such as `tls:443` and `tls:443|7d`, are rejected as duplicates. The monitor
  UI's TLS row has window and severity fields. See
  [Warn before a certificate pages](docs/how-to/tls-expiry-tiers.md).
- `key-expiry` (with optional `:<window>` and `|<severity>`) checks a tailnet
  peer's node key expiry via LocalAPI (`presence` and `Status()`, including the
  collector node itself), supporting the same tiered window escalation and
  monitor UI controls as `tls:`. Peers with key expiry disabled pass, and
  subnet routes never match. See [Checks](docs/reference/checks.md).
- A how-to for running two collectors that monitor each other. See
  [Watch the watcher with a second collector](docs/how-to/watch-the-watcher.md).

### Changed

- Go is 1.27.5, in the module, the toolchain pin and the container image.
- `tailscale.com` is 1.106.4, and the examples and Compose files run the
  `tailscale/tailscale:v1.106.4` image to match.
- The container image is built on Alpine 3.25.
- The container image creates `/var/lib/tail-watch` with mode `0700`, so the collector
  no longer warns that `state_dir is readable by group or others`, and a new Compose
  volume mounted there takes the same mode.
- `examples/compose.yaml` mounts a `tail-watch-state` volume at `/var/lib/tail-watch`, so
  open incidents, disk queues, and UI monitors and routes survive a restart.
- A sink whose `events` list omits `collector.impaired` and `collector.recovered`
  hears nothing while the collector is impaired. Add both events to that list.
  See [Configuration](docs/reference/config.md).

### Fixed

- A `webhook` sink with `status_url` was rejected with "status_url is only valid for a
  slack sink", but Teams and PagerDuty sinks accept it too. The error now reads
  "status_url is not valid for a webhook sink".
- The monitor form's certificate checkbox reads "Skip certificate verification for HTTP
  and TLS checks". `insecure_tls` has covered `tls:` checks since they were added, but
  the label named only HTTP.
- `examples/compose.yaml` passes `OPS_WEBHOOK_URL`, `OPS_WEBHOOK_SECRET`,
  `SLACK_WEBHOOK_URL`, `TEAMS_WEBHOOK_URL`, `PD_ROUTING_KEY` and `HEARTBEAT_URL` through
  to tail-watch. Before, no variable reached the container, so the stack could not start
  with the sinks in `examples/tail-watch.yaml`.
- `notify-test --sink <name>` reads the sink's `*_setec` secrets. It used to fail with
  `setec is not configured` even when the store had fetched them.
- Slack and Teams no longer cut a long error message in the middle of a multi-byte
  character, which left invalid UTF-8 in the message.

## 0.3.0 - 2026-10-23

### Added

- `collector.authorization` limits the monitor UI and API by tailnet identity. The
  collector asks `tailscaled` who the caller is and reads their app capability grant,
  which gives the `viewer` or `editor` role. With the section unset, every request is
  permitted as before. See [Give the monitor UI viewer and editor roles](docs/how-to/monitor-ui-roles.md).
- `collector.setec` reads sink and heartbeat secrets from a setec server, through
  `url_setec`, `secret_setec`, `headers_setec` and `heartbeat.url_setec`. A value
  changes after the next `poll_interval`. See
  [Read secrets from setec](docs/how-to/setec-secrets.md).
- A how-to and `examples/fly/` for running a second collector on Fly.io, to monitor the
  tailnet from outside your network. See
  [Monitor from outside your network with Fly.io](docs/how-to/deploy-fly.md).

### Changed

- Go is 1.27.3, in the module, the toolchain pin and the container image. 1.27.3 fixes
  GO-2026-6809 in `crypto/x509`.

## 0.2.0 - 2026-10-15

### Added

- Notification sinks: signed `webhook`, Slack and Microsoft Teams, with routes that pick
  sinks by severity and event, durable queues, retries, batching and a heartbeat.
  `notify-test` sends a test event to each sink.
- The monitor UI gains a peer picker, a check builder, a live probe that gates Save,
  and a Routes view with a route preview.
- `collector.local_only` runs the collector without `tailscaled`, for the Kubernetes
  ProxyGroup sidecar. The Kubernetes how-to and `examples/kubernetes/` show four ways
  to inject it.
- A container image, `ghcr.io/tailscale-dev/tail-watch`, for `linux/amd64` and
  `linux/arm64`.
- A systemd deployment guide and example unit, a how-to for exposing the UI as a
  Tailscale Service, and a tutorial for receiving a first webhook.

### Changed

- HTTP request logs are structured fields instead of a JSON string in `msg`.
- Audit and request logs record the tailnet caller behind `tailscale serve` instead
  of the proxy's loopback address.
- The example systemd unit creates the state directory with mode 0700, so the
  collector no longer warns about `state_dir` on first start.

## 0.1.0 - 2026-09-29

### Added

- An opt-in monitor UI (`--ui` or `collector.ui`). It serves `/ui/` and a JSON API
  under `/api/v1/` to add, edit, and delete monitors on a running collector. UI
  monitors are stored in `state_dir/targets.json`, YAML monitors stay read-only, and
  deleting a `DOWN` monitor closes its incident with `reason: removed`.
- Targets move between `UNKNOWN`, `UP`, `DOWN`, and `SUPPRESSED` after
  consecutive failures, with flap damping and suppression of dependents
  behind a down reachability parent. `tailwatch_target_state` exports that
  state.
- Failed checks are labeled `unrouted`, `control`, `tunnel`, `service`, or
  `lan`. Remote LAN targets learn a parent from disco and primary routes.
  `tailwatch_failure_layer_total`, `tailwatch_path`, and
  `tailwatch_target_parent` export that view.

### Changed

- Replace the tsnet "what" template with the `tail-watch` reachability collector.
  The module path is `github.com/tailscale-dev/tail-watch`.
- `tail-watch` loads one YAML file, probes `icmp`, `tcp`, `http`, and `tsping`
  through a kernel-mode `tailscaled`, and serves `/`, `/metrics`, and
  `/healthz`. `--once` runs every check once. `check-config` validates a
  file without contacting tailscaled.
- `examples/compose.yaml` runs tail-watch beside a kernel-mode `tailscaled`
  container for hosts without a system `tailscaled`.
- The binary, image, default config path, and `TAIL_WATCH_` environment
  variables follow the repository name. Prometheus series use the
  `tailwatch_` prefix.
