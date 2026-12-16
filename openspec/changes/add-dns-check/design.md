# Design

## Context

tail-watch has six check kinds (`icmp`, `tcp`, `http`, `tsping`, `tls`,
`key-expiry`). None of them asks a resolver for a name. A split-DNS resolver
behind a subnet router can keep answering `icmp` and `tcp:53` while returning
`SERVFAIL` or a stale record, and tailnet clients then fail to reach names that
every reachability check calls healthy.

Checks are parsed in `checks.go` (`parseCheck`, `knownCheckKinds`, `probeKey`),
validated per target in `config.go` (`validateCheckForTarget`), and classified in
`classify.go`, where `answeredByError` decides which errors prove the device
answered. Dependency learning (`learn.go`) learns a subnet router parent for every
remote LAN target from its `addr`, whatever its checks.

Two facts measured on the live stack (`tw-dns`, tailscale v1.106.4) shape the
design:

- `tailscale dns query <fixture>.ts.net A` run as uid 65532 (the image user)
  fails with `dns-query access denied`. The LocalAPI handler behind
  `local.Client.QueryDNS` requires write access, which only root or the
  configured operator has.
- `nslookup <fixture>.ts.net 100.100.100.100` run as uid 65532 in the same
  namespace answers with the fixture's Tailscale IP. Kernel-mode tailscaled
  serves its resolver on `100.100.100.100` through the host route, and an
  unknown name in the tailnet domain answers `SERVFAIL`.

## Goals / Non-Goals

Goals:

- One `dns:` check kind that probes a resolver for one name and reports up or
  down.
- A resolver behind a subnet router gets the router's dependency suppression
  with no new learning code.
- A way to check tailscaled's own MagicDNS and split-DNS answers.
- The collector keeps running with LocalAPI read access only.

Non-goals: latency thresholds, record types beyond `A`/`AAAA`, DNSSEC, DoT/DoH,
custom resolver ports, and reading tailscaled's DNS config.

## Decisions

### D1. Check syntax: `dns:<name>[|<type>[|<expect>]]`

- `<name>` is required: a DNS name, trailing dot optional, validated with
  `tailscale.com/util/dnsname.ToFQDN` (Tailscale-owned, already linked) plus a
  check that every label is 1 to 63 bytes and the name has no leading dot.
  `ToFQDN` in v1.106.4 checks a label's length only at a following dot, so a
  long final label passes it and then fails `dnsmessage` packing on every
  probe; that is a small Tailscale gap to report.
- `<expect>` must not carry an IPv6 zone (`fe80::1%eth0`): a DNS record has
  none, so it could never match.
- `<type>` is `A` or `AAAA`, case-insensitive, default `A`.
- `<expect>` is optional: an IP address of the type's family (`A` takes IPv4,
  `AAAA` IPv6). A type is needed before an expected address, the same way
  `tls:` needs a window before a severity.
- The result's check name is the check string as configured.
- `probeKey` is `dns:<lower-case name, no trailing dot>|<upper-case type>|<expect
  canonical form>`, so `dns:nas.corp`, `dns:NAS.corp.|A` and `dns:nas.corp|a` are
  duplicates on one target.

The resolver is the target's `addr`, not part of the check string. This follows
`tcp:` and `tls:`, which take only the port, and it is what makes D4 free:
learning, `routeFor` and `handlerPeer` all key off `addr`.

Rejected: `dns:<server>/<name>` or a server option in the string. The `addr`
would then name a different host than the one probed, which the `http:` rule
("HTTP URL addresses the target") already forbids for the same reason.

### D2. Query and answer (`dns.go`)

- Build one query with `golang.org/x/net/dns/dnsmessage` (in the existing
  `golang.org/x/net` requirement): random ID, recursion desired, one question.
- Send it over UDP with `netEnv.Dial(ctx, "udp", addr:53)`, with the
  connection's deadline taken from the context. Read until a response with the
  query's ID and question arrives; ignore any other packet. A response with the
  query's ID and no question section is accepted only when its RCODE is not
  `NOERROR`: resolvers often answer `FORMERR` or `REFUSED` without echoing the
  question, and waiting would turn a refusal into a timeout. A question-less
  `NOERROR` is still ignored, so a spoofed packet can only fail the check.
- When the response has the TC bit, repeat the query over TCP
  (`netEnv.Dial(ctx, "tcp", addr:53)`, two-byte length prefix) and use that
  answer.
- Pass when the RCODE is `NOERROR` and the answer section has at least one
  record of the queried type, and, when `<expect>` is set, one of them equals it
  (compared as `netip.Addr`, so IPv6 forms match). Records of the type are taken
  from the whole answer section, so a CNAME chain passes.
- Latency is the time to the answer used.

Why `dnsmessage` and not `tailscale.com/net/dns/resolver`: the resolver package
is tailscaled's forwarder and needs a full `dns.Config`, a `netmon` and a
`health` tracker; it is not a client. `dnsmessage` is what tailscaled itself
uses to build and parse messages, so this is the same codec.

### D3. Failures and their errors

All DNS answer failures are one error type, `*dnsAnswerError`, so
classification can tell them apart from transport errors:

| Failure | Error text |
| ------- | ---------- |
| No answer before the timeout | `timeout: ...` (through `classifyProbeErr`) |
| ICMP port unreachable on UDP | `... connection refused` (the dial or read error) |
| RCODE not `NOERROR` | `DNS NXDOMAIN for nas.corp.example (A)`; also `SERVFAIL`, `REFUSED`, `FORMERR`, `NOTIMP`, or `RCODE <n>` |
| `NOERROR`, no record of the type | `DNS no A record for nas.corp.example` |
| Records present, none equals `<expect>` | `DNS A for nas.corp.example is 10.0.0.9, 10.0.0.10; want 10.0.0.5` |
| Unparseable response | `DNS bad response from <addr> for nas.corp.example (A): <parse error>` |

### D4. Classification and suppression

- `*dnsAnswerError` gets a new `errClass` (`errDNS`) that `answeredByError`
  treats like `errRefused`, `errHTTP` and `errTLS`: the resolver answered, so the
  layer is `service` once the tunnel is known to work, and no ICMP echo is sent.
- A timeout keeps the existing path: the classifier asks the handling node's
  tunnel and then pings the resolver to choose `lan` or `service`.
- A resolver on a LAN behind a subnet router is a remote LAN target like any
  `icmp` or `tcp:` target there. Learning gives it the router as parent, and when
  the router is down its failures classify `control` or `tunnel` and the
  existing dependency suppression holds its alert. No learning or suppression
  code changes.
- A resolver that is itself a tailnet node is a Tailscale-node target, and its
  answered failures are `service` (no LAN layer), as today.

### D5. Tailscaled mode: the Tailscale resolver address

A `dns:` check on a target whose `addr` is `100.100.100.100` or
`fd7a:115c:a1e0::53` (`tsaddr.TailscaleServiceIP`,
`tsaddr.TailscaleServiceIPv6`) asks tailscaled's resolver. The query path is the
same as D2: the host route sends it to tailscaled, which answers MagicDNS names
from the netmap and forwards split-DNS domains to their configured resolvers,
over the tailnet when those sit behind a subnet router.

- There is no tailnet path to test, and the address belongs to no peer, so
  without a rule it would classify `unrouted`. The rule: a failing `dns:` check
  on the Tailscale resolver address is `service`, with no disco ping or ICMP
  echo. Learning already skips it (a Tailscale IP is a node target), so it has
  no learned parent; an explicit `parent:` still works, which is how an operator
  ties a split-DNS name to the router its resolver sits behind.
- Only `dns:` checks get this rule. Other checks on that address keep their
  current behavior.
- The `tsResolverDNS` guards in `needsTunnel` and `needsICMP` are
  belt-and-braces: `decideLayer` already returns `service` first, and the
  address never has a handling peer today, so no test fails when either guard
  alone is removed. They stay so a future peer match cannot send a disco ping
  or ICMP echo for it.
- It is rejected on `network: local` targets and under `collector.local_only`:
  there is no tailscaled to ask, and the address is only reachable through
  Tailscale's route.
- What it covers follows the collector node's DNS preference: tailscaled answers
  MagicDNS names either way, but forwards split-DNS domains only when the node
  accepts tailnet DNS (`--accept-dns`, `TS_ACCEPT_DNS=true`). The docs say so.

Rejected: `local.Client.QueryDNS`, which the roadmap item names. Its LocalAPI
handler (`/localapi/v0/dns-query`) requires write access "for privacy reasons",
and the live stack confirms uid 65532 gets `dns-query access denied`.
`docs/how-to/deploy.md` promises the collector needs read access only and no
`tailscale set --operator`; making it the operator would also let it change
prefs. Querying `100.100.100.100` reaches the same `net/dns` manager with no
privilege, and tail-watch already requires kernel-mode tailscaled, which serves
that route. This follows the dogfooding rule: the resolver queried is
tailscaled's own, and the gap is recorded (D9) instead of worked around
silently.

Rejected: a separate check kind (`magicdns:`) or a mode flag in the string. The
resolver address is already explicit in `addr`, the query is the same, and only
classification differs.

### D6. `network: local` and `local_only` for resolver mode

Resolver mode is a socket to `addr`, like `tcp:`, so it is allowed on
`network: local` targets and under `collector.local_only` (the ProxyGroup
sidecar can watch a cluster or LAN resolver). It then classifies from device
evidence alone, like every local target.

### D7. Monitor UI row

A "DNS lookup" row (type value `dns`) with a name field, a record type select
(`A`, `AAAA`) and an optional expected address. On submit it sends
`dns:<name>`, adding `|<type>` when the type is not `A` or an expected address
is set, and `|<expect>` when set. When editing, a stored string becomes a DNS row only
when the row would send it back unchanged (`dns:<name>`, `dns:<name>|AAAA`,
`dns:<name>|A|<expect>`, `dns:<name>|AAAA|<expect>`); any other `dns:` string,
such as `dns:<name>|A` or a lower-case type, stays a Custom row and is sent
unchanged, so editing never rewrites a stored check. The address field is the resolver, as for TCP.
The probe endpoint needs no change: it runs any parsed check.

### D8. Live-stack fixture

Busybox in `tailscale/tailscale` has no DNS server applet, so the fixture is a
small Go responder, `cmd/tail-watch/testdata/dns-fixture/main.go`, built with
`dnsmessage` (no new module) by `scripts/live-stack.sh up` and mounted into a
`tailscale/tailscale` container (`fx-dns`) that shares `lan-router`'s network
namespace, the way `fx-tls` shares `fx-http`'s. It binds `10.10.53.1:53` (an
unbound UDP socket would answer from the router's Tailscale address, which the
client drops), retrying while `lan-router` adds that address, and reads a zone file (`<name> <A|AAAA> <ip>` lines) on every query, so editing the
file flips an answer while the stack runs: a listed name answers, a name listed
only with another type answers empty, an unlisted name answers `NXDOMAIN`.
No non-Tailscale image is added. `testdata/` keeps it out of `go build ./...`
and the release; no `TestLive*` test starts `fx-dns`, and the compose service
defaults its mounts so those tests' compose parse keeps working.

### D9. CONTEXT.md boundaries

- No credential, no change to tailscaled or the control server, no action
  taken, no shared state.
- No new Go dependency; `go.mod`, `tailscale.com` and the gvisor pin are
  unchanged.
- Not an NMS: the check is up/down; latency is only the prober's existing
  series.
- Dogfooding gap (to report to Tailscale and record in ROADMAP.md): the LocalAPI
  `dns-query` endpoint, which only reads, needs write access, so an
  unprivileged monitor cannot use `QueryDNS`. A read-only variant would let
  tail-watch use it and report the upstream resolvers it used.

## Risks / Trade-offs

- Querying `100.100.100.100` depends on the host route tailscaled installs in
  kernel mode. tail-watch already refuses userspace tailscaled at startup, so
  the route is there wherever a tailnet target runs.
- A tailscaled-mode `SERVFAIL` does not say which upstream failed. The
  operator ties it to a router with `parent:`, or adds a resolver-mode check on
  the upstream itself, which classifies through the router.
- UDP to a resolver that is down may answer ICMP port unreachable, which maps
  to `connection refused` and `service` once the tunnel works. That is right:
  the host answered and the DNS service did not.

## Migration Plan

Additive. Existing configs and `targets.json` load unchanged.

## Open Questions for the owner

- Should tail-watch use `local.Client.QueryDNS` for tailscaled mode, which
  would need `tailscale set --operator=tail-watch` (and give the collector
  power to change prefs), or raise a read-only `dns-query` with Tailscale?
  This change takes the conservative option: query `100.100.100.100`, keep the
  unprivileged deploy, and record the gap.

## Live-Tailnet Verification

On the `tw-dns` live stack:

1. Tailscaled mode: a target at `100.100.100.100` with `dns:<fixture>.ts.net|A|<fixture IP>`
   goes UP; a wrong expected address goes DOWN with layer `service`.
2. Resolver mode through `lan-router`: a target at `10.10.53.1` with
   `dns:nas.corp.test|A|10.10.53.20` goes UP; editing the zone file to a wrong
   address, then removing the name, takes it DOWN with layer `service` and the
   wrong-answer and `NXDOMAIN` errors.
3. Suppression: pausing `lan-router` takes the router target DOWN and the DNS
   target's alert is suppressed under it.
