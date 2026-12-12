# View Projection Framework

The view projection framework provides a KV-backed materialized view system built on the core indexer framework. It enables typed per-kind event handlers, previous-state retrieval, atomic mutations, version-aware reads, and change notification.

## Architecture

```
Developer's Process                        pgcqrs Service
┌──────────────────────────────┐          ┌──────────────────────────┐
│                              │          │                          │
│  Pump.Run():                 │          │  Existing Services:      │
│  ┌────────────────────────┐  │          │  ├─ Command              │
│  │ 1. Wire.WaitForLock ───│──│─────────►│  ├─ Query                │
│  │ 2. ◄─ lock + position ─│──│──────────│  ├─ ConsumerLock         │
│  │ 3. indexer.Query()     │  │          │  └─ ConsumerPosition     │
│  │ 4. query.Watch(ctx)    │  │          │                          │
│  │ 5. TickWithID() ◄──────│──│──────────│  KV Services:            │
│  │ 6. handler dispatched  │  │          │  ├─ ViewProjectionStore  │
│  │    ├─ actx.Get() ──────│──│─────────►│  │  ├─ ApplyMutations    │
│  │    │  ◄── prev state ──│──│──────────│  │  └─ GetEntity         │
│  │    └─ store.Persist() ──│──│─────────►│  │                       │
│  │ 7. Wire.Heartbeat ─────│──│─────────►│  └─ ViewProjectionConsumer│
│  │ 8. notifier.Notify     │  │ (local)  │     ├─ GetEntity         │
│  │ 9. goto 5              │  │          │     ├─ Version           │
│  └────────────────────────┘  │          │     └─ WatchChanges      │
└──────────────────────────────┘          └──────────────────────────┘
```

### Components

- **Projection**: Defines event handlers and mutation logic
- **Client**: Provides query API and manages the pump lifecycle
- **Store**: KV storage interface with `Get` and `Persist` methods
  - `MemoryStore`: In-memory for testing
  - `RemoteStore`: gRPC-backed for production
  - `PGStore`: PostgreSQL-backed (server-side)
- **Notifier**: Broadcasts changes to observers
- **Pump**: Drives event processing — acquires lock, resumes from position, watches events, heartbeats

## Pump sequence

```mermaid
sequenceDiagram
    autonumber
    participant H as Host process
    participant C as PGCQRS core
    participant S as Projection store

    H->>C: WaitForLock(domain, stream, consumer, ttl)
    C-->>H: LockGranted(position, heartbeat_interval)
    H->>C: KeepAlive open and bind (bidirectional)
    H->>C: Query.Watch(QueryIn with after=position)
    C-->>H: QueryOut(envelope)
    H->>H: OnKind decode and project
    H->>S: ApplyMutations or Persist
    S-->>H: committed
    H->>C: KeepAlive heartbeat(position=event_id)
    Note over H,C: position advances only after the store commit succeeds
    loop next event
        C-->>H: QueryOut
    end
    Note over H,C: on idle, KeepAlive heartbeat repeats the current position
```

### Streams

The pump uses three RPCs across two stream shapes:

- `Query.Watch` is **server-streaming**: one `QueryIn`, then `QueryOut` messages until cancellation.
- `ConsumerLock.WaitForLock` is **server-streaming**: it yields the grant (position and heartbeat
  interval).
- `ConsumerLock.KeepAlive` is **bidirectional**: the client sends `Bind`, `Heartbeat` (carrying the
  consumer position), and `Release`; the service sends lock status and conflict responses.

The position carried by `Heartbeat` is the pump's resume point. It advances only after the handler
and store commit succeed, so a failed apply replays from the previous position.

## Transport Support

`views.With` dispatches based on the `*v1.System`'s transport (via its view connectivity):

- **gRPC**: Full support with remote storage and version tracking
- **Memory**: Full support with in-process storage and version tracking
- **HTTP**: Not supported - the HTTP transport does not expose view projection services; `views.With` returns an error

## Database Schema

```sql
view_projection_names       -- projection name enumeration
view_projection_kinds       -- entity kind enumeration
view_projection_entries_single     -- single-key entities
view_projection_entries_composite  -- composite-key entities
```

## Examples

- `examples/view-projection/` — Basic inventory projection with typed handlers
- `examples/view-projection-versioned/` — Version-aware reads with `UntilVersion` and `After`
- `examples/view-projection-watch/` — Change notifications with `OnChange`

## API Reference

For detailed API documentation, see `go doc github.com/meschbach/pgcqrs/pkg/indexer/views`.
