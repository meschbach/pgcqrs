## Why

The current query system supports structural filtering (kind, property equality, JSON subset match) but has no semantic search. An embedding-based indexer enables free-text similarity search over stream events, unlocking use cases like "find incidents similar to this description" or "search all events mentioning authentication failures."

Multiple consumers need to independently track and coordinate their position in streams. The embedding indexer builds on the consumer locks system, requiring exclusive access to a (domain, stream) partition to avoid duplicate processing across instances.

The indexer framework targets a separate PostgreSQL instance with the VectorChord extension for vector search. This reduces resource contention with the primary pgcqrs database and proves out the pattern of strong consistent vector storage.

## What Changes

- New Go library at `pkg/indexer/embedding/` providing an indexer framework
- Plugin interface: users implement `Plugin` with `HandleEvent` (returns pre-computed vectors) and `EmbedQuery` (embeds search queries)
- Consumer loop: rides on the shared `pkg/indexer` pump foundation (consumer locks via `WaitForLock`, position heartbeating, watch-driven replay) and dispatches events to the plugin through an embedding `Indexer` adapter
- Framework-owned database schema via embedded SQL migrations (no manual DDL)
- Vectors supported at dimensions 384, 768, 1024, 2560, and 4096 — the physical schema constrains which encoders can be stored
- Multiple indexer instances share a single VectorChord database; data partitioned by `{domain}.{stream}.{index}.{encoder}` tuple
- Multiple encoders supported concurrently per indexer
- Optional gRPC search service embedded in the host binary for clients to query
- Migrator subcommand (`./migrator vector`) for applying VectorChord DB schema on deploy
- Example indexer binary demonstrating the framework
- Host-experience parity with the views framework (decided 2026-11-22): `NewPlugin` typed dispatch (`OnKind[T]`, `OnEncoder`, `WithDomains`), one-call wiring via `embedding.With` over a new `v1.LockConnectivity` transport feature, and a lifecycle client (`Close`/`LastError`/`Errors`) — the adopt/reject catalog is recorded in design.md

## Capabilities

### New Capabilities

- `embedding-indexer-framework`: Go library providing consumer loop, plugin interface, lock management, vector store abstraction, and schema migrations for building semantic search indexers over pgcqrs streams

### Modified Capabilities

- `view-projection-framework`: the views client pins the consumer name (the existing `ConsumerName` override, otherwise its domain default — not the projection's storage name) when building its pump, so a custom holder via `WithHolder` labels only who holds the lock — restoring the holder/consumer orthogonality the views spec already requires (the `ConsumerName` override exists but rides the conflated holder path, so it moves the lock partition too — pinning the consumer name makes it and `WithHolder` behave as specced). The consumer-lock and wire support this change originally planned to add (memory transport `MemoryLock`, gRPC `KeepAlive`) shipped with the archived `consumer-locks` and `pump-resilience` changes; that foundation is consumed as-is. The delta also corrects the spec's `Pump drives the event processing loop` requirement, which still describes the superseded `TryAcquire`/`GetPosition` two-step and outright failure on handler error or lock loss — the rewritten scenarios match the shipped `WaitForLock` grant (lock, position, heartbeat interval in one call), recoverable-error re-acquisition, and lock-loss backoff.

## Impact

- New package: `pkg/indexer/embedding/` with plugin types, consumer loop, vector store, search service, migrations
- New package: `pkg/indexer/embedding/migrations/` with embedded SQL for VectorChord schema
- New database schema in a separate VectorChord PostgreSQL (supported dimensions: 384, 768, 1024, 2560, 4096)
- New gRPC proto for search service within the framework
- Migrator CLI gains a `vector` subcommand for applying the VectorChord schema on deploy
- Local dev stack gains a second PostgreSQL service (`vchord`, pinned `tensorchord/vchord-postgres:pg18-v1.1.1`) in `deploy/docker-compose/dependencies.yaml` beside `pg18` — a separate instance from the pgcqrs primary, not the primary with extensions added — with a matching `dev.sh` URL export for `./migrator vector` and the example binary
- Shared migration runner: the migration setup duplicated behind the primary and vector migrators is extracted into one `internal/migrator` helper both consume, fixing a latent `Version()` error-handling bug
- Example binary under `examples/` (or `cmd/`)
- Additive consumer-name option on the shared `indexer.Pump` (e.g. `WithConsumer`): unset preserves today's consumer==holder behavior for existing callers; the embedding framework uses it to name its lock partition `{domain, stream, index}` independently of its holder identity (caller-provided or randomly generated)
- `pkg/indexer/views` conformance fix: the views client pins the consumer name (projection name, or the views `ConsumerName` override the views spec already promises) so `WithHolder` becomes a label-only option; today a custom holder silently changes the lock partition and resets the consumer position
- Transport changes (amended 2026-11-22, superseding "no changes to the pgcqrs transports"): the memory and gRPC transports gain a `LockConnectivity` declaration mirroring `ViewConnectivity` (additive, consumed by `embedding.With`), and the memory transport assigns the first event ID 1 — matching the gRPC/service convention and disambiguating the documented "position 0 means no position recorded" semantics. The memory transport is the only behavior change: by-ID event lookups translate ID to index; previously submitted ID-0 lookups (which never exist on the service) no longer match.
