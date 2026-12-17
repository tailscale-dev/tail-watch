# Proposal

## Why

An `http:` check passes only on a 2xx or 3xx status after a `GET`. Internal admin UIs
often answer `401` to an anonymous request, or `302` to a login page, by design. Today
the `401` reads as `DOWN`, so the operator either gets a false page or leaves the UI
unmonitored, and the `302` passes even when it should not, because any 3xx counts as
up. Some services need a non-secret request header before they answer at all (a `Host`
on a shared reverse proxy, an `Accept`), and some health endpoints are cheap only for
`HEAD`.

## What Changes

- An `http:` check takes options before its URL:
  `http:[status=<set>] [method=GET|HEAD] <url>[|<text>]`, for example
  `http:status=401 https://admin.lab/` or `http:status=2xx,302 method=HEAD https://admin.lab/`.
  Every check string valid today starts its remainder with `http://` or `https://` and
  parses exactly as before, including body text that contains `|`.
- `status=` takes a comma list of codes (200 to 599) and classes (`2xx` to `5xx`). With
  it, the check passes only on a listed status; without it, 200 to 399 passes as today.
  Redirects are still never followed.
- `method=HEAD` sends `HEAD`. A `HEAD` check with body text fails to load.
- A target's new `http_headers` map adds non-secret request headers to every `http:`
  check on that target. Credential-like names (`Authorization`, `Proxy-Authorization`,
  `Cookie` and any name containing `auth`, `cookie`, `token`, `secret`, `passw`, `key`,
  `session` or `credential`) and framing headers are rejected at load. Header values
  never appear in a check string, a log line, an error, a metric or a payload.
- The monitor API and `targets.json` carry `http_headers`; the monitor UI's HTTP row
  gains expected-status and method fields, and the form gains an HTTP headers field.
- The check stays up or down: no response-time thresholds and no per-status metrics.

Delivers the ROADMAP.md Near-Term item "Richer `http:` check assertions: support
expected HTTP status codes (for example `302` or `401` on internal admin UIs), `HEAD`
requests, and non-secret request headers while staying up/down only".

### Non-goals

- Secret request headers (bearer tokens, cookies, API keys), and any `*_env`,
  `*_file` or `*_setec` source for check headers.
- Following redirects, or asserting on a redirect's `Location`.
- Methods other than `GET` and `HEAD`, and request bodies.
- Response-time thresholds and latency baselines (the `target.degraded` ROADMAP item).
- Response header or JSON body assertions.
- A new check kind: `knownCheckKinds()` is unchanged.
- Interactive layered diagnostics (separate ROADMAP item).

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `reachability-checks`: the HTTP check's status set, method and request headers.
- `collector-config`: the `http:` check syntax and the target's `http_headers` key.
- `monitor-management`: `targets.json` and the API carry `http_headers`.
- `monitor-ui`: HTTP row status and method fields, the HTTP headers field.

## Impact

- **Code:** a new `cmd/tail-watch/checks_http.go` (options parse, status set, header
  validation, the HTTP check), a one-line `http:` branch in `checks.go`, `config.go`
  (`http_headers`), `dynamic.go` and `monitor_api.go` (the field), and `ui/app.js`,
  `ui/index.html` (row fields, headers field). Classification logic in `classify.go`
  is unchanged (it only gains `HTTPHeaders: nil` in two `Target` literals): a wrong
  status is still an `*httpStatusError` and a `service`-layer failure.
- **Tests:** a compatibility table proving every existing form parses as before, option
  and header tables, `httptest` runs for status sets, `HEAD` and headers, config and API
  tests, `ui_checks_test.go` round trips, and Playwright tests.
- **Docs:** `docs/reference/checks.md`, `docs/reference/config.md`, `CHANGELOG.md`.
- **Live stack:** the `fx-tls` nginx fixture written by `scripts/live-stack.sh` gains
  locations that answer `302`, `401`, and `403` unless a header is present;
  `testdata/live-stack-demo.yaml` gains a target that uses them. The live tests do not
  start `fx-tls`.
- **Root README.md:** the "Six checks" bullet's `http` parenthetical changes from "with
  optional body match" to name expected status codes too. No check kind, sink type,
  failure layer or alert state is added.
- **Dependencies:** none. `golang.org/x/net` is already a direct dependency; its
  `http/httpguts` package validates header names and values.
