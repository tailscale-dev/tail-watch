# CLAUDE.md

## Toolchain

- Go and Bun are pinned in `mise.toml`. Run commands through `mise exec --`
  or `mise run <task>` (`build`, `test`, `lint`, `check`).
- Bun is only the package manager for mise's npm backend (the OpenSpec CLI).
  `mise.toml` sets `npm.package_manager` to `bun`. There is no Node app and
  no `package.json`.
- `mise run build` writes `bin/tail-watch`. `mise run check` builds, tests, and
  lints. `mise run vulncheck` runs `govulncheck ./...` (pinned in `mise.toml`).
- `TestNoCommittedBinaries` fails when git tracks a compiled program or a file over
  1 MiB. `go build` run inside `cmd/tail-watch/` writes one there; use `mise run build`.

## Layout

- Collector code is `package main` in `cmd/tail-watch/`: `main.go`, `netenv.go`,
  `config.go`, `checks.go`, `dns.go` (`dns:` queries the target's resolver, or
  tailscaled at `100.100.100.100` and `fd7a:115c:a1e0::53`), `results.go`,
  `presence.go`, `classify.go`, `learn.go`, `alert.go` (plus `alert_emit.go`,
  `alert_flap.go`, `alert_graph.go`, `alert_target.go`, `alert_log.go`),
  `recheck.go`, `authz.go` (roles, `WhoIs` caller resolution and the role
  decision), and `setec.go` (the in-memory setec store and `collector.setec`
  validation).
  Tests sit next to that code.
  The binary is `tail-watch`. Prometheus series use the `tailwatch_` prefix
  because metric names cannot contain a hyphen.
- An `http:` check lives in `checks_http.go`. A remainder that does not start
  with `http://` or `https://`, ignoring case, takes `status=` and
  `method=GET|HEAD`. A remainder that does keeps the old parse. `http_headers`
  adds non-secret headers to every `http:` check on the target. Values are
  never logged, and `Host` sets `req.Host`. The value `[redacted]` is refused.
  With authorization on, `handleList` redacts header values unless `m.authorize`
  accepts the caller as editor. A `body missing` error on a target with
  `http_headers` carries no body excerpt; substring redaction of echoed values was
  tried and leaked (nested, overlapping, cut at the read limit), so do not bring it back.
  A `client.Do` error after `WroteHeaders`, and an `io.ReadAll` error while
  reading the body, on such a target is
  `response error withheld: target sends http_headers` (`Unwrap` is the original);
  a dial or TLS error, before the headers were written, is unchanged.
  `validHTTPHost` rejects a host that ends in `:`, because `URL.Port` is empty
  for both an absent port and an empty one.
- The monitor UI is off unless `--ui` or `collector.ui`: `dynamic.go` (`targets.json`
  store and startup merge), `monitor_api.go` (manager and handlers, one mutex,
  persist then apply), `monitor_routes.go` (route create, replace and delete,
  the sink list and route preview; persist `routes.json`, then publish the
  route table), `monitor_guard.go` (content type, Origin, `authorize`, audit
  log), `ui_serve.go` and `ui/` (embedded plain HTML, CSS and JS, no build step).
  `Target.Dynamic` marks UI monitors; the alerter may remove one while `DOWN`.
  `classifier.AddConfigured` registers them and republishes the parent graph, which
  the classifier owns, so never call `UpdateParents` from elsewhere. `runtimeRegistry`
  calls it for dynamic targets. Re-adding an edited monitor overwrites the removed
  snapshot, so the manager closes the incident directly with `closeRemoved`.
- `POST /api/v1/probe` holds the manager mutex only for validation, then runs each check
  through `runCheckWith` (the prober's error normalization) after `bindChecks` gives
  `tsping` the shared resolver and a `tls:` check its clock and that resolver. A
  failing probe never refuses a save server-side; the UI
  gates Save on it with a confirm dialog. `guard` takes the audit `op` and always
  requires `editor`; an empty op is unaudited but still authorized
  (validate and `POST /route-preview` need `editor`). `guardRead` wraps `GET`
  targets, peers, routes and sinks with `viewer`. `GET /api/v1/me` is not
  wrapped. With `collector.authorization` unset, `authorize` permits every
  request. `callerAttrs` takes `user`, `node` and `tags` from the resolver
  (`WhoIs` on `X-Forwarded-For`, loopback only), not from request headers, and
  adds `role` only when authorization is on. `GET /api/v1/me` also returns `identified`
  (false when `WhoIs` could not resolve the caller); `app.js` asks `/me` again on every
  refresh while the role is empty or the request failed, and a failed `/me` never counts as
  an empty role, so a transient lookup failure cannot lock a user out of the monitors.
  Route writes use `route.create`, `route.replace` and `route.delete` and log
  `route write`. The manager's
  `published` pointer is the notifier's route table when a notifier exists, so
  the next down sees a route write. A route edit does not re-register monitors
  or close incidents. The field is not named `routes`: that is the method that
  registers the HTTP handlers.
- `presence.go` is the IPN bus view. `tsping` name resolution uses it and
  falls back to the 30s `Status()` cache only while that view is unseeded.
  A `tls:` check dials through `netEnv`, takes the verified name from the
  owning peer's DNS name and not from a subnet route, and fails when the leaf
  expires within its window (`tls:443|14d`, default 7 days). `tls:443|14d|warn` also
  sets a severity, but `tlsCheck.severityFor(err)` applies it only to an unexpired leaf
  inside the window: a refused dial or a bad chain fails every tier alike and takes the
  target's severity. The alerter and the notifier must rank the error the transition
  carries, or the notifier refuses the alerter's escalation candidate.
  `peerkey.go` adds `key-expiry[:<window>[|<severity>]]`, reading `KeyExpiry` and
  `Expired` from `presence` (updated via `PeersChanged` upserts, with a
  forward-compatible `PeerChange.KeyExpiry` patch branch) and falling back to
  `Status()` for `Self` (including when `presence` has only a hostname match),
  rejecting `local`, `local_only`, and literal non-Tailscale IPs, classifying as
  `unrouted` on missing peer and `control` otherwise, and applying `severityFor`
  only to unexpired keys inside the window.
- `selfhealth.go` is a separate IPN bus watch for this collector's own
  tailscaled (`NotifyInitialState|NotifyInitialHealthState` only). It does not
  disconnect when the state is not `Running`. Effective impairment calls
  `alerter.SetCollectorImpaired`; the notifier hears it only after a minute.
  The watch is not started with `collector.local_only` or `--once`. When it
  starts, `network: local` targets are scheduled immediately and tailnet
  targets wait for the first message or connection error, at most 5 seconds
  (`selfHealthStartWait` on `a.clock`). A sink whose `events` list omits
  `collector.impaired` and `collector.recovered` hears nothing while tailnet
  targets are held in `SUPPRESSED`. The impairment is written to
  `notification-state.json` only when a sink queued `collector.impaired`.
  `collector.recovered` clears that record even when no sink accepts it. A
  restart restores a recorded impairment already announced, with the alerter
  flag set before targets are scheduled. The record's `collector` name is what
  the restored `collector.recovered` uses; an empty name falls back to the
  current collector. `nextDue` applies an overdue settle before the announce,
  and equal deadlines announce first. `apply` and `markUnreachable` run those
  deadlines (`dueLocked`) before absorbing a new note, so a bus notification
  cannot cancel an overdue settle whose callback has not taken `emit`.
  A connected session of at least
  `selfHealthBackoffMax` resets reconnect backoff. `markUnreachable` closes the
  startup ready channel, so a connection error releases tailnet probes at once.
  Silences withhold only a target's own events, so collector events bypass
  them; `impair_silence_test.go` pins how a silence and an impairment end in
  either order.
- Escalation: while `DOWN`, a check at its threshold whose latest failure outranks the
  trip emits `DOWN -> DOWN` (`alerter.escalate`, the tripping check included). The
  notifier maps a down with an open incident to `mapEscalate`; `escalateLocked` closes the
  incident with `reason: escalated` and opens a new down. A restored snapshot names no
  check and is never a candidate. Severity never drops before recovery. The alerter ranks
  candidates with the notifier's live route table (`alertConfig.Routes`) through the
  shared `failureSeverity`, against `tripInfo.Severity`: the rank stored when the incident
  opened or escalated, the same baseline the notifier keeps, so a UI route edit in either
  direction cannot split them. Under a reachability parent, a control or tunnel failure
  never escalates while an ancestor is down and otherwise waits out the parent's hold
  window (`parentMayExplain`, `checkState.escalateAfter`, cleared by a pass, another
  layer's failure, an ancestor outage in `syncPass`, or a parent change in
  `UpdateParents`). An escalation keeps `downSince` as the trip's `Since`.
- `collector.local_only` runs the collector with no tailscaled (the ProxyGroup
  sidecar placement): `config.go` defaults a network-less target to `local`
  and rejects `network: tailnet`, `tsping`, the UI, `collector.setec`, and
  every `*_setec` key; `main.go` then skips
  the LocalAPI preflight, presence view, resolver binding and dependency
  learner, and takes the identity from `os.Hostname()`, so payloads carry
  `collector.name` and omit `collector.tailscale_ip`. The classifier already
  accepts a nil presence and classifies `network: local` failures from device
  evidence alone.
- `alert.go` is one mutex-guarded state machine. Grace and flap timers hand work
  to a goroutine from `AfterFunc`: `tstest.Clock.Advance` holds the clock
  lock while callbacks fire, so they cannot call back into the clock.
  `recheck.go` runs at most
  eight immediate rechecks. `Result.Generation` is the per-target release
  counter; `execute` stamps the value from when the check acquired its lock.
  `resetImpairedDownLocked` assigns `a.newGeneration()`, as `beginRelease` does,
  so a check that started during the impairment is stale after recovery.
- Notifications: `event.go` (payload, ids, transition mapping, routing),
  `incidents.go` (incident and per-sink delivery state, `restoreOpen`), `queue.go`
  (bounded queues, atomic `notification-state.json`, startup replay), `notify.go` (the
  coordinator and per-sink workers), `deliver.go` (shared retry loop), `sink.go`,
  `webhook.go`, `slack.go`, `teams.go`, `pagerduty.go`, `heartbeat.go`, `notifytest.go`,
  `notify_metrics.go`, and sink schema in `config_sinks.go`.
- Every sink secret with `*_env` and `*_file` keys also takes a `*_setec` key (the
  `setec-secrets` spec). The setec store reads a sink's secrets from
  `SinkConfig.secretRefs()`, and `bindSecrets` and `setecKeysOnSink` list the same fields,
  so a new secret goes into all three or it is never fetched.
- One `notifier` mutex guards the whole `book` (incidents plus queues), and every mutation
  commits the snapshot under it, so workers only see durable intents after the commit.
  `ObserveTransition` only writes the 4096-slot intake channel; never add I/O to it.
  A dropped transition is repaired by `reconcile()` from the alerter's dirty snapshots
  (1s ticker); target removal reaches the notifier only that way.
- Notification tests use `notify_helpers_test.go`: `countingClock` wraps `tstest.Clock`
  and counts timers and tickers. Wait with `waitTimers`/`tickers` before `Advance`, or a
  worker that has not armed its timer yet misses the advance. Retry timers and group-wait
  timers both come from `NewTimer`, so count them when scripting a sequence.
- A wait that passes locally can time out in CI: `/tmp` may be tmpfs locally, where fsync
  is free, but it is a real disk on a runner. To reproduce it, delay only fsync, from
  `cmd/tail-watch`:

  ```bash
  go test -race -c -o /tmp/tw.test .
  strace -f -qq -e trace=fsync -e inject=fsync:delay_exit=600000 -o /dev/null /tmp/tw.test -test.run <test>
  ```

- Golden files live in `cmd/tail-watch/testdata/{payload,slack,teams,pagerduty}`.
  Regenerate, then review the diff. The package must come before `-update`, or Go
  stops reading packages at the unknown flag and fails with "no Go files in .".

  ```bash
  go test ./cmd/tail-watch -run 'TestPayloadGolden|TestSlackGolden|TestTeamsGolden|TestPagerDutyGolden' -update
  ```

- Startup order matters: `newNotifier` (corrupt state or unset secrets stop startup) runs
  in `run()` before the prober; `restoreOpen` runs in `startCollectors` after the alerter
  and classifier exist and before any target is scheduled. `--once` never builds a notifier,
  resolves secrets, builds a setec store, or sends a heartbeat.
- `alerter.RemoveTarget` refuses a configured target with an open incident but allows a
  DOWN implicit one. The learner removes a restored learned router only after an
  authoritative reconciliation, and the removed dirty snapshot makes the notifier close
  the incident with `reason: removed`.

## Documentation

- User docs live in `docs/`, split by Diataxis quadrant: `tutorial/`, `how-to/`,
  `reference/`, `explanation/`, and `contributing/`. `docs/README.md` is the index and
  `README.md` is only an overview with links. A fact lives in one page; link to it.
- When a config key, flag, metric, event field, or log message changes, update
  `reference/config.md`, `reference/cli.md`, `reference/metrics.md`,
  `reference/payload.md`, or `how-to/troubleshoot.md` in the same change.
- `TestREADMEAgrees` (`readme_test.go`, not gated) ties the root `README.md` to code: the
  checks bullet to `knownCheckKinds()` (the list `parseCheck` gates on) and its count
  word, the alerts bullet to `knownSinkTypes()`, the layer bullet to the `layer*`
  constants (an exhaustive `map[layer]bool`, so a new layer fails `exhaustive` lint until
  it has an entry), and "How it works" to every `State`. A new check kind or sink type updates
  `README.md` in the same change; a new sink type also needs a display name in the test's
  `sinkNames`. `openspec/config.yaml` rules ask each proposal to state its root README impact.
- `CONTEXT.md` holds the project's hard boundaries and `ROADMAP.md` the plan. The roadmap
  only pulls from GitHub: `/roadmap sync` links issues as they are filed and never pushes
  `roadmap/*` or `effort/*` labels (`gh` cannot reach this repo anyway).
- markdownlint is not pinned here: CI's `markdownlint-cli2-action@v25` bundles
  markdownlint-cli2 0.24.2, and an older global copy misses some MD013 failures. Lint
  with CI's version: `mise exec -- bunx markdownlint-cli2@0.24.2 "docs/**/*.md"
  "examples/**/*.md" "*.md"`.
- Check a config snippet with `tail-watch check-config`. `check-config` and `--once`
  do not resolve `*_env` or `*_setec` secrets and do not contact a setec server,
  so check-config passes with them unset.

## Commits

- Follow the Tailscale commit style in `AGENTS.md`: a `dir: verb ...`
  subject, a plain-text body, and a `Fixes #n` or `Updates #n` trailer. It
  does not use Conventional Commits, so do not run commitlint.
- Releases are cut by hand; release-please does not work for this repo. Its job in
  `release.yml` runs only when the repo variable `RELEASE_PLEASE_ENABLED` is `true`, and
  it is unset, so no `feat:` marker commit or `feat:` PR title is needed. The steps are
  in `docs/contributing/releases.md`: bump the version everywhere, edit `CHANGELOG.md`
  by hand, tag, create the GitHub release, then run the **Release** workflow. The
  workflow fails at "Verify release tag" if the GitHub release does not exist yet.
- `gh` can read runs and check-runs here, but the PAT gets `403` on workflow dispatch
  and `gh release create`. Push the tag with git; create the release and dispatch the
  workflow in the web UI.

## Container image

- Releases push `ghcr.io/tailscale-dev/tail-watch` (`X.Y.Z`, `X.Y`, `latest`; amd64 and
  arm64) from the `publish` job through GoReleaser `dockers_v2` and `Dockerfile.release`,
  which copies the prebuilt binary from `$TARGETPLATFORM/`. `Dockerfile` is still the
  from-source build; `TestDockerfilesAgree` keeps their runtime stages equal.
- `mise run release-check` builds the image per platform without pushing, as
  `-amd64`/`-arm64` tags. The arm64 build needs QEMU and fails with `exec format error`
  on a host without it; CI installs it. The local `ghcr.io/...-amd64` tags it leaves are
  safe to `docker image rm`.
- The first push makes the GHCR package private; an org admin sets it public once in
  the web UI (`gh` cannot reach this org). See `docs/contributing/releases.md`.

## Upgrading Go dependencies

- Upgrade only `tailscale.com` (`go get tailscale.com@vX.Y.Z && go mod tidy`).
  Do not run `go get -u ./...`: it moves `gvisor.dev/gvisor` off the commit
  Tailscale pins and the build fails with "found packages stack and bridge".
- The setec client (`github.com/tailscale/setec`) is a Tailscale-owned module.
  Add it by name and bump it on its own
  (`go get github.com/tailscale/setec@<commit> && go mod tidy`).
  Confirm `gvisor.dev/gvisor` and `tailscale.com` did not move, and that
  `go list -deps ./cmd/tail-watch` does not link AWS or Tink. Re-check the
  grant in `docs/how-to/setec-secrets.md` against that commit's `docs/server.md`.
- When bumping Go, update `mise.toml`, the `go` directive in `go.mod`, and
  `golang:<ver>-alpine` in the `Dockerfile` together.
- CI reads Go from `go.mod` but pins golangci-lint, goreleaser and govulncheck by hand in
  `.github/workflows/ci.yml` and `release.yml`; move them with `mise.toml`. A `tailscale.com`
  bump also moves the `tailscale/tailscale:vX.Y.Z` tags in `examples/` and the live compose
  files (`TestFlyExampleAgrees` ties two of them), and can add struct fields that
  `exhaustruct` then flags in test literals.
- Do not set `GOTMPDIR` or `TMPDIR` to a long path for `go test`: the tests' temp dirs
  follow it, and the fake `tailscaled.sock` exceeds the 108-byte Unix socket limit
  (`bind: invalid argument`).

## OpenSpec workflow

- The OpenSpec CLI is pinned in `mise.toml` (`npm:@fission-ai/openspec`); run
  it as `mise exec -- openspec ...`. Project context and artifact rules live
  in `openspec/config.yaml`.
- Every OpenSpec change gets its own branch, named for the change. When
  `/openspec-new-change`, `/openspec-propose` or `/openspec-ff-change` (or the
  `/openspec` router) creates a change, run
  `git switch -c <change-name>` right after `openspec new change`, before
  writing any artifact. Start from an up-to-date `main` (`git pull --rebase`
  first). If the current branch is another change's unmerged branch, ask
  whether to stack on it or branch from `main`. Apply, verify and archive
  commit on that branch, and the work lands through a pull request, never a
  direct push to `main`. This overrides the usual "stay on the current branch"
  default, but only for a change that OpenSpec starts.
- OpenSpec 2.x installs skills, not `/opsx:*` commands: the 12 workflow skills
  (`/openspec-propose`, `/openspec-apply-change`, `/openspec-verify-change`,
  `/openspec-archive-change`, ...) and the `/openspec` router, which picks one from a
  plain request. They live in `.agents/skills/`, which Codex and OpenCode read;
  `.claude/skills/` holds relative symlinks to them. After a CLI bump, run
  `mise exec -- openspec update` and commit the result.
- `skillsScope: project` in `openspec/config.yaml` keeps the skills in the repo. Do not
  switch to global scope: it installs into `~/.agents/skills/` and `~/.claude/skills/`,
  and `~/.agents` is a synced repo. Preview an update with
  `openspec update --dry-run --json`; `asks` must be `false` and no `~/` path listed.
- `openspec/specs/` is the behavior contract. The original design doc was deleted on
  2026-10-04; its remaining phases and open questions live in `ROADMAP.md`. Archived
  changes still cite it, and `git show 3c1f09a:tailnet-reachability-monitor-design.md`
  recovers it.
- Validate with `openspec validate <change> --strict` after editing artifacts.
- `openspec archive` replaces a MODIFIED requirement's whole block with the delta. It
  refuses a delta that drops a scenario but loses changed sentences silently, so rebuild a
  delta written before another change archived from the live spec first.
  `openspec validate --all --strict` reports the dropped scenarios; CI runs only `--specs`.
- CI pins the OpenSpec CLI separately (`npx @fission-ai/openspec@<ver> validate --specs
  --strict` in `ci.yml`); keep it equal to `mise.toml`. The npm package needs Node 22.20 or
  later (CI uses `lts/*`).
- `--strict` fails on requirement text over 500 characters (hard-coded since 1.14.1)
  and on a scenario without a WHEN/GIVEN or a THEN step (1.16.0). Keep the core SHALL
  statement in the requirement and move examples and edge cases into scenarios, or
  split it.
- `.agents/` and `.claude/` are generated by OpenSpec (except
  `.agents/skills/documentation-writer`) and excluded from markdownlint. MD013 is
  off under `openspec/` because apply tracks one task per checkbox line.

## Monitor UI browser tests

- `cmd/tail-watch/ui_browser_test.go` drives the embedded UI in Chromium with
  `playwright-go` against the real manager and a fake `peerSource`. It needs no tailnet,
  and skips when the driver is missing (`docs/contributing/ui-browser-test.md`).
- Playwright cannot click the native `<datalist>` popup, so tests `Fill` the Address
  with a suggestion's value. The datalist filters by the field's current value, so after
  a pick only the matching entry shows; this is accepted browser behavior.
- `ui_route_test.go` runs the route-matching functions of `app.js` under bun or node, so keep
  them between `function peerValue` and `// updateRouteHint` and free of DOM access.
- `ui_routes_test.go` runs the `// --- route form` block of `app.js`
  (`routeOptionLabel`, `reasonWords`, `previewWords`, `downNotifiesNoOne`,
  `routingChoice`, `routingPayload`, `routingText`) under bun or node, so keep
  that block free of DOM access. The Routing select sends `route` or
  `severity`, never both. The preview waits about 300 ms and drops a response
  once a newer one has been requested.
- `teams_render_test.go` renders every `testdata/teams/*.json` golden with the vendored
  `adaptivecards` renderer, Teams host config and `markdown-it` in
  `testdata/teams/render/` (versions in `docs/contributing/ui-browser-test.md`), through
  the shared `browserPage` helper. `teamsHeadlineColors` must list every golden, so a new
  golden needs a row there. Teams markdown turns a single `\n` into a space, so card detail
  lines are joined with `\n\n`.
- The Routes view is the `#routes` hash in the same `index.html`. Sinks on
  that page are read-only. A route from the config file has no Edit or Delete.
  Field errors are scoped to the open form, because both forms use
  `data-field="name"`.
- `ui_checks_test.go` runs the `// --- check conversion` block of `app.js` (`checkToString`,
  `checkFromString`) and the `// --- http headers` block (`headersToText`,
  `headersFromText`) under bun or node, so keep both blocks free of DOM access. Check rows
  are the form's view of the check strings: the API and `targets.json` are unchanged, rows
  are never dropped on submit so a server `checks[i]` error is row `i`, and an HTTP row's
  host always comes from Address.
- To look at the UI against real nodes, use `scripts/live-stack.sh up` (not a host
  tailnet), then `scripts/live-stack.sh collector`: `up` fills in
  `testdata/live-stack-demo.yaml` (every check kind, a route, `ui: true` on `0.0.0.0:9109`;
  a new check kind must be added there or `TestLiveStackDemoConfig` fails) and `collector`
  rebuilds and starts tail-watch
  on it and prints the bridge-IP UI address, which opens from WSL. Run `down` afterwards to
  delete the devices. Every image in `docs/images/` is taken from this stack with the
  Playwright MCP; the config and the capture list are in
  `docs/contributing/live-notification-test.md`.

## Live notification test

- `TestLiveNotifications` (same gate as the other live tests) uses
  `cmd/tail-watch/testdata/compose.live-notify.yaml`; `scripts/live-stack.sh up|down`
  brings up just the nodes for manual work. The tailscale image's busybox has no `httpd`,
  so the http fixture is an `nc` responder that must read the request before replying.
- The Slack webhook is read from `SLACK_WEBHOOK_URL` or from the pulumi env named by
  `TAIL_WATCH_SLACK_PULUMI_ENV`, and the Teams one from `TEAMS_WEBHOOK_URL` or
  `TAIL_WATCH_TEAMS_PULUMI_ENV` (both through `liveSinkURL`); never write them to a file
  or log them (`redactSecrets` strips `hooks.slack.com`, `logic.azure.com` and
  `powerplatform.com` URLs and `sig=` values).
- `TestLiveSetec` (same gate as `TestLiveNotifications`) runs a setec server in `--dev` mode
  as a `tag:secrets` tsnet node, built outside this module by `scripts/build-setec.sh`
  (building it in-module would pull AWS and Tink into `go.mod`). It needs `tag:secrets` and
  the two grants in `testdata/snippet.hujson` merged into the tailnet policy, and fails at
  the first auth key with "requested tags [tag:secrets] are invalid" until they are.
  `live-stack.sh` adds the server only with `TAIL_WATCH_LIVE_SETEC=1`. The setec services
  use the tailscale image, not alpine: a locally cached `alpine` may be arm64 and `sh` then
  fails with `exec format error`. Passed live on 2026-10-17 (about 2 minutes). The collector's
  tailscale node needs `TS_ACCEPT_DNS` on (`TS_LIVE_ACCEPT_DNS`) to resolve its name.
- `live-stack.sh` also starts `fx-tls` (nginx on 8443 in `fx-http`'s namespace, self-signed
  certificate valid `TS_FX_TLS_DAYS` days, default 10), `fx-dns` (UDP DNS on port 53 in
  `lan-router`'s namespace; the zone file is re-read on each query) and `receiver` (a webhook
  and heartbeat sink on `127.0.0.1:9200` beside the collector, logging to `/tmp/events.log`).
  nginx answers `/admin` with 302, `/private` with 401, and `/needs-header` with 200
  only when `X-Tail-Watch-Probe` is `demo`. The demo target `web-admin` checks those.
  The live tests start none of these. Run compose against the stack with
  `scripts/live-stack.sh compose ...`: plain `docker compose` cannot parse the files
  without the `TS_KEY_*` variables.
- `TestLiveAuthzWhoIs` (`TAIL_WATCH_LIVE_AUTHZ=1`, caller in `TAIL_WATCH_LIVE_CALLER`)
  asks the live-stack container's tailscaled `WhoIs` and `WhoIsForService` and
  logs the capability maps. It never uses the host client. The policy and the
  three caller states are in `docs/contributing/live-authz-test.md`. Passed live on
  2026-10-17, including the collector end to end: the fixture nodes are the callers (a
  grant `src` may be a bare tailnet IP, so one policy gives editor, viewer and no-grant),
  `tailscale serve --service=svc:<name> --http=80 --bg 127.0.0.1:9109` runs in the
  tailscale container, and the callers use busybox `wget` against the Service VIP with a
  `Host:` header. The lab policy has no `svc:tail-watch`, so use a throwaway Service name,
  define it with `PUT /tailnet/-/services/<name>`, and give it an `autoApprovers.services`
  entry for `tag:monitor`. After pushing a temporary policy, restore it by comparing parsed
  JSON, not bytes: the policy API re-aligns whitespace, so a byte `diff` of the saved
  original reports a change that is not one.
- `TestLiveTeams` (`TAIL_WATCH_LIVE_TEAMS=1`) posts real cards to a Teams workflow with no
  tailnet. It needs its own gate because operators export `TEAMS_WEBHOOK_URL` to run the
  collector, and `mise run test` must not post to their channel. A Workflows trigger
  answers `202`, so assert `2xx`, never `200`.
- `TAIL_WATCH_LIVE_MUTUAL=1` with `TAIL_WATCH_LIVE_TAG=tag:monitor` makes `live-stack.sh up`
  add a second collector node, `<project>-peer` (`tailscale-peer`, `tail-watch-peer`), for
  `docs/how-to/watch-the-watcher.md`. Start the collectors by hand with the commands `up`
  prints. Only a tagged node can host a Service. Passed live on 2026-11-02: each collector
  watched the other's `/healthz` through `svc:tw-mw-a`/`svc:tw-mw-b`. A stopped peer went
  `DOWN` in about 12s (5s interval, threshold 3) with `layer: service` and `HTTP status 502`.
  The first probe of a new Service name times out for 45 to 50 seconds while its node
  obtains a certificate. For the throwaway Services and temporary policy, write short
  scripts under `/tmp/tw/` for the user to run with `!` (define the Services with
  `PUT /tailnet/-/services/svc:<name>`, push with `tail-acl upload --if-match`, restore the
  saved original afterwards, then delete the Services).

## VM systemd test

- `TestVMSystemd` (`vm_systemd_test.go`, helpers in `vm_helpers_test.go`) is gated on
  `TAIL_WATCH_VM_SYSTEMD=1`, boots an Ubuntu cloud image under QEMU/KVM, and runs the
  fenced bash blocks under "Run under systemd" in `docs/how-to/deploy.md`, with
  `sudoedit` swapped for an `install` of the rendered env file. Editing those blocks
  changes the test (`docs/contributing/vm-systemd-test.md`).
- `stageRelease` lays files out like an unpacked GoReleaser archive, which keeps the
  `examples/` prefix; keep the staging, the docs and `.goreleaser.yaml` in step.
- `github.com/pkg/sftp` and `golang.org/x/crypto/ssh` are direct deps only for this test.

## kind ProxyGroup test

- `TestKindProxyGroup` (`kind_proxygroup_test.go`) is gated on `TAIL_WATCH_KIND=1`,
  skips when `kind`, `kubectl`, `helm` or `docker` is missing, and runs the fenced bash
  blocks under each method heading in `docs/how-to/kubernetes-proxygroup.md`, so editing
  those blocks changes the test. The sidecar contract the blocks produce: pods with both
  `tailscale.com/parent-resource-type: proxygroup` and `tail-watch/inject: "true"` get a
  local-only `tail-watch` container reading ConfigMap `tail-watch-<proxygroup>` (key
  `tail-watch.yaml`, optional); sink secrets come from a same-named Secret via `envFrom`.
  Every method builds that name from the pod's `tailscale.com/parent-resource` label;
  never hard-code `ingress`.
- `examples/kubernetes/sidecar.yaml` is the reference container. `TestSidecarCopiesAgree`
  (not gated) fails when the Kyverno, MutatingAdmissionPolicy, freeze-and-patch or
  how-to webhook copy drifts from it, so edit all five together. Each copy's image tag
  sits on the line carrying `x-release-please-version` (listed in
  `release-please-config.json` `extra-files`), and the test fails when it differs from
  `.release-please-manifest.json`. Change a tag only in the release commit, together
  with the manifest, and keep the marker on the line
  when you move the image (`#` in YAML and shell, `//` in CEL and Go; freeze-and-patch
  holds it in an `IMAGE=` variable because its JSON cannot carry comments).
- `scripts/kind-stack.sh up|down` is the harness (cluster config
  `cmd/tail-watch/testdata/kind-proxygroup.yaml`, fixtures in
  `cmd/tail-watch/testdata/kind/`); the test runs `up` itself when the cluster or the
  `ingress` ProxyGroup is missing. The operator chart is pinned to the newest chart at or
  below the `tailscale.com` version in `go.mod`; the OAuth client comes from the
  `tailscale-phase-2/tailscale` pulumi env as `tailscale:operatorClientId/Secret` and
  reaches Helm through a mode-0600 values file, never the command line or a log.
  The harness holds no image version: `TAIL_WATCH_KIND_IMAGE` defaults to the image in
  `examples/kubernetes/sidecar.yaml`, and `up` builds from source under that name and
  `kind load`s it, so the how-to blocks run against the local build, not GHCR.
- The test's `sidecarConfig` is the documented ConfigMap with tighter timing; keep its
  mechanics (local-only, `tcp:` check, webhook sink) in step with
  `examples/kubernetes/configmap.yaml`. The receiver is `alert-receiver` in `testdata/kind/`:
  it stores POST bodies and returns them on `GET /events`, and the test asserts new events
  by offset because the receiver accumulates.
- The test leaves the harness up. Teardown is `scripts/kind-stack.sh down`: it deletes the
  cluster, the Tailscale Service `svc:tw-pg-web`, and every tailnet device with the `tw-pg`
  hostname prefix.

## Fly.io example

- `examples/fly/` (Dockerfile, `start.sh`, `fly.toml`, `tail-watch.yaml`) runs tail-watch
  beside a kernel-mode `tailscaled` in one Fly Machine; `docs/how-to/deploy-fly.md` is the
  how-to. `TestFlyExampleAgrees` (not gated) ties its `state_dir`, volume mount and
  `chmod` together and keeps the `tailscale/tailscale` tag equal to `examples/compose.yaml`.
- Fly Machines have `/dev/net/tun`, run as root with full capabilities, and kernel-mode
  `tailscaled` reports `TUN: true`, so tail-watch's userspace check passes and raw ICMP
  works. The `CONNMARK` iptables warning at startup is harmless. Deploy with `--ha=false`:
  the default two Machines would double-alert. The whole Machine used about 70 MB.
- A plain `tskey-auth-` key must reach `TS_AUTHKEY` unchanged. Appending
  `?ephemeral=false&preauthorized=true` (valid only on an OAuth client secret) makes the
  control plane answer `invalid key: unable to validate API key`. The `TS_CLIENT_SECRET`
  in the `default/tail-watch-vm` ESC env is a plain auth key despite its name. An OAuth
  secret has not been tried with this image.
- `TS_ACCEPT_DNS` must be `true` there: with it off, `tcp:`/`http:` checks fail with
  `lookup <node>: no such host` while `tsping` still works, so a `tsping`-only test hides
  it. Test with a `tcp:` target, and expect a false DOWN alert if a sink is real. The live
  app is `tw-fly-rshade`, deployed from `~/fly-tail-watch/` (real targets, not in the
  repo); the UI is `svc:tail-watch-outside`, not `svc:tail-watch`, which the dogfood VM hosts.
- Check it live with `fly ssh console -C "wget -qO- http://127.0.0.1:9109/metrics"`.
  Set secrets from ESC without printing them: put the `fly secrets set --stage` call in
  a short script and run `! esc run default/tail-watch-vm -- sh <script>`. A long command
  pasted into the prompt wraps and splits at the newline.

## Dogfood VM (Proxmox)

- A small customer-style deployment runs on Proxmox VM 206, `tail-watch-1`, built from
  the maintainer's private homelab repo (`scripts/deploy-tail-watch.sh`; stages `vm`,
  `enroll`, `install`, `serve`, `status`). It builds `cmd/tail-watch` from this
  checkout, so redeploy with
  `esc run default/tail-watch-vm -- scripts/deploy-tail-watch.sh install` from that repo.
  Secrets live in the Pulumi ESC env `default/tail-watch-vm`; never print them.
- The UI is exposed as `svc:tail-watch` (`https://tail-watch.<tailnet>.ts.net/ui/`)
  through `tailscale serve --service=svc:tail-watch --https=443 --bg 127.0.0.1:9109`.
  The Service must be defined on the admin console's Services page first, the host
  approved (or covered by `autoApprovers.services`), and a grant must name `svc:tail-watch`:
  a `*` destination does not cover `svc:`. Reach it from Windows; the WSL Linux client is
  not on the tailnet.
- `examples/tail-watch.service` sets `StateDirectoryMode=0700`; without it systemd makes
  `/var/lib/tail-watch` 0755 and the collector logs `state_dir is readable by group or
  others`. `TestExampleUnitStateDirectoryMode` ties the unit to `stateDirMode`, and
  `TestVMSystemd` asserts the mode on a real VM.
- WSL cannot `ssh` to the Proxmox host; use `tailscale.exe ssh root@proxmox`, which may
  print a check URL once. Pipe nested remote work through the host, not `bash -s`.
