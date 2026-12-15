# Tasks

## 1. Presence and LocalAPI key lookup

- [x] 1.1 Add `KeyExpiry` and `Expired` to `peerInfo` and populate them in `peerFromStatus`, `peerFromNode`, and `applyPatchLocked` (`PeerChange.KeyExpiry`) in `cmd/tail-watch/presence.go`
- [x] 1.2 Add `presence_test.go` cases for `KeyExpiry` and `Expired` seeding, node upserts, and `PeerChange.KeyExpiry` patches
- [x] 1.3 Add `cmd/tail-watch/peerkey.go` (`tsResolver.peerKey`) resolving peers from `presence` with `Status()` fallback (including `Status.Self`), never matching subnet routes

## 2. Check parsing, execution, and config validation

- [x] 2.1 Generalize expiry window parsing and add `keyExpiryCheck` (`key-expiry[:<window>[|<severity>]]`), `probeKey`, `severityFor`, and `checkBinder` in `cmd/tail-watch/checks.go`
- [x] 2.2 Reject `key-expiry` on `network: local` and `collector.local_only: true` in `cmd/tail-watch/config.go`
- [x] 2.3 Add `config_test.go` parse, round-trip, duplicate-probe, `local`, and `local_only` cases; add `main_test.go` `bindChecks` coverage
- [x] 2.4 Add `TestKeyExpiryCheck` and `TestKeyExpirySeverityFor` in `cmd/tail-watch/checks_test.go`

## 3. Classification and escalation

- [x] 3.1 Classify `key-expiry` failures in `cmd/tail-watch/classify.go` (`unrouted` for `*keyNoPeerError`, `control` otherwise, no disco/ICMP probes)
- [x] 3.2 Add `classify_test.go` cases for `key-expiry` layer assignment and zero supplemental probes
- [x] 3.3 Add `key-expiry:14d|warn` -> `key-expiry:3d|page`, single-tier expiry, and already-expired key escalation tests in `cmd/tail-watch/alert_escalate_test.go` and `cmd/tail-watch/notify_escalate_test.go`

## 4. Monitor UI

- [x] 4.1 Add `Node key expiry` row type, `checkToString`/`checkFromString` handling, and window/severity controls in `cmd/tail-watch/ui/app.js`
- [x] 4.2 Add conversion/round-trip cases in `cmd/tail-watch/ui_checks_test.go` and Playwright tests in `cmd/tail-watch/ui_checks_browser_test.go`

## 5. Docs

- [x] 5.1 Update `docs/reference/checks.md`, `docs/reference/config.md`, `docs/reference/metrics.md`, `docs/reference/payload.md`, `docs/how-to/monitor-ui.md`, `docs/explanation/failure-layers.md`, `CLAUDE.md`, and `CHANGELOG.md`
- [x] 5.2 Add `key-expiry` to `knownCheckKinds()` and the root `README.md` checks bullet, kept in step by `TestREADMEAgrees`

## 6. Validation and archive

- [x] 6.1 Run `openspec validate add-key-expiry-check --strict`, `mise run check`, `go test -race`, `mise run vulncheck`, and `markdownlint-cli2`
- [x] 6.2 Run live-tailnet verification via `scripts/live-stack.sh` (peer by IP/name, `Self` by IP/name, wide-window expiry failure, missing peer, and non-Tailscale IP rejection)
- [ ] 6.3 Archive the change and tick the ROADMAP.md item after review/PR prep
