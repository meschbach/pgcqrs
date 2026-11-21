## 1. Package Structure & Types

- [x] 1.1 Create `pkg/indexer/embedding/` package
- [x] 1.2 Define `Plugin` interface (`Specification`, `HandleEvent`, `EmbedQuery`), `Event` type (wrapping `v1.Envelope + json.RawMessage`), and `EmbedAction` types (AppendEmbedding, ReplaceEmbeddings, DeleteEmbeddings)
- [x] 1.3 Define `EmbedAction` fields: `Encoder` (string, for journaling), `Identity`, `Vector` ([]float32, plugin-provided), `Text` (string, stored for context), `Metadata` (JSONB)
- [x] 1.4 Define `Specification` type for declaring event interest (domains, stream kinds)

## 2. Consumer Loop (rebuild on the shared pump foundation)

> The original plan sketched a bespoke consumer loop (TryAcquire + NewKeepAlive).
> The shared `pkg/indexer` pump foundation (WaitForLock, query2 Watch, position
> heartbeating, state machine, backoff, handler-error semantics) shipped with the
> archived consumer-locks/pump-resilience changes. The in-tree embedding pump stub
> predates it and is superseded: the loop is rebuilt as an `indexer.Indexer`
> adapter, following the `views.Indexer` pattern.

- [ ] 2.1 Replace the `pkg/indexer/embedding/pump.go` stub with an embedding `Indexer` adapter implementing `Query() *query2.Query`: build the query from the plugin `Specification` kinds, guard dispatch against the `Specification` domains list (non-empty = skip undeclared domains), dispatch each event to `plugin.HandleEvent`, apply returned `EmbedAction`s to the store
- [ ] 2.2 Run the loop on `indexer.Pump[L]`: resume from the lock position, watch via query2, dedup guard and heartbeats inherited from the shared pump
- [ ] 2.3 Consumer naming on the shared pump (decided 2026-11-19): add an additive `WithConsumer(name)` option to `indexer.Pump` (unset preserves consumer==holder for existing callers) with foundation tests; the embedding framework passes consumer = derived `{domain, stream, index}` encoding (deterministic, optional slug prefix) and holder = caller-provided or randomly generated instance identity
- [ ] 2.4 Wrap plugin errors with `indexer.HandlerError`/`RecoverableError` semantics: recoverable → release, back off, re-acquire; other → pump fails
- [ ] 2.5 Verify lock-loss behavior surfaces through the pump state machine (states, notifications, `WaitForState`)
- [ ] 2.6 Views holder/consumer conformance (decided 2026-11-19, folded into this change): `views` `buildPump` pins the consumer name via the pump option — projection name, or the `ConsumerName` override the views spec already promises (implement it); `WithHolder` becomes label-only. Regression test: a custom holder does not change the lock partition or resume position (see `specs/view-projection-framework/spec.md`)

## 3. Schema Migrations

- [x] 3.1 Create `pkg/indexer/embedding/migrations/vector.go` with `//go:embed "vector/*.sql"` for embedded SQL
- [x] 3.2 Migration 000001: create `vector` and `vchord` extensions
- [x] 3.3 Migration 000002: create `indexes` table (domain, stream, name with UNIQUE constraint)
- [x] 3.4 Migration 000003: create `encoders` table (id, name with UNIQUE, created_at — no dimension, no config)
- [x] 3.5 Migration 000004: create `index_encoders` join table (index_id → indexes, encoder_id → encoders, UNIQUE(index_id, encoder_id))
- [x] 3.6 Migration 000005: create dimension tables (`embedded_documents_{N}` and `embedded_vectors_{N}` for N in 384, 768, 1024, 2560, 4096) referencing `index_encoders(id)`, with VectorChord `vchordrq` indexes
- [x] 3.7 Write down migrations for all (drop dimension tables, join table, encoders, indexes, extensions — unwind everything)
- [x] 3.8 Implement `MigrateVectorDB(ctx context.Context, dbURL string) error` using `golang-migrate` (matching pgcqrs migrator pattern)
- [ ] 3.9 Conformance: `event_id` on the documents tables so search returns real event IDs — amend migration 000005 in place (decided 2026-11-19: nothing shipped, no database carries the old form); capture the event envelope ID in the store write path; search selects `ed.event_id`
- [ ] 3.10 Conformance: single-current-embedding writes — decided uniform with the views framework (2026-11-19): the `UNIQUE(index_encoder_id, identity)` constraint stays; store `append` switches from plain INSERT to upsert (`ON CONFLICT ... DO UPDATE`); Delete removes immediately (no tombstones, no vacuum)
- [ ] 3.11 Verify `golang-migrate` pgx driver works with VectorChord PostgreSQL

## 4. Vector Store

- [x] 4.1 Define `Store` interface (Upsert, Search, DeleteByIdentity) — all operations scoped by `index_encoder_id`
- [x] 4.2 Implement auto-registration: ensure index, encoder, and join rows exist (upserts on conflict)
- [x] 4.3 Implement write path: select dimension table based on vector length, transactional insert into `embedded_documents_{N}` + `embedded_vectors_{N}` (as currently written; switches to upsert per 3.10)
- [ ] 4.4 Implement search fully: base similarity search exists; remaining — metadata predicate filtering, `min_score` enforcement, and returning event IDs from the documents table
- [ ] 4.5 Unsupported vector dimension fails the write with a clear error (supported: 384, 768, 1024, 2560, 4096 — currently falls through to a nonexistent-table SQL error)

## 5. gRPC Search Service

- [ ] 5.1 Define proto for search service: `SearchRequest` with `domain`, `stream`, `index`, `encoder`, `dimension`, `query`, `top_k`, `min_score`, `predicates`; `SearchResponse` with `results`, `encoder`, `dimension`, `last_indexed_event_id`
- [ ] 5.2 Implement search RPC handler: look up `index_encoders` join by domain, stream, index, encoder → get `index_encoder_id` → select dimension table → call `plugin.EmbedQuery(ctx, query, encoder)` → search filtered by `index_encoder_id` → return results
- [ ] 5.3 Include lag information in search response: `lastIndexedEventID` from the consumer position via the transport's `GetPosition` (uniform with the views framework's projection version; stream-head comparison dropped — decided 2026-11-19)
- [ ] 5.4 Handle encoder not found: return clear error if requested encoder is not registered for the target index

## 6. Example Binary

- [ ] 6.1 Create example plugin that projects entity state over a stream (e.g., "incident" events) with plugin-provided vectors and `EmbedQuery` implementation
- [ ] 6.2 Create example `main.go` that wires plugin, vector store, migrator subcommand, consumer loop (the embedding indexer on the shared pump), and the gRPC search service
- [ ] 6.3 Demonstrate multiple encoders (e.g., 384D + 1024D) in the example plugin

## 7. Tests

- [ ] 7.1 Write unit tests for EmbedAction processing under the single-current-embedding model (upsert-overwrite on append, atomic replace, immediate delete, replay idempotency)
- [ ] 7.2 Write unit tests for the consumer loop with in-memory pgcqrs transport + lock (on the shared pump)
- [ ] 7.3 Write unit tests for vector store abstraction with in-memory backend
- [ ] 7.4 Write unit tests for auto-registration of indexes, encoders, and join table entries
- [ ] 7.5 Write storage integration tests for the vector store against a real PostgreSQL (testcontainers, per the repo's `storage-integ` pattern)
- [ ] 7.6 Write tests for migrator (apply up, apply down, verify unwind)
- [ ] 7.7 Run full test suite and verify all pass

## 8. Query2 Hygiene (discovered during review)

- [x] 8.1 Document in query2 that `After` does not apply to `OnID` queries (shipped: `query2` package docs)
- [ ] 8.2 Add tests verifying the documented behavior

## 9. Wire Interface with Generic Lock (superseded — shipped)

> Shipped with the archived consumer-locks and pump-resilience changes:
> `indexer.Lock` (`pkg/indexer/lock.go`), `indexer.Wire[L]` (`WaitForLock`
> shape), `v1.MemoryWire`/`v1.MemoryLock` and `v1.GrpcWire`/`*v1.KeepAlive`
> (`pkg/v1/wire_adapter.go`), and pump tests across both transports. The
> TryAcquire-then-NewKeepAlive two-step this section originally described was
> superseded by the single `WaitForLock` call.

- [x] 9.1 `Lock` interface: `Heartbeat(ctx, position int64)` and `Release(ctx)`
- [x] 9.2 `Wire[L Lock]` with `WaitForLock` (returns lock, stored position, heartbeat interval)
- [x] 9.3 Memory transport implements the wire with `MemoryLock`
- [x] 9.4 gRPC adapter implements the wire with `*KeepAlive`
- [x] 9.5 Tests for both transports using the `Wire` interface (`pkg/indexer` pump tests, `pkg/v1/wire_adapter_test.go`)

## 10. Naming Confusion Resolution (superseded)

> Superseded by the `WaitForLock` API: acquisition and lease hand-off are a
> single operation, so the TryAcquire-vs-NewKeepAlive distinction no longer
> exists in the wire the pump consumes. No work remains under this heading.
