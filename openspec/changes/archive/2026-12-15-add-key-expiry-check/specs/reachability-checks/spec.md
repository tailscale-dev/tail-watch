# Delta for reachability-checks

## MODIFIED Requirements

### Requirement: Checks follow the declared network path

Every check SHALL use host sockets without binding to a physical interface.
A target's `network` SHALL be `tailnet` (default) or `local`. `tailnet` means
that the operator intends IP checks to use Tailscale; `local` means the host's
ordinary non-Tailscale route, including a directly connected LAN. Local targets
SHALL NOT receive learned tailnet parents or supplemental disco probes, and
SHALL reject `tsping` and `key-expiry` checks. An explicit reachability `parent` is still allowed.
The HTTP URL SHALL address the target's `addr` (allowing an equivalent DNS name);
otherwise it SHALL be a separate target with its own network and dependency.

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

## ADDED Requirements

### Requirement: Node key expiry check

A `key-expiry` check (`key-expiry`, `key-expiry:<window>`, or
`key-expiry:<window>|<severity>`) SHALL resolve the target's `addr` to a tailnet peer
using the live IPN bus view when seeded and otherwise the LocalAPI `Status()` cache,
including `Status.Self`. It SHALL match a peer by Tailscale IP, full MagicDNS name,
short MagicDNS name, or hostname (without allowing a hostname-only peer match in
`presence` to shadow `Status.Self` matching by MagicDNS name), and SHALL NOT match a
peer that only routes `addr` as a subnet. If no peer matches `addr`, the check SHALL fail with
`no peer matches <addr>; key-expiry requires a tailnet peer`. If tailnet status cannot
be read, the check SHALL fail with that status error.

The check SHALL pass when the peer's node key does not expire (zero `KeyExpiry` and
`Expired` false) or when `KeyExpiry` is at least the check's window after the current
time. The window SHALL be `<window>` when given, and 7 times 24 hours otherwise. When
`Expired` is true or `KeyExpiry` is not after the current time, the check SHALL fail
with an error containing `node key expired` and the peer name (plus `KeyExpiry` in
RFC3339 when non-zero). When `KeyExpiry` is after the current time and before
`now + window`, the check SHALL fail with an error containing `node key expires` and
`KeyExpiry` in RFC3339 followed by the peer name.

The result's check name SHALL be the check string as configured, such as `key-expiry`
or `key-expiry:14d|warn`. The `|<severity>` SHALL apply only to an unexpired key inside
the window; an already-expired key, missing peer, or status failure SHALL carry no
check severity.

#### Scenario: Key expiry disabled passes

- **WHEN** the peer matching `addr` has zero `KeyExpiry` and `Expired` false
- **THEN** `key-expiry` passes

#### Scenario: Key valid beyond window passes

- **WHEN** the peer's `KeyExpiry` is 8 days after the current time
- **THEN** `key-expiry` passes

#### Scenario: Key expires inside window fails

- **WHEN** the peer's `KeyExpiry` is 6 days after the current time
- **THEN** `key-expiry` fails with an error containing `node key expires` and that
  `KeyExpiry` in RFC3339

#### Scenario: Key-expiry window in hours is inclusive

- **WHEN** the peer's `KeyExpiry` is exactly 240 hours after the current time
- **THEN** `key-expiry:240h` passes and `key-expiry:241h` fails

#### Scenario: Only an unexpired key inside the window carries check severity

- **WHEN** `key-expiry:14d|warn` fails because the key expires in 10 days, later
  because the key already expired, and later because no peer matches `addr`
- **THEN** only the first failure carries severity `warn`

#### Scenario: Self node resolves over hostname-only peer collision

- **WHEN** `presence` is seeded with a peer whose hostname matches `addr` while
  `Status.Self` matches `addr` by MagicDNS name
- **THEN** `key-expiry` checks `Status.Self` rather than the hostname-only peer

#### Scenario: Missing peer fails with clear message

- **WHEN** `addr` is an unowned Tailscale IP or unknown name matching no peer
- **THEN** `key-expiry` fails with `no peer matches <addr>; key-expiry requires a tailnet peer`

#### Scenario: Self node resolves even when presence is seeded

- **WHEN** `presence` is seeded without `Status.Self` and `addr` matches `Status.Self`
- **THEN** `key-expiry` resolves `Status.Self` from `Status()` and checks its key expiry
