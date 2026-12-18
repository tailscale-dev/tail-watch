# tail-watch documentation

tail-watch checks whether traffic to your tailnet nodes and the subnets behind them
gets through, and tells you which layer failed. These pages are grouped by what you
need to do.

## Tutorial

- [Set up your first monitor](tutorial/first-monitor.md): from the example Compose
  file to an alert in Slack.
- [Receive your first webhook](tutorial/webhook-receiver.md): a local receiver that
  verifies signatures and ignores duplicates, with no tailnet.

## How-to guides

- [Deploy tail-watch](how-to/deploy.md): release download, systemd, Docker,
  and Compose without a dedicated host.
- [Monitor from outside your network with Fly.io](how-to/deploy-fly.md): a second
  collector on the public internet, joined to the tailnet.
- [Watch the watcher with a second collector](how-to/watch-the-watcher.md): two
  collectors check each other's `/healthz` through Tailscale Services.
- [Write the ACLs](how-to/acls.md): grants for `tag:monitor`.
- [Monitor remote subnets and local LANs](how-to/remote-subnets.md)
- [Watch a Kubernetes ProxyGroup](how-to/kubernetes-proxygroup.md): an opt-in
  sidecar in the operator's proxy pods.
- [Manage monitors in the UI](how-to/monitor-ui.md)
- [Silence a monitor](how-to/silence-a-monitor.md): withhold pages for one
  monitor for up to 24 hours.
- [Expose the UI as a Tailscale Service](how-to/monitor-ui-service.md): an
  HTTPS name on the tailnet, with the listener left on loopback.
- [Give the monitor UI viewer and editor roles](how-to/monitor-ui-roles.md):
  an optional role check taken from the tailnet policy.
- [Route notifications](how-to/notification-routes.md): choose `page` or `warn`
  and which sinks hear a monitor.
- [Warn before a certificate pages](how-to/tls-expiry-tiers.md): a `warn` at 14
  days and a `page` at 3 from two `tls:` checks.
- [Send alerts to Slack](how-to/slack-sink.md)
- [Send alerts to Microsoft Teams](how-to/teams-sink.md): Adaptive Cards via a
  Workflows webhook.
- [Send alerts to PagerDuty](how-to/pagerduty-sink.md): Events API v2 triggers
  that resolve on recovery.
- [Send alerts to a webhook](how-to/webhook-sink.md): signing, batching, retries.
- [Read secrets from setec](how-to/setec-secrets.md): sink URLs, HMAC keys,
  and headers from a setec server on the tailnet.
- [Watch the watcher with a heartbeat](how-to/heartbeat.md)
- [Troubleshoot](how-to/troubleshoot.md)

## Reference

- [Configuration](reference/config.md)
- [Command line](reference/cli.md)
- [Checks](reference/checks.md)
- [Metrics](reference/metrics.md)
- [Event payload](reference/payload.md)

## Explanation

- [Failure layers](explanation/failure-layers.md)
- [Alert state](explanation/alert-state.md)
- [Incidents and queues](explanation/incidents-and-queues.md)
- [Monitor UI risks](explanation/monitor-ui-risks.md)
- [ProxyGroup sidecar](explanation/proxygroup-sidecar.md): why Kubernetes
  misses a broken hop 2, and what the sidecar cannot see.

## Contributing

- [Live notification test](contributing/live-notification-test.md)
- [kind ProxyGroup test](contributing/kind-proxygroup-test.md)
- [VM systemd test](contributing/vm-systemd-test.md)
- [Monitor UI browser tests](contributing/ui-browser-test.md)
- [Development and releases](contributing/releases.md)
