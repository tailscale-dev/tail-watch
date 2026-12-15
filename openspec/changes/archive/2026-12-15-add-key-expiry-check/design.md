# Design

## Context

`tail-watch` already maintains a live LocalAPI view of tailnet peers (`presence.go`)
and a 30-second cached `Status()` fallback (`statusCache` in `checks.go`), and
already supports per-check `<window>|<severity>` syntax and `DOWN -> DOWN`
incident escalation from `add-tls-expiry-window`.

Node key expiration sits on the same LocalAPI objects (`PeerStatus.KeyExpiry`,
`PeerStatus.Expired`, `tailcfg.Node.KeyExpiry`, `tailcfg.PeerChange.KeyExpiry`), so
it needs no new credentials, endpoints, or Go dependencies.

## Goals / Non-Goals

**Goals:**

- Check tailnet node key expiry cleanly alongside reachability checks using the
  same `<window>` (`1h`–`3650d`, default `7d`) and `|<severity>` (`warn`/`page`)
  semantics as `tls:`.
- Keep peer lookup read-only via LocalAPI (`presence` first when seeded,
  `statusCache` fallback for `Self` or unseeded state).
- Classify failures cleanly (`unrouted` vs `control`) without wasted disco or
  ICMP probes.

**Non-Goals:**

- Tailscale HTTP control-plane API calls (violates "No credentials for discovery").
- Checking a subnet router's key on behalf of a LAN target's IP address.
- Supporting `key-expiry` in `network: local` or `collector.local_only`.

## Decisions

### D1. Check syntax: `key-expiry[:<window>[|<severity>]]`

Unlike `tcp:` and `tls:`, `key-expiry` takes no port. The bare form is
`key-expiry` (default 7 days, `String() == "key-expiry"`). Adding a window uses a
colon (`key-expiry:14d`, `key-expiry:36h`), and adding a severity appends
`|<severity>` (`key-expiry:14d|warn`, `key-expiry:3d|page`).

`probeKey` normalizes `key-expiry` to `key-expiry:<effectiveWindow>`, matching
`tls:` so `key-expiry` and `key-expiry:7d` (or `14d` and `336h`, or two severities
on the same window) are rejected as duplicate probes at config/API validation time.

### D2. Peer lookup and `Self` fallback (`peerkey.go`)

`presence.go` populates `peers` from `Status.Peer` and IPN bus deltas, which does
not include `Status.Self`. When `presence` is seeded:

1. If `addr` parses as a literal IP, look up `presence.ByIP(ip)`.
2. Otherwise look up `presence.byNameWithPrio(addr)`. If `presence` matches only by
   hostname (`namePrioHost`), check `statusCache.get(ctx)` so `Status.Self`
   matching by full or short MagicDNS name takes precedence over another peer's
   hostname.
3. If not found in `presence`, fall back to `statusCache.get(ctx)` so a target
   pointing at the collector's own node (`Status.Self`) still resolves.
4. Never match `PrimaryRoutes` or `AllowedIPs` subnet routes — only peers that
   own the IP in `TailscaleIPs` or match by MagicDNS/hostname.

Literal non-Tailscale IP addresses (e.g., `10.20.0.50`) are rejected at config
load time when paired with `key-expiry`, because no tailnet peer can ever own
them.

If `presence` is unseeded, `statusCache.get(ctx)` runs directly against `Status()`.
If `Status()` returns an error, `key-expiry` fails with that status error (unlike
`tls:`, which still dials a DNS name on status error, because `key-expiry` has no
network probe to fall back to).

### D3. IPN bus updates (`presence.go`)

In `tailscale.com v1.106.4`, `NodeMutationsFromPatch` does not emit `KeyExpiry`
patches; key renewals and expiry changes arrive via full `PeersChanged` node
upserts (`upsertNodeLocked` / `peerFromNode`). `applyPatchLocked` previously
returned early when `ch.Online == nil`; it now handles `ch.Online != nil` and
`ch.KeyExpiry != nil` independently (updating `peer.KeyExpiry = *ch.KeyExpiry` and
clearing `peer.Expired = false`) as a forward-compatible branch if `tailscaled`
ever emits `KeyExpiry` patches.

### D4. Severity & escalation (`severityFor`)

Mirroring `tlsCheck.severityFor(err)`, `keyExpiryCheck.severityFor(err)` returns
`c.severity` only when `err` is `*keyExpiryError` with `expired == false`.
Already-expired keys (`expired == true`), missing peers (`*keyNoPeerError`), and
LocalAPI status failures return `""` so they take the route's or target's severity
and open a single incident without redundant tier escalations.

### D5. Failure classification (`classify.go`)

`key-expiry` does not touch the data plane (`WireGuard` tunnel or LAN), so
`needsTunnel` and `needsICMP` both return `false` for `res.Kind == checkKeyExpiry`.
`decideLayer` returns:

- `layerUnrouted` when `errClass == errNoPeer` (`*keyNoPeerError`), even if a
  subnet router handles that IP, because the address is not a tailnet peer.
- `layerControl` for all other `key-expiry` failures (expiring/expired key or
  LocalAPI status error), because node key validity and status are control-plane
  concerns.

### D6. Monitor UI row (`ui/app.js`)

Add `["key-expiry", "Node key expiry"]` to `CHECK_TYPE_LABELS` with optional
`window` input (`placeholder: "7d"`) and `severity` select (`monitor severity`,
`warn`, `page`). Like `tls`, selecting a severity with an empty window writes `"7d"`
(`key-expiry:7d|warn`). Bare `key-expiry` with empty window and empty severity emits
`"key-expiry"`.

### D7. `CONTEXT.md` boundary verification

- **Not an NMS / up-or-down only:** Binary pass/fail against an expiry window.
- **No changes to tailscaled / control server:** Read-only LocalAPI client only.
- **No credentials for discovery / no secrets:** Uses `presence` / `Status()`.
- **No acting on failures:** Reports only; never modifies or renews node keys.
- **Dependencies:** Zero new Go dependencies.

## Risks / Trade-offs

- **[30s status cache for `Self`]** Because `Status.Self` is read via `statusCache`
  when `presence` does not hold `Self`, a key renewal on the collector node itself
  can take up to `statusCacheTTL` (30s) to clear. Acceptable on a 30s default
  interval and keeps LocalAPI calls bounded.
- **[`Status.Self` vs `presence`]** Other peers update immediately from the IPN bus
  (`PeersChanged` and `PeerChangedPatch`).

## Migration Plan

None. Existing configs without `key-expiry` are unaffected. Rolling back to a binary
without this change rejects configs listing `key-expiry` at load time.

## Open Questions

None.

## Live-Tailnet Verification

Verified on 2026-12-15 against real `tailscaled v1.106.4` nodes via
`scripts/live-stack.sh` (untagged ephemeral nodes, torn down after testing):

- `key-expiry` passed against a fixture peer by Tailscale IP and short name, and
  against `Status.Self` by Tailscale IP and short name.
- `key-expiry:365d` against the untagged fixture peer (`KeyExpiry` 180 days out)
  failed with `node key expires <RFC3339>: <peer>.ts.net`.
- `key-expiry` against an unowned Tailscale IP (`100.64.254.254`) and an unknown
  DNS name failed with `no peer matches ...; key-expiry requires a tailnet peer`.
- `tail-watch check-config` rejected `key-expiry` on literal non-Tailscale IP
  `10.10.53.1` at load time.
- Note: tagged nodes have key expiry disabled, so an expiring-key window requires
  either an untagged node (exercised above with `365d`) or unit tests.
