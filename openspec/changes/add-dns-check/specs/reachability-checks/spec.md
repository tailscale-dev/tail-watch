# Delta for reachability-checks

## ADDED Requirements

### Requirement: DNS check

A `dns:<name>[|<type>[|<expect>]]` check SHALL send one DNS query for `<name>` with
record type `<type>` (`A` when unset) and recursion desired to the target's `addr` on
port 53 over UDP through the collector's network path. When the UDP response is
truncated, it SHALL repeat the query over TCP and use that answer. It SHALL ignore a
response whose ID or question does not match the query.

#### Scenario: Resolver answers over UDP

- **WHEN** a target with `addr: 10.20.0.53` lists `dns:nas.corp.example` and the
  resolver answers `NOERROR` with an `A` record
- **THEN** the check passes and records the time to the answer as its latency

#### Scenario: Truncated answer is retried over TCP

- **WHEN** the UDP response has the TC bit set and the TCP response has an `A` record
- **THEN** the check passes using the TCP response

#### Scenario: Mismatched response is ignored

- **WHEN** a UDP response with another query ID arrives before the matching response
- **THEN** the check uses the matching response

### Requirement: DNS check answers

A `dns:` check SHALL pass only when the response code is `NOERROR`, the answer section
holds at least one record of the queried type, and, when `<expect>` is set, one of those
records equals `<expect>` as an IP address. Records of the type SHALL count wherever
they sit in the answer section, so an answer reached through a CNAME passes.

#### Scenario: Expected address among several

- **WHEN** `dns:nas.corp.example|A|10.20.0.50` is answered with `A` records
  `10.20.0.49` and `10.20.0.50`
- **THEN** the check passes

#### Scenario: Answer through a CNAME

- **WHEN** `dns:www.corp.example|AAAA` is answered with a CNAME to `web.corp.example`
  and an `AAAA` record for `web.corp.example`
- **THEN** the check passes

### Requirement: DNS check failures

A `dns:` check SHALL fail when no matching response arrives before the timeout, when
the query is refused, when the response code is not `NOERROR`, when the answer has no
record of the type, when no record equals `<expect>`, or when the response cannot be
parsed. Each answer failure SHALL name the query name and type, and a response code
SHALL be named as `NXDOMAIN`, `SERVFAIL`, `REFUSED`, `FORMERR` or `NOTIMP`, or as
`RCODE <n>` for any other code.

#### Scenario: Name does not exist

- **WHEN** the resolver answers `dns:nas.corp.example` with `NXDOMAIN`
- **THEN** the check fails with an error containing `NXDOMAIN` and `nas.corp.example`

#### Scenario: Resolver cannot reach its upstream

- **WHEN** the resolver answers `SERVFAIL`
- **THEN** the check fails with an error containing `SERVFAIL`

#### Scenario: Empty answer

- **WHEN** `dns:nas.corp.example|AAAA` is answered `NOERROR` with only `A` records
- **THEN** the check fails with an error saying there is no `AAAA` record for
  `nas.corp.example`

#### Scenario: Wrong answer

- **WHEN** `dns:nas.corp.example|A|10.20.0.50` is answered with only `10.20.0.9`
- **THEN** the check fails with an error naming `10.20.0.9` and the wanted
  `10.20.0.50`

#### Scenario: No answer

- **WHEN** the resolver does not answer before the timeout
- **THEN** the check fails with a timeout error

#### Scenario: Error response without a question section fails with its rcode

- **WHEN** the resolver answers with the query's ID, no question section, and
  `REFUSED` or `FORMERR`
- **THEN** the check fails at once with an error naming that response code, not a
  timeout
- **AND** a response with the query's ID, no question section and `NOERROR` is
  ignored

### Requirement: DNS check through tailscaled

A `dns:` check on a target whose `addr` is Tailscale's resolver address
(`100.100.100.100` or `fd7a:115c:a1e0::53`) SHALL send the same query to that address
through the host route, so tailscaled's own resolver answers it. It SHALL NOT need
LocalAPI write access.

#### Scenario: MagicDNS name

- **WHEN** a target with `addr: 100.100.100.100` lists
  `dns:build-1.tailnet.ts.net|A|100.64.0.8` and `build-1` is in the netmap with that
  address
- **THEN** the check passes

#### Scenario: Peer missing from the netmap

- **WHEN** the same check runs after `build-1` leaves the netmap and tailscaled
  answers `SERVFAIL`
- **THEN** the check fails with an error containing `SERVFAIL`
