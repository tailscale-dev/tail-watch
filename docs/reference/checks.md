# Checks reference

A check is one string in a target's `checks` list. Each check runs on its target's
`interval` and is cancelled at its target's `timeout`. A check that times out counts
as a failure. First runs are spread across the interval so checks do not start in a
burst.

| Check | Syntax | Passes when |
| --- | --- | --- |
| ICMP echo | `icmp` | One echo reply arrives before the timeout. |
| TCP connect | `tcp:<port>` | A TCP connection to `addr:<port>` is established. |
| HTTP request | `http:<url>` or `http:<url>\|<text>`, or `http:[status=<set>] [method=GET\|HEAD] <url>[\|<text>]` | The status is in `<set>` (200–399 when `<set>` is omitted) and, when `<text>` is given and the method is not `HEAD`, the body contains it. |
| Tailscale ping | `tsping` | tailscaled reports a disco pong. |
| TLS certificate | `tls:<port>`, `tls:<port>\|<window>` or `tls:<port>\|<window>\|<severity>` | The handshake succeeds and the leaf expires no sooner than `<window>` from now (7 days by default). |
| Node key expiry | `key-expiry`, `key-expiry:<window>` or `key-expiry:<window>\|<severity>` | The matching tailnet peer has no expiry or expires no sooner than `<window>` from now (7 days by default). |
| DNS lookup | `dns:<name>`, `dns:<name>\|<type>` or `dns:<name>\|<type>\|<expect>` | The resolver at `addr` returns the record (`A` by default), and `<expect>` when it is set. |

The same check string cannot appear twice in one target. Every check that fails
gets a failure layer; see [Failure layers](../explanation/failure-layers.md).

## Path and network

Checks use host sockets and do not bind to an interface. The target's `network`
declares the intended path:

- `tailnet` (default): IP checks should use Tailscale. On Linux, a target whose
  `addr` is a literal non-Tailscale IP is a remote subnet and needs accepted
  routes at startup.
- `local`: the host's ordinary route. `tsping` and `key-expiry` are rejected on a
  `local` target. A `dns:` check on the Tailscale resolver address is rejected
  there too; the loader messages are in [Configuration](config.md).

See [Monitor remote subnets and local LANs](../how-to/remote-subnets.md).

## `icmp`

Sends one echo request to the target's address, IPv4 or IPv6. A DNS name is
resolved first and an IPv4 address is preferred. It uses an unprivileged ICMP
socket when the host allows one and otherwise a raw socket.

| Result | Detail |
| --- | --- |
| Pass | Latency is the round-trip time. |
| Fail | `timeout: ...` when no reply arrives. |
| Fail | `cannot open an ICMP socket: set net.ipv4.ping_group_range or grant CAP_NET_RAW` when neither socket type can be opened. |

## `tcp:<port>`

`<port>` is an integer from 1 to 65535. The check opens a connection to
`addr:<port>` and closes it immediately without sending data. Latency is the
connect time. A refused connection fails with an error containing
`connection refused`.

## `http:<url>`

```yaml
checks:
  - "http:https://10.20.0.50:5001/"
  - "http:https://10.20.0.50:5001/|DSM"
  - "http:status=401 method=HEAD https://10.20.0.50:5001/admin"
```

A check whose text after `http:` starts with `http://` or `https://`,
ignoring case, is the original form: `GET` that URL, and everything after
the first `|` is body text, including further `|` characters. Options must
come before the URL, because a string that starts with the URL is the
original form, so `http:https://h/ status=401` requests the path
`/ status=401` with the default status range. Any other remainder is the
options form:

```text
http:[status=<set>] [method=GET|HEAD] <url>[|<text>]
```

`status` and `method` may appear in either order, each at most once, as
`key=value` tokens separated by spaces. The last token before `|` is the
URL. The URL must use `http` or `https` and include a host. The host must
equal the target's `addr`, ignoring case, a trailing dot, and equivalent IP
forms. To check a different host, define a separate target. Quote the string
in YAML because it contains a colon.

`<set>` is a comma-separated list with no spaces. Each entry is a code from
200 to 599 or a class `2xx`, `3xx`, `4xx` or `5xx` (`x` is lowercase). The
same entry cannot appear twice. A class and a code inside it, such as
`2xx,200`, are allowed. Codes below 200 are rejected. With no `status=`, a
response of 200 through 399 passes and any other status fails with
`HTTP status <code>`. With `status=`, only a listed code or class passes, and
a mismatch fails with `HTTP status <code>, want <set>` using the set as
written.

Behavior:

- `GET` is the default. `method=HEAD` sends `HEAD` and does not read the
  body. `HEAD` cannot be combined with body text, including an empty `|`.
- Redirects are not followed. With no `status=`, a `302` counts as up. A
  check written as `status=200` fails that `302` with
  `HTTP status 302, want 200`.
- The text after the first `|` is a literal, case-sensitive substring that
  must appear in the first 1 MiB of the body. If it is missing, the check
  fails with `body missing "<text>"; first 300 bytes: "<excerpt>"`. The URL
  part therefore cannot contain `|`. On a target with `http_headers` the
  excerpt is withheld, because the server may echo a header value:
  `body missing "<text>" (excerpt withheld: target sends http_headers)`.
  On a target with `http_headers`, an error raised after the request was
  sent (for example a malformed `Location` or chunked trailer) is reported as
  `response error withheld: target sends http_headers`.
- Opens a new connection for every run, ignores `HTTP_PROXY` and related
  environment variables, and verifies TLS certificates.
- With `insecure_tls: true` on the target, certificate verification is skipped
  for every `http:` check on that target.
- `http_headers` on the target is added to every `http:` check on it. The
  target must have an `http:` check. `Host` sets the request host; the
  connection still uses the URL's address. A `Host` value must be a valid
  host. A header name is rejected when
  its lowercase form contains `auth`, `cookie`, `token`, `secret`, `passw`,
  `key`, `session` or `credential` (so `X-Monkey` is rejected because it
  contains `key`), when the value is empty or only spaces and tabs, when
  the value has leading or trailing spaces or tabs, when a `Host` value is
  not `host` or `host:port` with a port from 1 to 65535, when its canonical name
  duplicates another header, when it is a framing header
  (`Content-Length`, `Transfer-Encoding`, `Connection`, `Keep-Alive`,
  `Proxy-Connection`, `TE`, `Trailer`, `Upgrade`, `Expect`), or when it
  is `Accept-Encoding`, which disables response decompression. Values are
  never logged or placed in errors, and a `body missing` error on the
  target carries no body excerpt. tail-watch has no secret source for
  check headers, so a check that needs credentials is not supported.
  The credential denylist is a guard, not a guarantee: a credential in a
  header whose name it misses, such as `X-Signature`, is accepted, so never
  put a credential in `http_headers`. When `collector.authorization` is on,
  `GET /api/v1/targets` shows header values only to editors; a viewer sees
  `[redacted]`. The value `[redacted]` is refused, because it is what a
  viewer sees in place of a value.

## `tsping`

Resolves `addr` to a Tailscale or subnet-routed IP and sends a disco ping through
the local tailscaled. It passes when tailscaled reports a pong before the timeout,
and records the path kind, the endpoint or DERP region, and the latency.

Name resolution for a non-IP `addr` prefers, in order: the peer's full MagicDNS
name, its short MagicDNS name, its hostname. Matching ignores case. If several
peers tie, the first by name is used and a warning is logged. If no peer matches,
the name is resolved with DNS.

| Path kind | Meaning |
| --- | --- |
| `direct` | Direct UDP path. The endpoint is recorded. |
| `derp` | Relayed through a DERP region. The region code is recorded. |
| `peer_relay` | Relayed through a peer relay. |

Failures:

| Error | Cause |
| --- | --- |
| `no peer handles <addr>; check grants to tag:monitor` | No peer in the collector's netmap routes the address, usually a missing grant. See [Write the ACLs](../how-to/acls.md). |
| `tsping returned no result` | tailscaled answered without a result. |
| other text | The error reported by tailscaled. |

## `tls:<port>`

`<port>` is an integer from 1 to 65535. `tls:443` dials `addr:443` and completes a
TLS handshake. A value that is not a port, such as `tls:10.20.0.50:443`, fails
to load and the error names the target and the check.

`tls:<port>|<window>` sets how far out the leaf must stay valid. `<window>` is a
whole number of days or hours: `14d`, `36h`. It runs from 1 hour to 3650 days.
A target cannot list two `tls:` checks with the same port and window: `tls:443`
and `tls:443|7d`, or `tls:443|14d` and `tls:443|336h`, fail to load as duplicate
checks, and so do two severities on one port and window.

`tls:<port>|<window>|<severity>` also sets the severity, `warn` or `page`, of a
`target.down` this check trips because the leaf expires inside the window. It
takes precedence over the target's `severity` and its route's. Every other
failure of the check takes the target's or route's severity as usual: a refused
or timed-out connection, a chain or name that does not verify, and a leaf that
has already expired or is not yet valid. Those failures do not depend on the
window, so every tier on the port fails alike and the target opens one incident
at its own severity. To set a severity with the default window, write
`tls:443|7d|warn`. Two checks on one port with different windows are different
checks, so a target can carry `tls:443|14d|warn` and `tls:443|3d|page`; see
[Warn before a certificate pages](../how-to/tls-expiry-tiers.md). Only `tls:` and
`key-expiry` checks take a severity.

The verified name is the owning peer's DNS name when `addr` is that peer's
Tailscale IP, its short name, or its full MagicDNS name. A subnet route does
not supply the name. Address a Service or Serve endpoint that is not a peer by
its full `name.tailnet.ts.net` name. A short name with no matching peer is
used as written, with one trailing dot removed.

The check passes when the handshake succeeds and the leaf's `NotAfter` is at
least the window (7 days by default) after the check. A leaf that expires sooner fails with
`certificate expires` and the expiry time in UTC. Chain and hostname checks
use the system roots. With `insecure_tls: true`, those checks are skipped and
the leaf dates still apply. The check does not consult a CRL or OCSP.

## `key-expiry`

Checks when the target peer's Tailscale node key expires, using the live IPN bus
view or the LocalAPI status cache (including the collector node itself). No
Tailscale API key or credential is used.

`key-expiry` uses a default window of 7 days. `key-expiry:<window>` sets a whole
number of days or hours (`14d`, `36h`), from 1 hour to 3650 days. Equivalent
checks on one target, such as `key-expiry` and `key-expiry:7d`, or `14d` and
`336h`, or two severities on the same window, fail to load as duplicates.

`key-expiry:<window>|<severity>` sets `warn` or `page` when an unexpired key
expires inside `<window>`. An already-expired key, an unknown peer, or a
status error takes the target's or route's severity instead, so tiered checks on
one target escalate cleanly as expiry approaches and open one incident once
expired.

Peer matching uses `addr` (Tailscale IP, full MagicDNS name, short name, or
hostname) and never matches a subnet router for a LAN IP behind it. Literal
non-Tailscale IP addresses (such as `10.20.0.50`) are rejected at load time;
monitor the subnet router's own Tailscale address instead. If no peer matches
`addr`, the check fails with `no peer matches <addr>; key-expiry requires a
tailnet peer` (classified as `unrouted`). Peers with key expiry disabled pass.
Rejected on `network: local` and under `collector.local_only`.

Put `key-expiry` on its own target (such as `nyc-router-key`) beside a subnet
router's `tsping`-only target. A router target only serves as a learned
suppression parent when `tsping` is its only check, so adding `key-expiry`
to that target causes dependency learning to create an extra implicit `tsping`
target.

## `dns:`

Looks up a name at the target. The target's address is the resolver, on port 53.
The check sends the query over UDP and repeats it over TCP when the answer is
truncated.

`dns:<name>` asks for an `A` record. The name may end in a dot but not start
with one, and each label is 1 to 63 bytes. `dns:<name>|<type>` sets the type to
`A` or `AAAA` (either case). `dns:<name>|<type>|<expect>` also requires one
answer to equal that address. An `A` expected address must be IPv4 (not
IPv4-mapped IPv6), and an `AAAA` one IPv6 without a zone. Two checks are
duplicates when they ask for the same name, type and address, ignoring case and
a trailing dot.

The address picks which resolver answers:

- `100.100.100.100` or `fd7a:115c:a1e0::53` asks tailscaled. MagicDNS names come
  from the netmap. Split-DNS names are forwarded only when the collector node
  accepts tailnet DNS (`--accept-dns`, or `TS_ACCEPT_DNS=true`). An unknown
  name in the tailnet's MagicDNS domain, and a split-DNS name when the node
  does not accept tailnet DNS, answer `SERVFAIL` from tailscaled (measured on
  tailscale 1.106.4), not `NXDOMAIN`. The check queries that address rather
  than LocalAPI `dns-query`, which needs write access the collector does not
  have. See [Roadmap](../../ROADMAP.md).
- Any other address is that host's DNS server. A server on a LAN behind a
  subnet router is an ordinary remote target, so a down router suppresses it.
  See [Failure layers](../explanation/failure-layers.md).

The collector's grant must allow `udp:53` and `tcp:53` to the resolver. That
is not needed for `100.100.100.100`, which is local to tailscaled. See
[ACLs](../how-to/acls.md).

The check passes when the response code is `NOERROR`, the answer section has a
record of the asked type, and, when an expected address is set, one of those
records is that address. A CNAME chain passes when a later record has the type.

| Result | Detail |
| --- | --- |
| Fail | `DNS NXDOMAIN for <name> (A)`, and the same shape for `SERVFAIL`, `REFUSED`, `FORMERR`, `NOTIMP`, or `RCODE <n>`, including an error reply that leaves out the question. |
| Fail | `DNS no A record for <name>` when the code is `NOERROR` and that type is absent. The type in the text is the one asked for. |
| Fail | `DNS A for <name> is 10.0.0.9, 10.0.0.10; want 10.0.0.5` when records came back and none is the expected address. |
| Fail | `DNS bad response from <addr> for <name> (<type>): ...` when the packet that matches the query cannot be parsed. |
| Fail | `timeout: ...` when no answer arrives, or an error containing `connection refused` when the port is closed. |

A `dns:` check on the Tailscale resolver address is rejected for
`network: local` and under `collector.local_only`. A resolver on any other
address is allowed in both. See [Configuration](config.md).

## Parent rules

`parent` is for suppression only. It does not change which node handles the
address. A parent must:

- name another target in the same config;
- have exactly one check, and that check must be `icmp` or `tsping`;
- not create a cycle.

An explicit `parent` is allowed on a `local` target. See
[Alert state](../explanation/alert-state.md) for what a down parent does to its
dependents.

## Result record

Every run produces a result with the target name, the check string (for example
`icmp` or `tcp:445`), the start time, the latency, the error if any, and for
`tsping` the path details. Under `--once`, each result is printed as
`<target> <check> ok <latency>` or `<target> <check> fail <error>`.
