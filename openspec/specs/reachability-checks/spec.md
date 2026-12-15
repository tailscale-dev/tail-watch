# reachability-checks Specification

## Purpose

Defines what each tail-watch check type proves about a target, how it reaches the
target through the tailnet, and what it records for later classification and
alerting.

## Requirements

### Requirement: Checks follow the declared network path

Every check SHALL use host sockets without binding to a physical interface.
A target's `network` SHALL be `tailnet` (default) or `local`. `tailnet` means
that the operator intends IP checks to use Tailscale; `local` means the host's
ordinary non-Tailscale route, including a directly connected LAN. Local targets
SHALL NOT receive learned tailnet parents or supplemental disco probes, and
SHALL reject `tsping` and `key-expiry` checks. An explicit reachability `parent` is still allowed.

#### Scenario: Subnet-routed device

- **WHEN** a `network: tailnet` target is in an approved subnet and the Linux
  collector accepts subnet routes
- **THEN** its IP checks use the installed Tailscale route

#### Scenario: Site-local monitoring

- **WHEN** a `network: local` device remains reachable on the collector's LAN
  while the site's Tailscale router is down
- **THEN** checks keep passing and no learned router dependency suppresses it

#### Scenario: Disco check on a local target

- **WHEN** a `network: local` target lists `tsping`
- **THEN** config validation fails naming the target and incompatible check

#### Scenario: Key-expiry check on a local target

- **WHEN** a `network: local` target lists `key-expiry`
- **THEN** config validation fails naming the target and incompatible check

### Requirement: HTTP URL addresses the target

The HTTP URL SHALL address the target's `addr` (allowing an equivalent DNS name);
otherwise it SHALL be a separate target with its own network and dependency.

#### Scenario: URL for another host

- **WHEN** a target with `addr: 10.20.0.50` lists
  `"http:https://10.20.0.60:5001/"`
- **THEN** config validation fails naming the target, the URL host and the `addr`

### Requirement: ICMP check

An `icmp` check SHALL send one ICMP echo request to the target's address (IPv4
or IPv6) and pass when a matching echo reply arrives before the timeout. It
SHALL use an unprivileged ICMP socket when the host allows one and otherwise a
raw ICMP socket. When neither can be opened, the check SHALL fail with an error
that names `net.ipv4.ping_group_range` and `CAP_NET_RAW`.

#### Scenario: Host answers

- **WHEN** the target replies to echo within the timeout
- **THEN** the check passes and records the round-trip time as its latency

#### Scenario: No reply

- **WHEN** no reply arrives before the timeout
- **THEN** the check fails with a timeout error

#### Scenario: No ICMP permission

- **WHEN** the process can open neither an unprivileged nor a raw ICMP socket
- **THEN** the check fails with an error telling the operator to set
  `net.ipv4.ping_group_range` or grant `CAP_NET_RAW`

### Requirement: TCP check

A `tcp:<port>` check SHALL pass when a TCP connection to the target's address
on that port is established before the timeout, and SHALL close the connection
immediately without sending data.

#### Scenario: Port closed

- **WHEN** the target refuses the connection
- **THEN** the check fails with an error containing "connection refused"

### Requirement: HTTP check

An `http:<url>` check SHALL send a GET request and pass when the response
status is 2xx or 3xx and, when a body match text is configured, the first
1 MiB of the body contains that text. It SHALL NOT follow redirects. It SHALL
open a new connection for every run. It SHALL verify TLS certificates unless the
target sets `insecure_tls: true`.

#### Scenario: Redirect counts as up

- **WHEN** the URL answers `302 Found`
- **THEN** the check passes without requesting the redirect location

#### Scenario: Body text missing

- **WHEN** the response is `200` but the body lacks the configured text
- **THEN** the check fails with an error quoting the wanted text and the first
  300 bytes of the body

#### Scenario: Self-signed device certificate

- **WHEN** the device presents a self-signed certificate and the target sets
  `insecure_tls: true`
- **THEN** the check passes if the status and body match

### Requirement: Tailscale ping check

A `tsping` check SHALL resolve the target's address to a Tailscale or
subnet-routed IP and send a disco ping through the local tailscaled. It SHALL
pass when tailscaled reports a pong before the timeout. It SHALL record the
Tailscale IP of the node that handled the address, the path kind (`direct`,
`derp` or `peer_relay`), the endpoint or DERP region, and the latency.

#### Scenario: Direct path

- **WHEN** the pong arrives over a direct UDP path
- **THEN** the check passes and records path kind `direct` with the endpoint

#### Scenario: Subnet-routed address

- **WHEN** a `tsping` targets a LAN address routed by `nyc-router`
- **THEN** the recorded handling node is `nyc-router`'s Tailscale IP

#### Scenario: No peer handles the address

- **WHEN** no peer in the collector's netmap routes the target's address
- **THEN** the check fails with an error saying no peer handles that address
  and to check grants to `tag:monitor`

### Requirement: Check timeouts and scheduling

Each check SHALL run on its target's interval and be cancelled at its target's
timeout. The collector SHALL spread each check's first run across its interval
so that checks do not start in a burst. A check that times out SHALL count as a
failure.

#### Scenario: Slow target

- **WHEN** a target's timeout is 5s and a TCP connect takes 8s
- **THEN** the check is cancelled at 5s and recorded as a failure

### Requirement: Check result record

Every check run SHALL produce a result containing the target name, the check
name (for example `icmp` or `tcp:445`), the start time, the latency, the error
if any, and for `tsping` the path details above. Results SHALL be delivered to
the collector's result consumers in the order checks complete for that target.

#### Scenario: Result consumers see failures

- **WHEN** a `tcp:445` check fails
- **THEN** a result with target, check `tcp:445` and the dial error is
  delivered to every registered result consumer

### Requirement: TLS expiry check

A `tls:<port>` check SHALL dial the target's `addr` on that port through the
collector's network path, complete a TLS handshake, and send no application
data. It SHALL verify the certificate chain with the system roots unless the
target sets `insecure_tls: true`. The check SHALL pass only when the handshake
and verification succeed and the leaf certificate's `NotAfter` is at least the
check's window after the current time. It SHALL fail when the leaf's `NotBefore` is
after the current time.

#### Scenario: Certificate valid for longer than 7 days

- **WHEN** the handshake succeeds and the leaf `NotAfter` is 8 days after the
  current time
- **THEN** the check passes and records the handshake latency

#### Scenario: Leaf expires in less than 7 days

- **WHEN** the handshake succeeds and the leaf `NotAfter` is 6 days after the
  current time
- **THEN** the check fails with an error containing `certificate expires` and
  that `NotAfter` time in RFC3339

#### Scenario: Leaf already expired

- **WHEN** the leaf `NotAfter` is before the current time and `insecure_tls` is
  unset
- **THEN** the check fails

### Requirement: TLS expiry window

A `tls:` check's window SHALL be the `<window>` of `tls:<port>|<window>`, and 7 times 24
hours when the check names none.

#### Scenario: Per-check window

- **WHEN** the leaf `NotAfter` is 10 days after the current time and the target
  has `tls:443|14d|warn` and `tls:443|3d|page`
- **THEN** `tls:443|14d|warn` fails with an error containing `certificate expires`
  and `tls:443|3d|page` passes

#### Scenario: Window in hours is inclusive

- **WHEN** the leaf `NotAfter` is exactly 240 hours after the current time
- **THEN** `tls:443|240h` passes and `tls:443|241h` fails

### Requirement: TLS verified name

Unless the target sets `insecure_tls: true`, a `tls:` check SHALL verify the first of
these names that applies:

- When `addr` matches a peer in tailnet status, by Tailscale IP, full MagicDNS name,
  short MagicDNS name, or hostname, and that peer has a DNS name: that DNS name with
  one trailing dot removed. A peer that only routes `addr` as a subnet SHALL NOT
  match.
- When `addr` is a DNS name: `addr` with one trailing dot removed.
- Otherwise: the IP address.

#### Scenario: Serve certificate on a Tailscale IP

- **WHEN** `addr` is `100.64.0.8`, tailnet status shows that IP on a peer whose
  DNS name is `nas.tailnet.ts.net.`, and the server presents a chain trusted by
  the system roots whose leaf is valid for `nas.tailnet.ts.net` with `NotAfter`
  30 days away
- **THEN** the check passes

#### Scenario: Service certificate addressed by its ts.net name

- **WHEN** `addr` is `web.tailnet.ts.net`, that name matches no peer, and the
  server presents a chain trusted by the system roots whose leaf is valid for
  `web.tailnet.ts.net` with `NotAfter` 30 days away
- **THEN** the check passes

#### Scenario: Subnet route does not supply the certificate name

- **WHEN** `addr` is `10.20.0.50`, the only peer relationship is a subnet route
  advertised by a peer named `nyc-router.tailnet.ts.net`, and the certificate
  is valid only for `nyc-router.tailnet.ts.net`
- **THEN** the check fails name verification

#### Scenario: Short name with no peer keeps the short name

- **WHEN** `addr` is `nas`, tailnet status has no matching peer, and the
  certificate is valid only for `nas.tailnet.ts.net`
- **THEN** the check fails name verification

### Requirement: TLS verified name without tailnet status

When tailnet status cannot be read, including a `collector.local_only`
collector, a `tls:` check SHALL skip matching a peer and the verified name rules
still apply. A status failure SHALL NOT by itself fail the check.

#### Scenario: Status unavailable still dials a DNS name

- **WHEN** the collector is `collector.local_only`, `addr` is
  `web.example.ts.net`, and the leaf is valid for that name with `NotAfter`
  30 days away
- **THEN** the check passes without reading tailnet status

### Requirement: TLS check with insecure_tls

With `insecure_tls: true` a `tls:` check SHALL skip chain and hostname
verification and SHALL still enforce the same leaf `NotAfter` window and
`NotBefore` rule as the TLS expiry check, and SHALL fail when the server presents
no certificate.

#### Scenario: Self-signed leaf watched for expiry

- **WHEN** the target sets `insecure_tls: true` and the server presents a
  self-signed leaf whose `NotAfter` is 30 days away
- **THEN** the check passes

#### Scenario: Self-signed leaf inside the window

- **WHEN** the target sets `insecure_tls: true` and the self-signed leaf's
  `NotAfter` is 2 days away
- **THEN** the check fails with an error containing `certificate expires`

### Requirement: No TLS revocation lookups

A `tls:` check SHALL NOT fetch a CRL or an OCSP response.

#### Scenario: Leaf lists revocation endpoints

- **WHEN** the leaf names a CRL distribution point and an OCSP responder
- **THEN** the check sends no request to either

### Requirement: TLS check errors and result

On expiry the `tls:` check error SHALL contain the text `certificate expires`
and the leaf `NotAfter` in RFC3339, and SHALL name the leaf by its first DNS SAN,
or by its subject when it has no DNS SAN. On a not-yet-valid leaf the error
SHALL contain the text `certificate is not valid before` and the leaf
`NotBefore` in RFC3339. The result's check name SHALL be the check string as
configured, such as `tls:443` or `tls:443|14d|warn`. Latency SHALL be the time to
finish the handshake.

#### Scenario: Leaf not yet valid

- **WHEN** the target sets `insecure_tls: true` and the leaf `NotBefore` is one hour
  after the current time
- **THEN** the check fails with an error containing
  `certificate is not valid before` and that `NotBefore` time in RFC3339

#### Scenario: Expiring leaf named by its DNS SAN

- **WHEN** a `tls:443` check completes the handshake and the leaf, whose first DNS SAN
  is `nas.tailnet.ts.net`, expires in 6 days
- **THEN** the check fails with an error that names `nas.tailnet.ts.net`

### Requirement: TLS check severity

The `|<severity>` of `tls:<port>|<window>|<severity>` SHALL apply only to an expiry
failure of a leaf whose `NotAfter` is still after the current time; every other failure
SHALL carry no check severity.

#### Scenario: Only a valid leaf inside the window carries the check severity

- **WHEN** `tls:443|14d|warn` fails because the leaf expires in 10 days, and
  later because the port refuses the connection, and later because the leaf
  expired an hour ago with `insecure_tls: true`
- **THEN** only the first failure carries severity `warn`

### Requirement: Node key expiry check

A `key-expiry` check (`key-expiry`, `key-expiry:<window>`, or
`key-expiry:<window>|<severity>`) SHALL resolve the target's `addr` to a tailnet peer
using the live IPN bus view when seeded and otherwise the LocalAPI `Status()` cache,
including `Status.Self`.

#### Scenario: Self node resolves even when presence is seeded

- **WHEN** `presence` is seeded without `Status.Self` and `addr` matches `Status.Self`
- **THEN** `key-expiry` resolves `Status.Self` from `Status()` and checks its key expiry

### Requirement: Node key expiry peer matching

A `key-expiry` check SHALL match a peer by Tailscale IP, full MagicDNS name, short
MagicDNS name, or hostname (without allowing a hostname-only peer match in `presence` to
shadow `Status.Self` matching by MagicDNS name), and SHALL NOT match a peer that only
routes `addr` as a subnet.

#### Scenario: Self node resolves over hostname-only peer collision

- **WHEN** `presence` is seeded with a peer whose hostname matches `addr` while
  `Status.Self` matches `addr` by MagicDNS name
- **THEN** `key-expiry` checks `Status.Self` rather than the hostname-only peer

### Requirement: Node key expiry lookup failures

If no peer matches `addr`, a `key-expiry` check SHALL fail with
`no peer matches <addr>; key-expiry requires a tailnet peer`. If tailnet status cannot
be read, the check SHALL fail with that status error.

#### Scenario: Missing peer fails with clear message

- **WHEN** `addr` is an unowned Tailscale IP or unknown name matching no peer
- **THEN** `key-expiry` fails with `no peer matches <addr>; key-expiry requires a tailnet peer`

### Requirement: Node key expiry window

A `key-expiry` check SHALL pass when the peer's node key does not expire (zero
`KeyExpiry` and `Expired` false) or when `KeyExpiry` is at least the check's window
after the current time. The window SHALL be `<window>` when given, and 7 times 24 hours
otherwise.

#### Scenario: Key expiry disabled passes

- **WHEN** the peer matching `addr` has zero `KeyExpiry` and `Expired` false
- **THEN** `key-expiry` passes

#### Scenario: Key valid beyond window passes

- **WHEN** the peer's `KeyExpiry` is 8 days after the current time
- **THEN** `key-expiry` passes

#### Scenario: Key-expiry window in hours is inclusive

- **WHEN** the peer's `KeyExpiry` is exactly 240 hours after the current time
- **THEN** `key-expiry:240h` passes and `key-expiry:241h` fails

### Requirement: Node key expiry errors

When `Expired` is true or a non-zero `KeyExpiry` is not after the current time, a
`key-expiry` check SHALL fail with an error containing `node key expired` and the peer name (plus
`KeyExpiry` in RFC3339 when non-zero). When `KeyExpiry` is after the current time and
before `now + window`, the check SHALL fail with an error containing `node key expires`
and `KeyExpiry` in RFC3339 followed by the peer name.

#### Scenario: Key expires inside window fails

- **WHEN** the peer's `KeyExpiry` is 6 days after the current time
- **THEN** `key-expiry` fails with an error containing `node key expires` and that
  `KeyExpiry` in RFC3339

### Requirement: Node key expiry result and severity

The result's check name SHALL be the check string as configured, such as `key-expiry`
or `key-expiry:14d|warn`. The `|<severity>` SHALL apply only to an unexpired key inside
the window; an already-expired key, missing peer, or status failure SHALL carry no
check severity.

#### Scenario: Only an unexpired key inside the window carries check severity

- **WHEN** `key-expiry:14d|warn` fails because the key expires in 10 days, later
  because the key already expired, and later because no peer matches `addr`
- **THEN** only the first failure carries severity `warn`
