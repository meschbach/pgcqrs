## Why

The current query system supports structural filtering (kind, property equality, JSON subset match) but has no semantic search. An embedding-based indexer enables free-text similarity search over stream events, unlocking use cases like "find incidents similar to this description" or "search all events mentioning authentication failures."

Multiple consumers need to independently track and coordinate their position in streams. The embedding indexer builds on the consumer locks system, requiring exclusive access to a (domain, stream) partition to avoid duplicate processing across instances.

The indexer framework targets a separate PostgreSQL instance with the VectorChord extension for vector search. This reduces resource contention with the primary pgcqrs database and proves out the pattern of strong consistent vector storage.

## What Changes

- New Go library at `pkg/indexer/embedding/` providing an indexer framework
- Plugin interface: users implement `Plugin` with `HandleEvent` (returns pre-computed vectors) and `EmbedQuery` (embeds search queries)
- Consumer loop: rides on the shared `pkg/indexer` pump foundation (consumer locks via `WaitForLock`, position heartbeating, watch-driven replay) and dispatches events to the plugin through an embedding `Indexer` adapter
- Framework-owned database schema via embedded SQL migrations (golang-migrate pattern)
- Normalized schema: `indexes`, `encoders`, `index_encoders` join table, and dimension tables (`embedded_documents_{N}`, `embedded_vectors_{N}`)
- Multiple indexer instances share a single VectorChord database; data partitioned by `{domain}.{stream}.{index}.{encoder}` tuple
- Multiple encoders supported concurrently per indexer
- gRPC search service embedded in the framework binary for clients to query
- Migrator subcommand for applying VectorChord DB schema on deploy
- Example indexer binary demonstrating the framework

## Capabilities

### New Capabilities

- `embedding-indexer-framework`: Go library providing consumer loop, plugin interface, lock management, vector store abstraction, and schema migrations for building semantic search indexers over pgcqrs streams

### Modified Capabilities

- `view-projection-framework`: the views client pins the consumer name (projection name or `ConsumerName` override) when building its pump, so a custom holder via `WithHolder` labels only who holds the lock — restoring the holder/consumer orthogonality the views spec already requires (and implementing its promised `ConsumerName` override). The consumer-lock and wire support this change originally planned to add (memory transport `MemoryLock`, gRPC `KeepAlive`) shipped with the archived `consumer-locks` and `pump-resilience` changes; that foundation is consumed as-is.

## Impact

- New package: `pkg/indexer/embedding/` with plugin types, consumer loop, vector store, search service, migrations
- New package: `pkg/indexer/embedding/migrations/` with embedded SQL for VectorChord schema
- New database schema in separate VectorChord PostgreSQL: `indexes`, `encoders`, `index_encoders`, and dimension tables (384, 768, 1024, 2560, 4096) with VectorChord `vchordrq` indexes
- New gRPC proto for search service within the framework
- Migrator function (`MigrateVectorDB`) for applying schema on deploy
- Example binary under `examples/` (or `cmd/`)
- Additive consumer-name option on the shared `indexer.Pump` (e.g. `WithConsumer`): unset preserves today's consumer==holder behavior for existing callers; the embedding framework uses it to name its lock partition `{domain, stream, index}` independently of its holder identity (caller-provided or randomly generated)
- `pkg/indexer/views` conformance fix: `buildPump` pins the consumer name (projection name, or the views `ConsumerName` override the views spec already promises) so `WithHolder` becomes a label-only option; today a custom holder silently changes the lock partition and resets the consumer position
- No changes to the pgcqrs transports: the framework consumes the shipped `indexer.Wire[L]` foundation (`v1.MemoryWire`/`MemoryLock`, `v1.GrpcWire`/`KeepAlive`)
