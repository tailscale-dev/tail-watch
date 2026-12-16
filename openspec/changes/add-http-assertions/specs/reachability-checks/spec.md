## MODIFIED Requirements

### Requirement: HTTP check

An `http:` check SHALL send a GET request, or a HEAD request with `method=HEAD`, and
pass when the response status is in the check's expected set (200 to 399 without
`status=`) and, when a body match text is configured, the first 1 MiB of the body
contains that text. It SHALL NOT follow redirects. It SHALL open a new connection for
every run. It SHALL verify TLS certificates unless the target sets `insecure_tls: true`.

#### Scenario: Redirect counts as up

- **WHEN** the URL answers `302 Found` and the check has no `status=` option
- **THEN** the check passes without requesting the redirect location

#### Scenario: Body text missing

- **WHEN** the response is `200` but the body lacks the configured text
- **THEN** the check fails with an error quoting the wanted text and the first
  300 bytes of the body

#### Scenario: Self-signed device certificate

- **WHEN** the device presents a self-signed certificate and the target sets
  `insecure_tls: true`
- **THEN** the check passes if the status and body match

#### Scenario: Default status failure text unchanged

- **WHEN** a check with no `status=` option receives `500`
- **THEN** the check fails with exactly `HTTP status 500`

## ADDED Requirements

### Requirement: HTTP check options

An `http:` check SHALL accept `status=<set>` and `method=<method>` options before its
URL, as space-separated tokens, each at most once and in any order:
`http:[status=<set>] [method=GET|HEAD] <url>[|<text>]`. A remainder after `http:` that
starts with `http://` or `https://`, ignoring case, SHALL parse exactly as before, with
everything after the first `|` as body text. The check string SHALL stay as written.

#### Scenario: Existing pipe text is still body text

- **WHEN** a target lists `http:https://10.20.0.50/|302` or `http:https://10.20.0.50/|a|b`
- **THEN** the check requires the body to contain `302` or `a|b` and passes on 200 to 399

#### Scenario: Options before the URL

- **WHEN** a target lists `http:status=401 method=HEAD https://10.20.0.50/`
- **THEN** the check sends `HEAD` to `https://10.20.0.50/`, expects `401`, and its check
  string is `http:status=401 method=HEAD https://10.20.0.50/`

#### Scenario: Unknown or repeated option

- **WHEN** a target lists `http:timeout=5s https://10.20.0.50/` or
  `http:status=200 status=302 https://10.20.0.50/`
- **THEN** loading fails with an error naming the target and the check

### Requirement: HTTP expected status

`status=` SHALL be a comma-separated list of codes from 200 to 599 and classes `2xx`,
`3xx`, `4xx` and `5xx`, with no empty or duplicate entry. With `status=` the check SHALL
pass only on a listed status and SHALL fail otherwise with
`HTTP status <code>, want <set>`, the set as written. A wrong status SHALL classify as
an HTTP error, as without `status=`.

#### Scenario: Admin UI answers 401

- **WHEN** a check lists `status=401` and the URL answers `401`
- **THEN** the check passes

#### Scenario: Expected redirect is not followed

- **WHEN** a check lists `status=302` and the URL answers `302 Found`
- **THEN** the check passes without requesting the redirect location

#### Scenario: Expectation replaces the default

- **WHEN** a check lists `status=302` and the URL answers `200`
- **THEN** the check fails with `HTTP status 200, want 302`

#### Scenario: Status class and list

- **WHEN** a check lists `status=2xx,401` and the URL answers `204`, then `401`, then `403`
- **THEN** the first two runs pass and the third fails with `HTTP status 403, want 2xx,401`

#### Scenario: Invalid status set

- **WHEN** a target lists `status=100`, `status=600`, `status=2XX`, `status=200,,302` or
  `status=200,200` on an `http:` check
- **THEN** loading fails with an error naming the target and the check

### Requirement: HTTP HEAD request

`method=` SHALL be `GET` or `HEAD`. A `HEAD` check SHALL NOT read the response body.
A `HEAD` check with body text SHALL fail to load with an error naming the target and
the check.

#### Scenario: HEAD with body text rejected

- **WHEN** a target lists `http:method=HEAD https://10.20.0.50/|ok`
- **THEN** loading fails with an error naming the target and the check

#### Scenario: Lowercase method rejected

- **WHEN** a target lists `http:method=head https://10.20.0.50/`
- **THEN** loading fails with an error naming the target and the check

### Requirement: HTTP request headers

A target's `http_headers` map SHALL add each header to every `http:` check on that
target. A `Host` entry SHALL set the request's Host header only; the connection and the
verified TLS name SHALL still come from the URL. Header values SHALL NOT appear in a
check string, log line, error, metric label or event payload. A body text failure on a
target with `http_headers` SHALL carry no body excerpt.

#### Scenario: Header sent

- **WHEN** a target sets `http_headers: {X-Tail-Watch-Probe: demo}` and lists an
  `http:` check
- **THEN** every request of that check carries `X-Tail-Watch-Probe: demo`

#### Scenario: Host header for a virtual host

- **WHEN** a target with `addr: 10.20.0.50` sets `http_headers: {Host: admin.internal}`
  and lists `http:http://10.20.0.50/`
- **THEN** the request connects to `10.20.0.50` with Host header `admin.internal`

#### Scenario: Excerpt withheld for a target with headers

- **WHEN** a target sets `http_headers: {X-Tail-Watch-Probe: demo}`, the server echoes
  `demo` in its body, and the body text check for `ok` fails
- **THEN** the error is `body missing "ok" (excerpt withheld: target sends http_headers)`
  and contains no body bytes

#### Scenario: Excerpt kept for a target without headers

- **WHEN** a target without `http_headers` fails a body text check
- **THEN** the error still carries the first 300 bytes of the body

#### Scenario: Response error withheld for a target with headers

- **WHEN** a target sets `http_headers` and the server answers with a `Location` that
  echoes a header value and does not parse
- **THEN** the error is `response error withheld: target sends http_headers`; an error
  raised before the request headers were sent, or on a target without headers, is
  reported unchanged

### Requirement: HTTP header restrictions

Loading SHALL reject an `http_headers` entry with an invalid name, an empty or invalid
value, a `Host` value that is not a valid host, a name equal to another ignoring case, a
lowercase name containing `auth`, `cookie`, `token`, `secret`, `passw`, `key`, `session`
or `credential`, or a transport header (see below), and SHALL reject `http_headers` on a
target with no `http:` check.

#### Scenario: Credential header rejected

- **WHEN** a target sets `http_headers: {Authorization: Bearer abc}`
- **THEN** loading fails with an error naming the target and `Authorization` and not
  containing `Bearer abc`

#### Scenario: Malformed Host authority rejected

- **WHEN** a target sets `http_headers: {Host: "admin.internal:notaport"}`
- **THEN** loading fails with an error naming the target and `Host`

#### Scenario: Value with surrounding whitespace rejected

- **WHEN** a target sets `http_headers: {X-Tail-Watch-Probe: " [redacted] "}`
- **THEN** loading fails with an error naming the target and `X-Tail-Watch-Probe`, since
  the client would send the value trimmed

#### Scenario: Invalid Host value rejected

- **WHEN** a target sets `http_headers: {Host: admin internal}`
- **THEN** loading fails with an error naming the target and `Host` and not containing
  `admin internal`

#### Scenario: Headers without an HTTP check

- **WHEN** a target sets `http_headers` and lists only `tcp:443`
- **THEN** loading fails with an error naming the target and `http_headers`

### Requirement: HTTP transport headers rejected

Loading SHALL reject an `http_headers` entry named `Content-Length`, `Transfer-Encoding`,
`Connection`, `Keep-Alive`, `Proxy-Connection`, `TE`, `Trailer`, `Upgrade`, `Expect` or
`Accept-Encoding`, ignoring case. The client sets these, and `Accept-Encoding` would turn
off response decompression, so a body text check would read compressed bytes.

#### Scenario: Accept-Encoding rejected

- **WHEN** a target sets `http_headers: {Accept-Encoding: gzip}`
- **THEN** loading fails with an error naming the target and `Accept-Encoding`
