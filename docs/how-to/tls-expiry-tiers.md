# Warn before a certificate pages

A `tls:` check fails when the leaf certificate expires within its window. Give
one target two `tls:` checks on the same port, with different windows and
severities, and a renewal that stalls first posts a warning and later pages.

## Add the two tiers

```yaml
targets:
  - name: web
    addr: web.tailnet.ts.net
    severity: page
    checks:
      - tls:443|14d|warn
      - tls:443|3d|page
```

`tls:443|14d|warn` fails once the leaf has less than 14 days left, and its
`target.down` is `warn`. `tls:443|3d|page` fails inside 3 days and pages. The
check's own severity takes precedence over the target's `severity` and its
`route`, but only for that expiry failure. Check the file with
`tail-watch check-config`.

In the monitor UI, add two **TLS certificate** rows and fill in **expiry
window** and **severity** on each.

## What each sink sees

At 14 days, `web` goes `DOWN` with a `warn` incident. A sink with
`min_severity: warn` or lower gets it; a sink with `min_severity: page` does
not.

At 3 days, the page check fails while `web` is already `DOWN`, so the incident
escalates:

1. A `target.recovered` with `"reason": "escalated"` closes the `warn`
   incident. Slack and Teams show it as `ESCALATED`. It goes only to the sinks
   that got the `warn` down.
2. A `target.down` with severity `page` opens a new incident and reaches every
   sink whose routing passes a page, including the `min_severity: page` ones.
   Its `since` is still when `web` first went `DOWN`.

When the certificate is renewed, both checks pass and one `target.recovered`
closes the page incident. An incident does not drop back to `warn` while the
target stays `DOWN`.

## When the server is unreachable

A closed port, a timeout, a certificate that does not verify, or one that has
already expired fails both tiers the same way. Those failures take the
target's `severity` (here `page`), not the tier's, so `web` opens one `page`
incident whichever tier trips first.

If `web` already has a `warn` incident when the port closes, the next failure
escalates it to `page` as above, even with only the `warn` tier configured.

When `web` has a `parent`, an outage of that parent does not escalate it: a
timeout while the parent is `DOWN` belongs to the parent's incident. With the
parent up, a timeout escalates only once it outlasts the parent's own
threshold, the same grace a target that is not yet `DOWN` gets.

One case still sends three notifications: a new monitor whose certificate
already has less than 3 days left. Both tiers fail on expiry, each needs
`fail_threshold` failures, and the `warn` tier can count to its threshold a
moment before the page tier, which then escalates.

See the [checks reference](../reference/checks.md#tlsport) and the
[payload reference](../reference/payload.md) for the exact rules.
