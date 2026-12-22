# failure-classification Specification

## Purpose

Assigns every failed check result a failure layer (control, tunnel, LAN,
service, or unrouted) using the tailnet's own view, so alerts can say why a
target is unreachable and which failure is the root cause.

## Requirements

### Requirement: Classified results

Every check result SHALL pass through classification before reaching alerting.
A passing result SHALL carry an empty layer. A failing result SHALL carry
exactly one of the layers `control`, `tunnel`, `lan`, `service` or `unrouted`.
Each classified result SHALL also carry the target's current parent (a target
name, or empty) and, when known, path details: kind (`direct`, `derp` or
`peer_relay`), endpoint or DERP region, and latency. Per-target delivery order
SHALL be preserved.

#### Scenario: Passing result

- **WHEN** a `tcp:445` check on `nyc-nas` passes
- **THEN** the classified result has an empty layer and parent `nyc-router`

### Requirement: Layer decision order

For a `network: tailnet` failing result, the classifier SHALL decide the layer from the
bottom up and stop at the first match:

1. `unrouted`: the target's handling node is unknown.
2. `control`: presence reports the handling node as known and offline.
3. `tunnel`: a disco ping to the handling node fails.
4. `service`: the device demonstrably answered.
5. `lan`: the tunnel to the handling node works but the device does not answer.

#### Scenario: Router offline in control

- **WHEN** `nyc-nas`'s `icmp` check fails and presence reports `nyc-router`
  known and offline
- **THEN** the layer is `control`

#### Scenario: Router online but no WireGuard path

- **WHEN** `nyc-nas`'s `icmp` check fails, `nyc-router` is online, and a disco
  ping to `nyc-router` fails
- **THEN** the layer is `tunnel`

#### Scenario: Device off the LAN

- **WHEN** `nyc-core-switch`'s `icmp` check fails and a disco ping to
  `nyc-router` succeeds
- **THEN** the layer is `lan`

#### Scenario: Presence unknown

- **WHEN** the IPN bus is disconnected and `nyc-nas`'s `icmp` check fails
- **THEN** the classifier does not choose `control` and continues with the
  disco ping to decide between `tunnel` and `lan`

### Requirement: Unknown handling node

For a `network: tailnet` target, the classifier SHALL treat its handling node as
unknown when there is no learned handler and no peer owns or routes the address. An
explicit suppression parent SHALL NOT count as proof that a tailnet handler exists.

#### Scenario: Missing handling node

- **WHEN** `lab-pdu`'s address is not handled by any peer and its `icmp` check
  fails
- **THEN** the layer is `unrouted`

#### Scenario: Explicit parent without a handler

- **WHEN** `network: tailnet` target `lab-pdu` has an explicit parent, no learned handler, and no peer owns
  or routes its address, and its `icmp` check fails
- **THEN** the layer is `unrouted`

### Requirement: Device answer evidence

The classifier SHALL treat the device as having demonstrably answered when the
failure is a TCP refusal, an HTTP status or body mismatch, or a TLS error, or when
an ICMP echo to the device succeeds.

#### Scenario: Port refused

- **WHEN** `nyc-nas`'s `tcp:445` check fails with "connection refused" and the
  tunnel to `nyc-router` works
- **THEN** the layer is `service` and no ICMP probe is sent

#### Scenario: Port times out but host pings

- **WHEN** `nyc-nas`'s `tcp:445` check times out, the tunnel works, and an ICMP
  echo to `10.20.0.50` succeeds
- **THEN** the layer is `service`

### Requirement: Tailscale-node targets have no LAN layer

For a Tailscale-node target, the classifier SHALL use `service` where it would
otherwise use `lan`, because there is no LAN behind it.

#### Scenario: Tailscale node service down

- **WHEN** target `build-1` (a Tailscale node) fails `http:` and a disco ping to
  `build-1` succeeds
- **THEN** the layer is `service`

### Requirement: Local network classification

For a `network: local` failing result, the classifier SHALL use device evidence to
choose `service` or `lan` (steps 4 and 5 of the layer decision order), without
consulting tailnet presence, routes or disco probes.

#### Scenario: Local target does not answer

- **WHEN** a `network: local` target's `icmp` check fails and the device does not
  answer
- **THEN** the layer is `lan`, and no presence lookup or disco ping is used

### Requirement: Failed tsping checks

When the failing check is itself `tsping`, the classifier SHALL treat that
result as the disco ping to the handling node. It SHALL choose `control` when
presence reports the node offline, and `tunnel` otherwise, without sending
another ping.

#### Scenario: Router tsping fails while online

- **WHEN** `nyc-subnet-router`'s `tsping` check fails and presence reports
  `nyc-router` online
- **THEN** the layer is `tunnel`

### Requirement: Supplemental probes

Supplemental disco pings and ICMP echoes SHALL go through the collector's
network access and the local tailscaled, like regular checks. They SHALL use
the timeout of the target being classified. Results SHALL be shared through a
per-key cache:

- a disco-ping result per handling node
- an ICMP result per target address

A cached result SHALL be reused for 10 seconds or the triggering target's
interval, whichever is shorter.

#### Scenario: Supplemental probes are not checks

- **WHEN** a supplemental probe runs
- **THEN** it does not appear as a check on the status page and does not
  change the prober result metrics

### Requirement: Supplemental probe sharing

At most one supplemental probe per key SHALL be in flight at a time, and
concurrent callers SHALL wait for and share its result. A fresh passing result
from the target's own `icmp` or `tsping` check SHALL be used in place of a
supplemental probe.

#### Scenario: Forty devices behind one router

- **WHEN** 40 targets behind `nyc-router` fail within the same second
- **THEN** exactly one disco ping to `nyc-router` is sent, and all 40 results
  use its outcome

### Requirement: Path reporting

For every `tsping` result, whether from a configured check or a supplemental
probe of that target, the classifier SHALL record the path. It SHALL export
`tailwatch_path{target,kind}` with value 1 for the current kind and 0 for the other
kinds (`direct`, `derp`, `peer_relay`). A path change SHALL NOT make a
result fail.

#### Scenario: Fallback to DERP

- **WHEN** `nyc-subnet-router`'s `tsping` succeeds via DERP region `nyc` after
  previously being direct
- **THEN** `tailwatch_path{target="nyc-subnet-router",kind="derp"}` is 1, the
  `direct` series is 0, and the result still passes

### Requirement: Layer metric

The classifier SHALL increment `tailwatch_failure_layer_total{target,layer}` once
for every failing result, using the assigned layer.

#### Scenario: Count by layer

- **WHEN** `nyc-nas` fails three times with layer `service`
- **THEN** `tailwatch_failure_layer_total{target="nyc-nas",layer="service"}`
  increases by 3

### Requirement: TLS expiry counts as a device answer

A `tls:` check that fails certificate verification, or that fails because the
leaf expires within 7 days or is not yet valid, SHALL be a TLS error for layer
decision. The classifier SHALL treat that error the same way it treats a TCP
refusal or an HTTP status or body mismatch: the device answered, the layer is
`service` once the tunnel is known to work, and the classifier SHALL NOT send
an ICMP echo to decide the layer.

#### Scenario: Certificate expires soon behind a working tunnel

- **WHEN** `nyc-nas`'s `tls:443` check fails with an error containing
  `certificate expires` and a disco ping to `nyc-router` succeeds
- **THEN** the layer is `service` and no ICMP probe is sent

#### Scenario: Certificate name mismatch behind a working tunnel

- **WHEN** `nyc-nas`'s `tls:443` check fails certificate name verification and
  a disco ping to `nyc-router` succeeds
- **THEN** the layer is `service` and no ICMP probe is sent

### Requirement: Node key expiry failures

A failing `key-expiry` check SHALL NOT trigger supplemental disco pings or ICMP echoes.
When the failure is because no peer matches `addr`, the classifier SHALL assign layer
`unrouted` (even if a subnet router handles `addr`). For any other `key-expiry`
failure, including an expiring key, an expired key, or a tailscaled status failure,
the classifier SHALL assign layer `control`.

#### Scenario: Expiring or expired node key classifies as control

- **WHEN** a `key-expiry` check fails because the peer's key expires inside the window
  or is expired
- **THEN** the layer is `control` and neither a disco ping nor an ICMP probe is sent

#### Scenario: Missing peer classifies as unrouted

- **WHEN** `key-expiry` fails because no peer owns `addr` (e.g., an unknown name or
  unowned Tailscale IP, or even behind a subnet router)
- **THEN** the layer is `unrouted` and neither a disco ping nor an ICMP probe is sent

#### Scenario: Status error classifies as control

- **WHEN** `key-expiry` fails because tailscaled status cannot be read
- **THEN** the layer is `control` and neither a disco ping nor an ICMP probe is sent

### Requirement: DNS answers count as a device answer

A `dns:` check failure that carries a DNS answer (a response code other than
`NOERROR`, an empty or wrong answer, or an unparseable response) SHALL be treated as
the device having answered, like a TCP refusal: the layer is `service` once the tunnel
is known to work, and no ICMP echo is sent. A `dns:` timeout SHALL follow the layer
decision order unchanged.

#### Scenario: SERVFAIL behind a working tunnel

- **WHEN** `nyc-dns` at `10.20.0.53` fails `dns:nas.corp.example` with `SERVFAIL` and
  a disco ping to `nyc-router` succeeds
- **THEN** the layer is `service` and no ICMP probe is sent

#### Scenario: Resolver behind a router that is offline

- **WHEN** `nyc-dns` at `10.20.0.53` fails `dns:nas.corp.example` with a timeout and
  presence reports `nyc-router` known and offline
- **THEN** the layer is `control` and the parent is `nyc-router`

#### Scenario: Resolver silent behind a working tunnel

- **WHEN** `nyc-dns` times out, a disco ping to `nyc-router` succeeds, and an ICMP
  echo to `10.20.0.53` fails
- **THEN** the layer is `lan`

### Requirement: Tailscale resolver failures

A failing `dns:` check on a target whose `addr` is `100.100.100.100` or
`fd7a:115c:a1e0::53` SHALL be classified `service`, and SHALL NOT trigger a disco ping
or an ICMP echo. Other check kinds on that address SHALL be classified as before.

#### Scenario: MagicDNS answer fails

- **WHEN** a `dns:` check on `100.100.100.100` fails with `SERVFAIL` or a timeout
- **THEN** the layer is `service` and neither a disco ping nor an ICMP probe is sent
