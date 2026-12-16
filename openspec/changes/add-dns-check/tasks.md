# Tasks

## 1. DNS check

- [x] 1.1 Add `cmd/tail-watch/dns.go`: `dnsCheck` (`dns:<name>[|<type>[|<expect>]]`) with `parseDNSCheck`, `String`, `Kind`, `Run` (UDP query through `netEnv.Dial`, TCP retry on TC, ID and question matching, deadline from the context), the answer rules, `*dnsAnswerError`, and an `isTailscaleResolver(addr)` helper using `tsaddr.TailscaleServiceIP`/`TailscaleServiceIPv6`
- [x] 1.2 Add `checkDNS`, its `knownCheckKinds` entry, one `parseCheck` case and one `probeKey` case in `cmd/tail-watch/checks.go`
- [x] 1.3 Add `cmd/tail-watch/dns_test.go`: parse and round-trip table, normalization in `probeKey`, and `Run` against an in-test UDP/TCP DNS server on `127.0.0.1` (pass, CNAME chain, expected among several, `NXDOMAIN`, `SERVFAIL`, empty, wrong, malformed, mismatched ID ignored, TC then TCP, timeout)

## 2. Config validation

- [x] 2.1 Reject `dns:` on a Tailscale resolver address for `network: local` and `collector.local_only` in `validateCheckForTarget` (`cmd/tail-watch/config.go`)
- [x] 2.2 Add `cmd/tail-watch/config_test.go` cases: valid `dns:` forms, every invalid form in the spec, duplicates, distinct expected addresses, the two resolver-address rejections, and a LAN resolver allowed in local-only mode

## 3. Classification

- [x] 3.1 Add `errDNS` for `*dnsAnswerError` in `classifyErr` and `answeredByError`, and a Tailscale-resolver input flag that skips `needsTunnel`/`needsICMP` and decides `service` in `cmd/tail-watch/classify.go`
- [x] 3.2 Add `cmd/tail-watch/classify_test.go` cases: DNS answer failure behind a working tunnel is `service` with no ICMP probe, timeout with an offline router is `control`, timeout with a working tunnel and no ICMP is `lan`, and a Tailscale-resolver failure is `service` with no disco ping or ICMP probe while a `tcp:53` check on that address keeps its old layer

## 4. Monitor UI

- [x] 4.1 Add the `dns` row type ("DNS lookup"), its `checkToString`/`checkFromString` cases and its name, type and expected-address controls in `cmd/tail-watch/ui/app.js`
- [x] 4.2 Add conversion and round-trip cases in `cmd/tail-watch/ui_checks_test.go` and Playwright tests (add, edit, lower-case Custom row) in `cmd/tail-watch/ui_checks_browser_test.go`

## 5. Live stack

- [x] 5.1 Add the DNS responder fixture `cmd/tail-watch/testdata/dns-fixture/main.go` (UDP 53, zone file re-read on each query)
- [x] 5.2 Add service `fx-dns` to `cmd/tail-watch/testdata/compose.live-notify.yaml` (tailscale image, `network_mode: service:lan-router`, mounts defaulted so other compose parses keep working)
- [x] 5.3 Build the fixture, write its zone file and start `fx-dns` in `scripts/live-stack.sh up`; fill `@LAN_FQDN@`; add the demo targets to `cmd/tail-watch/testdata/live-stack-demo.yaml` and the placeholder to `cmd/tail-watch/live_stack_demo_test.go`

## 6. Docs

- [x] 6.1 Update the root `README.md` checks bullet to **Seven checks.** naming `dns` (`TestREADMEAgrees`)
- [x] 6.2 Update `docs/reference/checks.md`, `docs/reference/config.md`, `docs/explanation/failure-layers.md`, `docs/how-to/monitor-ui.md` and `docs/how-to/troubleshoot.md`
- [x] 6.3 Update `docs/contributing/live-notification-test.md` and the `CLAUDE.md` layout and live-stack bullets for `dns.go` and `fx-dns`
- [x] 6.4 Add the `dns:` entry to `CHANGELOG.md` Unreleased and the read-only `dns-query` gap to `ROADMAP.md`

## 7. Validation

- [x] 7.1 `go build ./...`, `go vet ./...`, `go test ./...` (with the Playwright UI tests), `golangci-lint run`, `mise run vulncheck`
- [x] 7.2 `openspec validate add-dns-check --strict` and `openspec validate --specs --strict`
- [x] 7.3 `markdownlint-cli2@0.24.2`, `shellcheck scripts/live-stack.sh`, `git diff --check`
- [x] 7.4 Live check on the `tw-dns` stack per `design.md` "Live-Tailnet Verification"
