# Send alerts to PagerDuty

Open a PagerDuty alert when a target goes down, and resolve it when the target
recovers. tail-watch posts one [Events API v2](https://developer.pagerduty.com/docs/send-an-event-events-api-v2)
request per event. It does not use a REST API token.

Prerequisites:

- A PagerDuty service where you can add an integration.
- A collector that can reach `events.pagerduty.com`, or
  `events.eu.pagerduty.com` when `region` is `eu`.

## Create an Events API v2 integration

1. Open the service in PagerDuty and add an integration. Choose **Events API
   V2**.
2. Copy the **Integration Key**. That value is the routing key. Store it in an
   environment variable, a file, or a [setec](setec-secrets.md) secret outside
   the config. Never put it in the YAML.

## Add the sink

```yaml
sinks:
  - name: ops-pagerduty
    type: pagerduty
    routing_key_env: PD_ROUTING_KEY
    # region: eu
    status_url: https://monitor-nyc.example.ts.net:9109
    queue: disk
    max_age: 24h
```

- `routing_key_env` names the variable that holds the integration key. Use
  `routing_key_file` for a file, or `routing_key_setec` for a secret on a setec
  server (see [Read secrets from setec](setec-secrets.md)). Set exactly one of
  them.
- `region` is `us` (the default) or `eu`. `us` posts to
  `https://events.pagerduty.com/v2/enqueue`. `eu` posts to
  `https://events.eu.pagerduty.com/v2/enqueue`.
- `events` defaults to `target.down`, `target.recovered`,
  `collector.impaired` and `collector.recovered`. `target.flapping` and
  `collector.started` are config errors. Flapping has no recovery event, so a
  trigger for it would stay open.
- Severity maps as `page` to `critical`, `warn` to `warning`, and `info` to
  `info`.
- `status_url` adds a link to `<status_url>/#<target>` on the trigger.
- `queue: disk` and a long `max_age` keep a recovery able to resolve the alert
  after a restart. The default `max_age` is `1h`. A recovery that expires, or
  a collector that is off for longer than that, leaves the PagerDuty alert
  open until someone resolves it. `queue: disk` needs `collector.state_dir`.
- A PagerDuty sink rejects `url_env`, `url_file`, `url_setec`, `secret_env`,
  `secret_file`, `secret_setec`, `headers_env`, `headers_setec`, `batch`,
  `max_batch`, `group_wait` and `mention_on_page`.
  Each event is its own request, in queue order.

The routing key is added to the body when the request is sent. It is not
stored in the queue or in `notification-state.json`.

## Dedup and shared alerts

The `dedup_key` is `<target>/<check>`. A recovery sends `event_action: resolve`
with that same key, including a recovery with `reason: removed` or
`reason: escalated`. When the key
would be longer than 255 bytes, the check part becomes the first 16 hex
characters of the SHA-256 of the check. If the target name alone is too long
for that, the whole key becomes the SHA-256 of `<target>/<check>` in hex. The
component on the trigger stays the full check string.

An escalation resolves the warn alert and triggers the page as its own alert.
With `tls:443|14d|warn` and `tls:443|3d|page` on one target, PagerDuty sees a
`warning` alert at 14 days, then a resolve of it and a `critical` alert at 3
days. When the same check escalates, for example because the port closed, the
resolve arrives first and the trigger opens a new alert. See
[Warn before a certificate pages](tls-expiry-tiers.md).

Two collectors that watch the same target and check share one PagerDuty alert,
because they send the same `dedup_key`. The first recovery resolves it for
both. Use a different integration key for each collector when that matters.

## When the collector is impaired

A collector whose own tailscaled stays impaired for one minute triggers one
alert, and `collector.recovered` resolves it. The `dedup_key` is
`tail-watch-collector:<collector name>`. An empty name is sent as
`tail-watch`, so that key is `tail-watch-collector:tail-watch`. When
that key would be longer than 255 characters, it is
`tail-watch-collector:` plus the first 16 hex digits of the SHA-256 of
the name. The colon keeps it distinct from a target key, which is
`<target>/<check>` or a hash.
`payload.source` is that name and `payload.component` is `tailscaled`. The
summary names the collector and the error. Details include the tailscaled
state and warnings, when the impairment started, the suppressed target names,
the event id and the collector name. When `status_url` is set, the trigger
links to that URL with any trailing slash removed and with no target
fragment. See [Alert state](../explanation/alert-state.md).

An explicit list such as `events: [target.down, target.recovered]` omits
`collector.impaired` and `collector.recovered`, so the sink hears nothing
while the collector is impaired. See
[the events filter](../reference/config.md#common-keys).

## Try it

`check-config` prints the sink and does not read the key:

```bash
./bin/tail-watch check-config --config /etc/tail-watch/tail-watch.yaml
```

`notify-test` posts a trigger of severity `info` with dedup key
`tail-watch-test/<collector name>`, then a resolve of the same key. PagerDuty
may notify on the trigger before the resolve arrives, so point the integration
at a service with no escalation policy, or run it when the on-call person
expects a brief page:

```bash
./bin/tail-watch notify-test --config /etc/tail-watch/tail-watch.yaml --sink ops-pagerduty
```

A success line ends in `202`. If the resolve is rejected, the line names the
resolve and the dedup key so you can close the alert by hand.
