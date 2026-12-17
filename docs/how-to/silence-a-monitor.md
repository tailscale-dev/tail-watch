# Silence a monitor

A silence withholds notifications for one monitor while you maintain it. The
monitor keeps being checked, and its row keeps showing the real state. A
silence does not close an open incident, and it does not stop a recovery for
a page that was already sent.

The UI must be on (`collector.ui` or `--ui`) and `collector.state_dir` must
be set. Silences are stored in `silences.json` in that directory, on this
collector only. Another collector watching the same monitor still pages. To
hold a monitor quiet on every collector, use Alertmanager, or silence it on
each one.

## Silence from the UI

Prerequisites: you can open the monitor list. With
[roles](monitor-ui-roles.md) on, you need `editor`. A viewer sees the note
and neither button.

Steps:

1. Open `http://127.0.0.1:9109/ui/`.
2. On the monitor's row, click **Silence**. Config-file rows and UI rows both
   have the button. **Edit** and **Delete** stay limited to UI rows.
3. Choose a duration: 1h, 2h, 4h, 8h or 24h. The default is 2h.
4. Enter a reason. It is required, at most 200 characters, and is shown to
   every viewer. Do not put a secret in it.
5. Click **Save**.

The row shows `Silenced until <time> by <who>: <reason>` under the name. The
time is local, and it includes the date when the silence ends on another day.
`<who>` is the login tailscaled reports, the node name for a tagged node, or
`unknown` when the caller could not be identified. The state badge does not
change.

To extend the window, silence the monitor again. The new silence replaces the
old one. To end it early, click **End silence**. That needs no confirmation.

Deleting a UI monitor ends its silence. Editing the monitor keeps it.

## Silence from the API

`POST /api/v1/silences` creates or replaces the silence.
`GET /api/v1/silences` lists the active ones.
`DELETE /api/v1/silences/{name}` ends one. The UI must be on, or each call is
404. With [roles](monitor-ui-roles.md) on, `GET` needs `viewer` and `POST` and
`DELETE` need `editor`.

Send JSON. Give `target`, `reason`, and exactly one of `duration` (a Go
duration, such as `2h` or `90m`) and `ends_at` (RFC 3339). The end must be
after now and at most 24 hours ahead. There is one silence per target. A
later `POST` for the same target replaces it and answers 200. The first one
answers 201.

```bash
curl -sS -X POST http://127.0.0.1:9109/api/v1/silences \
  -H 'Content-Type: application/json' \
  -d '{"target":"nyc-router","reason":"kernel upgrade","duration":"2h"}'
```

```bash
curl -sS http://127.0.0.1:9109/api/v1/silences
```

```bash
curl -sS -X DELETE http://127.0.0.1:9109/api/v1/silences/nyc-router \
  -H 'Content-Type: application/json'
```

The stored silence has `target`, `reason`, `created_by`, `created_at` and
`ends_at`. `created_by` comes from tailscaled, not from the request. A field
error is 422 with one `field: message` per field. The other status codes are
in [HTTP endpoints](../reference/cli.md#http-endpoints).

## What is sent when a silence ends

While the silence holds, a down, an escalation and flapping are not sent. The
monitor's state is unchanged. A recovery for a page sent before the silence
still goes out. A down and a recovery that both happen during the silence
send nothing.

When the silence ends, by time or by **End silence**, a monitor that is still
`DOWN` and has no open incident gets one `target.down`. `time` is when the
silence ended. `since` stays the original down time. The page is not marked
late, even when the silence was longer than the sink's `max_age`. A monitor
that was already paged, and is still down at the same severity, is not paged
again. A monitor that is still flapping gets one `target.flapping` instead of
a down, and pages later only if it settles `DOWN`. `UP` and `SUPPRESSED` send
nothing.

`DELETE` sends that page within one reconcile tick, about a second, when the
monitor is still down.

## Restart

A silence that has not ended is still active after a restart. An outage that
started during the silence is not restored as an open incident. If the
silence ended while tail-watch was stopped and the monitor is still failing,
it pages as a new outage after `fail_threshold` failures.

## A parent and the monitors behind it

Silence the parent when you take it down. While that parent is down, monitors
that name it as `parent` are `SUPPRESSED` and do not page, so you do not
silence each of them. A silence on a parent that stays up does not hide a
failure of a monitor behind it.

Learned routers are not in the monitor list and cannot be silenced by name.

## When the collector's tailscaled is impaired

A silence covers one monitor. It does not withhold `collector.impaired` or
`collector.recovered`. While the collector is impaired, tailnet monitors are
`SUPPRESSED` (see [Alert state](../explanation/alert-state.md)), so a silence
that ends then sends nothing for them. A monitor that is still failing after
the collector recovers pages as usual, or is withheld if its silence is still
on. A monitor that was already `DOWN` when the impairment started stays
`DOWN`, so the page its silence withheld goes out when the silence ends.
