# Delta for failure-classification

## ADDED Requirements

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
