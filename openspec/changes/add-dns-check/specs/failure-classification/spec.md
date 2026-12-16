# Delta for failure-classification

## ADDED Requirements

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
