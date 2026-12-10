# Recover broadcast messages after a disconnect

NOVABASE broadcasts over the existing SSE connection. Each broadcast includes a stable `id` in the message body, and `POST /api/novabase/broadcast/{channel}` returns `{"ok":true,"id":"…"}`. On a channel with history enabled, that same ID appears in history and can be used as a cursor.

## Enable history

Set `history` on the `_nb_channels` record to the number of messages to keep. Set the channel's publish and subscribe rules independently. The history endpoint uses the same subscribe rule and credentials as the live subscription. A channel with `history: 0` only delivers live messages. Turning history off, renaming the channel, or deleting it discards its retained messages.

## Read and resume

| Request | Result |
| --- | --- |
| `GET /api/novabase/broadcast/{channel}/history?limit=50` | Most recent retained messages, oldest first within that window. `hasMore` is false because this is a starting window, not backward pagination. |
| `GET /api/novabase/broadcast/{channel}/history?after=ID&limit=50` | Retained messages strictly after `ID`, oldest first, plus `nextCursor` and `hasMore`. |
| Resume with an unavailable cursor | HTTP 409 with `data.code: "history_gap"`. This includes IDs that aged out, history that was disabled or cleared, and IDs that weren't from this channel. |

`limit` accepts 1 through 500 and defaults to 50. An empty resume page echoes the supplied cursor. A 409 is a signal to rebuild from your app's authoritative data or show that the stream has a gap. Don't silently assume no messages were missed.

1. Subscribe to `broadcast/{channel}`. After reattaching, buffer incoming notifications and fetch from the last checkpoint. Fetch again while `hasMore` is true. If you don't have a checkpoint, load a starting window without `after`.
2. For order-sensitive consumers, use live events as a prompt to fetch, not as ordering authority. Apply and checkpoint history in the order returned. Run one catch-up at a time and fetch again when a live event arrived during it. For live-first UIs, deduplicate by message `id` when replay overlaps with notifications already shown.
3. Advance the checkpoint only after processing succeeds. Store it per channel. Do not use the SSE connection's `Last-Event-ID` value as a broadcast cursor: use `id` in the broadcast JSON body.

The Python client exposes `broadcast_history` on both `NovaBase` and `AsyncNovaBase`. For example:

```python
from novabase import NovaBase, NovaBaseError

with NovaBase(server_url, token=user_token) as client:
    try:
        page = client.broadcast_history("updates", after=checkpoint, limit=100)
        for message in page.messages:
            apply_once(message.id, message.event, message.payload)
            save_checkpoint(message.id)
        # If page.hasMore is true, repeat with after=page.nextCursor.
    except NovaBaseError as error:
        if error.status != 409 or error.data.get("code") != "history_gap":
            raise
        rebuild_from_authoritative_data()
```

Recovery is bounded by the configured retention. It is not automatic replay, distributed WebSocket state sync, or exactly-once delivery.

## Retry a publish without a second broadcast

Send an `Idempotency-Key` header with a new random key for each logical publish. After a timeout or lost response, retry the same channel, authenticated account, key, event and payload. The server returns the original message ID and does not emit a second SSE event. Reusing a key with a changed message returns 409 with `data.code: "idempotency_conflict"`.

Keys are separate by channel record and by authenticated account, and remain valid for 24 hours after the first accepted request. This works with history disabled and across restarts. It requires an authenticated record; unkeyed guest publishing still follows the channel's rules. Keys can contain 1 to 128 ASCII letters, digits, underscores, periods, colons or hyphens. Expired keys can be reused, and deleting a channel deletes its keys. If active key storage is full, new keyed publishes return 429 rather than forgetting valid keys. If the process stops between committing a message and dispatching its live event, enabled channel history remains the recovery path; retry safety is not an exactly-once delivery guarantee.

```python
from uuid import uuid4

key = uuid4().hex  # Save and reuse this exact key if the call is retried.
result = client.publish("updates", {"event": "ready", "payload": {"item": 42}}, idempotency_key=key)
```

## Broadcast an application record change

Superusers can create a `_nb_broadcast_routes` record with `source_collection` (stable ID of a non-system base collection), `channel` (the channel record ID), `events` (`create`, `update`, and/or `delete`), and `enabled`. SQLite record writes through NOVABASE publish after success. This does not capture raw SQL or writes to the database outside the app. Failed or rolled-back writes do not publish. It uses the same channel live delivery and retained history as ordinary publishes; it is not a durable change data capture outbox.

The target must have `subscribe_authenticated_only` or `subscribe_superuser_only` enabled. Authentication alone lets any signed-in account subscribe, so add a `subscribe_rule` restricting application membership if the event is private. The message contains only collection name, collection ID and record ID, with event types such as `record.create`. Channel access does not inherit the source collection rules; event timing and identifiers are visible to channel members. Fetch current content through the normal data API, where the collection's own access rules apply. Do not route collections containing sensitive metadata into a broad channel. Auth and system collections are excluded. Disable routes before making a channel public again; doing so clears retained history when authentication is removed.
