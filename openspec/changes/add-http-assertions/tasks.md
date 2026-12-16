# Tasks

## 1. HTTP check options

- [x] 1.1 Move the HTTP check (`httpCheck`, its errors, `Run`) into a new `cmd/tail-watch/checks_http.go` and add `parseHTTPCheck`; `checks.go` keeps only a one-line `http:` branch
- [x] 1.2 Legacy parse: a remainder starting with `http://` or `https://` (ignoring case) parses exactly as today in `checks_http.go`
- [x] 1.3 Options parse: `status=` and `method=` tokens before the URL, each at most once, any order, unknown keys rejected, in `checks_http.go`
- [x] 1.4 Compatibility table in `checks_http_test.go`: existing strings (including `|302`, `|HEAD`, `|a|b`, `|status=401`, upper-case scheme, IPv6, space in path) keep URL, text and `String()`; every new form errors under the legacy parser
- [x] 1.5 Option parse table in `checks_http_test.go`: valid forms, unknown and repeated options, missing URL

## 2. Expected status

- [x] 2.1 Status set parse (codes 200 to 599, classes `2xx` to `5xx`, no empty or duplicate entry) and match in `checks_http.go`
- [x] 2.2 Mismatch error `HTTP status <code>, want <set>`; the default error stays `HTTP status <code>`; both stay `*httpStatusError`
- [x] 2.3 `httptest` runs in `checks_http_test.go`: `401` expected, `302` expected and not followed, `200` against `status=302`, class and list, default unchanged
- [x] 2.4 `classify_test.go`: a status-set mismatch classifies as `errHTTP` and `service`, like the default mismatch

## 3. HEAD

- [x] 3.1 `method=GET|HEAD`; `HEAD` reads no body; `HEAD` with body text rejected in `checks_http.go`
- [x] 3.2 Tests in `checks_http_test.go`: the server sees `HEAD`; `method=head` and `HEAD` with text rejected

## 4. Request headers

- [x] 4.1 `http_headers` on `rawTarget` (`config.go`) and `Target.HTTPHeaders` (sorted name and value pairs); validation (names, values, duplicates, credential and framing denylist, no `http:` check) with errors naming the target and header, never the value
- [x] 4.2 `httpCheck.Run` sends `t.HTTPHeaders`; `Host` sets `req.Host`
- [x] 4.3 `exhaustruct`: add `HTTPHeaders: nil` to every `Target` literal (`classify.go`, `learn.go`, `incidents.go`, tests); deep-copy in `copyTarget`
- [x] 4.4 Tests in `config_test.go` and `checks_http_test.go`: each rejection rule, the value absent from every error, headers reach the server, `Host` override, headers absent from `Result.Check`
- [x] 4.5 Redact configured header values in the `body missing` excerpt before truncation in `checks_http.go` (superseded by 4.12)
- [x] 4.6 Require a valid host for a `Host` header (`httpguts.ValidHostHeader`) in `checks_http.go`; Host case in `TestHTTPHeaderRejections`
- [x] 4.7 Test a header value that straddles the 300-byte excerpt boundary in `checks_http_test.go` (superseded by 4.12)
- [x] 4.8 `docs/reference/checks.md`: the credential denylist is a guard, not a guarantee; viewers see redacted values
- [x] 4.9 Redact the union of all header-value matches in `bodyExcerpt` (superseded by 4.12)
- [x] 4.10 Reject `Accept-Encoding` (it turns off Go's gzip decompression); row in `TestHTTPHeaderRejections`; `docs/reference/checks.md`
- [x] 4.11 Test the case-insensitive legacy prefix (`HTTP://`, `HtTpS://`) in `checks_http_test.go`
- [x] 4.12 Withhold the body excerpt for a target with `http_headers` and delete the substring redaction; tests for a header target (no body bytes) and a header-less target (300-byte excerpt kept)
- [x] 4.13 On a target with `http_headers`, withhold an error raised after the request headers were written (`httptrace`), keeping the wrapped cause for classification; malformed-`Location` and timeout tests
- [x] 4.14 Reject header values with surrounding whitespace and `Host` values that do not parse as `host[:port]`; test the `3xx`, `4xx` and `5xx` status classes
- [x] 4.15 Withhold body-read errors on header targets too (malformed chunked trailer test); reject a `Host` with an empty port; trailing-space and tab rejection rows

## 5. Monitor API

- [x] 5.1 `http_headers` on `dynamicTarget` (`dynamic.go`) and `monitorView` (`monitor_api.go`), mapped both ways
- [x] 5.2 Tests in `monitor_api_test.go`: create and list round trip, 422 on `http_headers` without the value, probe runs status, method and headers
- [x] 5.3 Redact `http_headers` values to `[redacted]` for a non-editor caller when authorization is on, in `handleList` (`monitor_api.go`); test that a viewer sees names but not values and an editor sees both
- [x] 5.4 Refuse the header value `[redacted]` in `httpHeaderProblem` (`checks_http.go`), so an editor who received a redacted list cannot save the placeholder; a caller with no role gets 403 from the list

## 6. Monitor UI

- [x] 6.1 HTTP row expected-status input and method select; `checkToString` and `checkFromString` canonical options in `ui/app.js`
- [x] 6.2 `ui_checks_test.go`: every new form round trips to a typed row; old forms unchanged; non-canonical forms become Custom rows
- [x] 6.3 HTTP headers textarea in `ui/index.html`; `headersToText` and `headersFromText` in a pure block of `ui/app.js`; field error display
- [x] 6.4 `ui_checks_test.go` (or a new pure-block test): header text parse and format, malformed line
- [x] 6.5 Playwright in `ui_browser_test.go`: build a row with status and HEAD and see the sent string; edit round trip; headers round trip; HEAD with text error on its row; malformed header line
- [x] 6.6 `headersFromText` tracks names in a `Set` and builds the result with `Object.fromEntries` in `ui/app.js`; `Constructor`/`__proto__` case in `TestUIHTTPHeadersText`
- [x] 6.7 Expected-status placeholder is a valid example (`2xx,302`), not the range-looking `200-399`

## 7. Docs and live stack

- [x] 7.1 `docs/reference/checks.md`: options, status set, HEAD, redirect behavior, `http_headers` and its restrictions
- [x] 7.2 `docs/reference/config.md`: `http_headers` row and example
- [x] 7.3 `CHANGELOG.md` Unreleased Added entry
- [x] 7.4 Root `README.md` checks bullet: name expected status for `http`
- [x] 7.5 `scripts/live-stack.sh` nginx fixture: `/admin` 302, `/private` 401, `/needs-header` 403 without `X-Tail-Watch-Probe: demo`; `testdata/live-stack-demo.yaml` target using them

## 8. Validation

- [x] 8.1 `go build ./...`, `go vet ./...`, `go test ./...` (`mise run check`)
- [x] 8.2 golangci-lint (`mise run lint`)
- [x] 8.3 `govulncheck ./...` (`mise run vulncheck`)
- [x] 8.4 markdownlint-cli2 0.24.2 on docs, examples and root Markdown
- [x] 8.5 `openspec validate add-http-assertions --strict` and `openspec validate --specs --strict`
