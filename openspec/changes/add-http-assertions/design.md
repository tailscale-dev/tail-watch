# Design

## Context

`parseCheck` reads `http:<url>|<text>` with `strings.Cut(rest, "|")`: the URL is
everything before the first `|` and the body text is everything after it, including
further `|` characters. So `http:https://h/|302` means "the body contains `302`" and
`http:https://h/|a|b` means "the body contains `a|b`". The check string is also the
check's identity: it is the alerter's per-check key, the `check` metric label, the
debug log's `check` field, the incident's and payload's `check`, the `--once` line, the
probe result and the monitor view. The UI's check rows convert to and from it
(`checkToString`, `checkFromString`).

`insecure_tls` is the one existing per-target option that changes how `http:` checks
run.

## Goals / Non-Goals

**Goals:**

- Assert an expected status set (single codes, lists, classes) per check.
- Send `HEAD` per check.
- Send non-secret request headers, without their values reaching logs or metrics.
- Keep every existing check string's meaning, identity and default behavior.

**Non-Goals:** see the proposal.

## Decisions

### D1. Status and method are options before the URL

Syntax: `http:[status=<set>] [method=GET|HEAD] <url>[|<text>]`. Options are
`key=value` tokens separated by spaces, each key at most once, in any order, followed
by the URL and the optional `|<text>`.

A suffix cannot work. Everything after the first `|` is already body text, so
`|302`, `|HEAD` or `|status=401` already means something. A space after the URL cannot
work either: Go's `url.Parse` accepts a space in the path, so `http:http://h/a b` is a
valid check today. The only free space is before the URL. Every string that loads today
has a remainder that starts with `http://` or `https://` (case-insensitive), because
`url.Parse` needs a scheme and `//` authority for a non-empty host. A remainder that
starts that way takes the existing parse unchanged. Any other remainder is the options
form; today all of them fail with `invalid HTTP URL`, which the compatibility test
checks.

`status=` and `method=` are named, not bare (`http:401 https://...`), so the string
reads on its own in an alert and a later option can be added.

Order is free when written by hand. `String()` stays the string as written, as today,
so no stored state, metric label or golden moves. Two spellings of one check
(`status=401 method=HEAD` and `method=HEAD status=401`) are different checks that both
run; that matches how `HTTPS://` and `https://` already behave, and it is harmless. The
UI writes the canonical order: `status`, then `method`.

### D2. Status set

`status=` is a comma-separated list, no spaces, of three-digit codes from 200 to 599
and classes `2xx`, `3xx`, `4xx`, `5xx` (lowercase `x`). A duplicate entry, an empty
entry, a code outside 200 to 599, or any other text fails to load.

1xx is excluded: Go's client consumes informational responses itself, so a 1xx
expectation could never pass.

- With no `status=`, 200 to 399 passes, exactly as today, and a mismatch fails with
  `HTTP status <code>`, byte for byte as today.
- With `status=`, the set replaces the default entirely: `status=401` fails on `200`.
  A mismatch fails with `HTTP status <code>, want <set>`, the set as written.
- Redirects are never followed, as today (`CheckRedirect` returns
  `http.ErrUseLastResponse`). A `302` therefore passes the default and any set listing
  `302` or `3xx`, and fails a set such as `status=200` with
  `HTTP status 302, want 200`.

The status error stays an `*httpStatusError`, so `classifyErr` returns `errHTTP` and a
wrong status is a `service`-layer failure when the path is up, as today. `classify.go`
does not change.

### D3. HEAD

`method=` is `GET` (the default) or `HEAD`, uppercase only, because HTTP methods are
case-sensitive. `HEAD` never reads the body. `method=HEAD` with `|<text>` fails to load
with an error naming the target and the check: the body text could never match. The
check lives in the HTTP options parser, so YAML, `targets.json`, the create and replace
API and `POST /api/v1/probe` all reject it through the one path
(`dynamicTarget.raw()` to `resolveTarget` to `parseCheck`).

### D4. Headers are a target field, `http_headers`

Headers go in a per-target map, not in the check string:

```yaml
- name: admin
  addr: 10.20.0.50
  http_headers:
    Host: admin.internal
    Accept: text/html
  checks: ["http:status=302 https://10.20.0.50/"]
```

The brief says header values are never logged. The check string is logged (debug
result line), exported (`check` metric label), persisted (`notification-state.json`)
and sent (every payload's `check`). A header in the check string would put its value in
all of those. A target field keeps values to the YAML, `targets.json`, and the API's
monitor view and edit form, which is where every other non-secret target setting
lives. It follows `insecure_tls`, the existing per-target `http:` option, and reads as
a YAML map rather than an escaping mini-language.

The cost is scope: headers apply to every `http:` check on the target. A target that
needs different headers per URL is split into two targets, which the docs already
recommend for checking a different host. It also adds a `Target` field, so every
`Target` literal gains `HTTPHeaders: nil` for `exhaustruct`.

Rules:

- Names are validated with `httpguts.ValidHeaderFieldName` and canonicalized with
  `http.CanonicalHeaderKey`. Values are validated with `httpguts.ValidHeaderFieldValue`
  and must not be empty. Two names that canonicalize alike are a duplicate.
- Rejected as credentials: any name whose lowercase form contains `auth`, `cookie`,
  `token`, `secret`, `passw`, `key`, `session` or `credential`. This covers
  `Authorization`, `Proxy-Authorization`, `Cookie`, `X-Api-Key`, `X-Auth-Token` and
  similar. It errs toward rejecting; a false rejection is a rename away, a leaked
  credential is not. tail-watch has no secret source for check headers: secrets stay in
  sink `*_env`, `*_file` and `*_setec` keys.
- Rejected as framing or hop-by-hop: `Content-Length`, `Transfer-Encoding`,
  `Connection`, `Keep-Alive`, `Proxy-Connection`, `TE`, `Trailer`, `Upgrade`, `Expect`.
- `Accept-Encoding` is rejected too: once a request sets it, Go's Transport stops
  decompressing gzip, and a body-text check would compare against compressed bytes.
- `Host` is allowed and sets `req.Host` (Go ignores `Header["Host"]`). It changes only
  the Host header: the connection still goes to the URL host, which must still be the
  target's `addr`, and TLS still verifies the URL host. That serves a virtual host on a
  shared proxy without weakening "the URL addresses the target".
- A `Host` value must also pass `httpguts.ValidHostHeader`: Go rewrites an invalid
  Host when it writes the request, so the check would reach another virtual host.
- A server can echo a request header into its body, and the `body missing` error
  carries a 300-byte excerpt that is logged, returned by the probe and sent in event
  payloads. When the target has `http_headers`, that error carries no excerpt:
  `body missing "<text>" (excerpt withheld: target sends http_headers)`. A target
  without headers keeps the excerpt. Substring redaction (`[header]` in place of each
  value) was tried first and cannot be made leak-proof: four review rounds found nested
  values, overlapping values, a value cut at the 1 MiB read limit, and memory growth, and
  each fix made the matcher more complex. Withholding is correct by construction.
- Other errors can quote the response too: Go's client parses `Location` before
  `CheckRedirect` and quotes it when it does not parse, and malformed status and header
  lines are quoted the same way, and so is a malformed chunked trailer when the body is
  read. On a target with `http_headers`, an error from `client.Do` or from reading the
  body after the request headers were written (`httptrace` `WroteHeaders`) reads
  `response error withheld: target sends http_headers` and wraps the original, so
  timeout and layer classification still see it. An earlier error (dial, TLS) cannot
  carry an echoed value and is kept.
- A value with leading or trailing spaces or tabs is rejected rather than trimmed: Go's
  header writer trims it, so `" [redacted] "` would send the placeholder and `"   "` an
  empty value. A `Host` value must parse as `host[:port]` with a port from 1 to 65535,
  and a trailing `:` with no port is rejected;
  `httpguts.ValidHostHeader` alone checks only bytes.
- A target with `http_headers` and no `http:` check fails to load, so a setting is
  never silently ignored.
- Error messages name the target and the header name, never the value.
- Values are not secret, so the monitor view returns them to editors and the UI edits
  them, like `site` or `insecure_tls`. They are not sink secrets, so the CONTEXT.md rule on sink
  secrets does not apply.
- The denylist is a guard, not a guarantee: a credential in a header whose name it
  misses (`X-Signature`, `X-Goog-Iap-Jwt-Assertion`) is accepted. As defense in depth,
  `GET /api/v1/targets` returns header names with the value `[redacted]` to a caller
  that is not an `editor` when `collector.authorization` is set. Only an editor can open
  the edit form, so a viewer loses nothing it can use. `handleList` asks
  `m.authorize(r, roleEditor)`, the same hook every other route uses, and redacts the
  views it is about to write; `viewOf` and the stored definitions are unchanged. With
  authorization off every caller is effectively an editor, so values are returned, as
  for every other field.
- That is a second `WhoIs` after `guardRead`'s. If it fails for an editor, the editor
  gets `[redacted]`, and saving the edit form would store the placeholder. So the value
  `[redacted]` is refused (422 in the API, a load error in YAML). Passing the resolved
  role from `guardRead` through the request context would avoid the second lookup, but
  it changes the guard plumbing for one field; the refusal also covers a stale list.

The internal form is a slice of name and value pairs sorted by canonical name, so a
copied `Target` does not share a map and the API output is stable. YAML and JSON use a
map.

### D5. UI

The HTTP row gains "Expected status" (text, blank means the default 200 to 399) and
"Method" (`GET` or `HEAD`). `checkToString` writes `status=<set>` and then
`method=HEAD`, each followed by a space, before the URL when set; `GET` writes nothing. `checkFromString` reads a
typed HTTP row only from the canonical order with single spaces and only `method=HEAD`;
any other options string (`method=GET`, reversed order, unknown options) becomes a
Custom row sent unchanged, which the existing rule already provides. Every existing
string still converts to the same typed row. A `HEAD` row with body text is sent as
typed, and the server's error is shown on that row.

The form gains an "HTTP headers" textarea, one `Name: value` per line, sent as the
`http_headers` object; a blank field sends none. Lines split at the first `:` and are
trimmed; a non-blank line without `:` is shown as an error on the field without a
request. Server errors with field `http_headers` show on the field. The parse and
format functions sit in a pure block tested under bun, like the check conversion.

### D6. Live fixture

The `nc` fixture in `fx-http` cannot see request headers. The `fx-tls` nginx fixture
(started only by `scripts/live-stack.sh`, never by the live tests) gains locations on
8443: `/admin` answers `302`, `/private` answers `401`, and `/needs-header` answers
`403` unless `X-Tail-Watch-Probe: demo` is present. `testdata/live-stack-demo.yaml`
gains a target that uses them.

## Risks / Trade-offs

- [Two spellings of one check both run] → Harmless and consistent with today; the UI
  writes one canonical order.
- [`key` in the denylist rejects a harmless name such as `X-Monkey`] → Accepted;
  stated in the docs. Tightening the denylist later is not a breaking change, loosening
  is.
- [A sibling change edits the `checks.go` switch and `app.js` check conversion] → The
  new code lives in `checks_http.go`; `checks.go` changes only the `http:` branch.
- [Target-level headers cannot differ per URL] → Split the target.

## CONTEXT.md boundaries

No boundary is crossed. No credential is needed (secret-like headers are rejected), no
new dependency is added, nothing is acted on, and the check stays up or down. No
existing spec is contradicted: the default status range and redirect behavior are
unchanged.

## Open questions for the owner

- Headers are per target (D4), not per check, to keep values out of check strings,
  logs and metrics. If per-check headers are wanted later, they would need a named
  header set referenced from the check string.
- The credential denylist is a substring rule and errs toward rejecting (D4).
