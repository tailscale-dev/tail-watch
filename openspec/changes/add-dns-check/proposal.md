# Proposal

## Why

Split DNS behind a subnet router is a classic tailnet failure that nothing in
tail-watch watches today: the router is up, the resolver's port answers, and
names still stop resolving for tailnet clients. An `icmp` or `tcp:53` check on
the resolver passes through all of it. MagicDNS fails the same quiet way when a
peer drops out of the netmap or the collector node's DNS config goes stale. A
check that asks a resolver for a name and inspects the answer closes that gap
while staying up/down only.

## What Changes

- Add the `dns:` check: `dns:<name>[|<type>[|<expect>]]`. It sends one DNS
  query for `<name>` (record type `A` or `AAAA`, default `A`) to the target's
  `addr` on port 53 over UDP through `netEnv.Dial`, and repeats it over TCP when
  the UDP answer is truncated. It passes when the answer is `NOERROR` with at
  least one record of the type and, when `<expect>` is set, one of those
  records equals that address.
- It fails on no answer before the timeout, a refused query, a response code
  other than `NOERROR` (named as `NXDOMAIN`, `SERVFAIL`, `REFUSED`, ...), an
  empty answer, a wrong answer, or a malformed response.
- Tailscaled mode: a `dns:` check on a target whose `addr` is Tailscale's
  resolver address (`100.100.100.100` or `fd7a:115c:a1e0::53`) asks tailscaled's
  own MagicDNS and split-DNS resolver through the host route. It is rejected on
  `network: local` targets and under `collector.local_only`.
- Classification: a resolver that answered (any DNS answer failure) counts as a
  device answer, so a resolver behind a subnet router is `service` once the
  tunnel works, and `control`, `tunnel` or `lan` otherwise, with the router's
  learned-parent suppression unchanged. A tailscaled-mode failure is `service`
  with no supplemental probes.
- Equivalent `dns:` checks (name case, trailing dot, default type) are
  duplicates.
- Monitor UI: a "DNS lookup" check row with name, record type and optional
  expected address.
- Live stack: a small DNS responder fixture (`fx-dns`) on the `10.10.53.0/24`
  LAN behind `lan-router`, and demo targets for both modes.

Delivers the ROADMAP.md Near-Term item "DNS / MagicDNS and split-DNS check
(`dns:`)", with one deviation recorded in `design.md`: tailscaled mode queries
`100.100.100.100` over the host route, not `local.Client.QueryDNS`, because the
LocalAPI `dns-query` endpoint needs write access.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `reachability-checks`: adds `DNS check`, `DNS check answers`, `DNS check
  failures` and `DNS check through tailscaled`.
- `collector-config`: `Check syntax` accepts `dns:<name>[|<type>[|<expect>]]`;
  adds `DNS check syntax` (name, type, expected address, duplicates) and
  `DNS check on the Tailscale resolver address` (rejected on `network: local`
  and in `local_only`).
- `failure-classification`: adds `DNS answers count as a device answer` and
  `Tailscale resolver failures`.
- `monitor-ui`: `Check rows` and `Check rows on submit` add the DNS lookup row;
  adds `DNS check rows`.

### Non-goals

- Related ROADMAP.md items this change does not deliver: richer `http:`
  assertions, interactive layered diagnostics (`diagnose`), Tailscale Services
  and exit-node checks, HA subnet router visibility, `discover:` tag discovery,
  `tsnetEnv`, and the Read-only Tailnet Status Board.
- Latency thresholds or answer-time metrics beyond the prober's existing series
  (CONTEXT.md "Not an NMS").
- Record types other than `A` and `AAAA`, DNSSEC validation, DNS over TLS or
  HTTPS, and a resolver port other than 53.
- Changing the tailnet's DNS settings, or reading tailscaled's DNS config to
  name the split-DNS upstream behind a tailscaled-mode failure.
- Using `local.Client.QueryDNS` (see `design.md`, open question for the owner).

## Impact

- **Code:** new `cmd/tail-watch/dns.go`; `cmd/tail-watch/checks.go` (kind
  constant, `knownCheckKinds`, `parseCheck`, `probeKey`),
  `cmd/tail-watch/config.go`, `cmd/tail-watch/classify.go`,
  `cmd/tail-watch/ui/app.js`.
- **Tests:** `dns_test.go`, `config_test.go`, `classify_test.go`,
  `ui_checks_test.go`, `ui_checks_browser_test.go`, `live_stack_demo_test.go`.
- **Live stack:** `cmd/tail-watch/testdata/dns-fixture/main.go`,
  `cmd/tail-watch/testdata/compose.live-notify.yaml` (service `fx-dns`, not
  started by any `TestLive*` test), `scripts/live-stack.sh`,
  `cmd/tail-watch/testdata/live-stack-demo.yaml`.
- **Docs:** `docs/reference/checks.md`, `docs/reference/config.md`,
  `docs/explanation/failure-layers.md`, `docs/how-to/monitor-ui.md`,
  `docs/how-to/troubleshoot.md`, `docs/contributing/live-notification-test.md`,
  `CLAUDE.md`, `CHANGELOG.md`, `ROADMAP.md` (the QueryDNS gap).
- **Root README.md:** the "What you get" checks bullet becomes **Seven checks.**
  and names `dns`, because `TestREADMEAgrees` ties it to `knownCheckKinds()`. No
  sink type, failure layer, alert state, deployment mode or requirement changes.
- **Dependencies:** none. `golang.org/x/net/dns/dnsmessage` is in the existing
  `golang.org/x/net` requirement and `tailscale.com/net/tsaddr` and
  `tailscale.com/util/dnsname` are in the pinned `tailscale.com`; `go.mod` and
  the gvisor pin do not change.
