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

- [x] 2.1 Replace the `pkg/indexer/embedding/pump.go` stub with an embedding `Indexer` adapter implementing `Query() *query2.Query`: build the query from the plugin `Specification` kinds, guard dispatch against the `Specification` domains list (non-empty = skip undeclared domains), dispatch each event to `plugin.HandleEvent`, apply returned `EmbedAction`s to the store. The adapter is constructed per partition — it carries its `{domain, stream}` so the domain guard can be evaluated; the framework never spawns pumps across domains itself. Adopt the domain-oriented file layout (decided 2026-11-20, see design): create the adapter as `indexer.go`, split `types.go` into `plugin.go`/`event.go`/`actions.go`, split `store.go` into `store.go` (abstraction) + `pgstore.go` (PostgreSQL implementation), and add `doc.go` carrying the package documentation currently misplaced on `migrator.go` — files are created under their new names during the rebuild, no separate rename pass
- [x] 2.2 Run the loop on `indexer.Pump[L]`: resume from the lock position, watch via query2, dedup guard and heartbeats inherited from the shared pump
- [x] 2.3 Consumer naming on the shared pump (decided 2026-11-19): add an additive `WithConsumer(name)` option to `indexer.Pump` (unset preserves consumer==holder for existing callers) with foundation tests; the embedding framework passes consumer = derived `{domain, stream, index}` encoding (deterministic, optional slug prefix) and holder = caller-provided or randomly generated instance identity
- [x] 2.4 Wrap plugin errors with `indexer.HandlerError`/`RecoverableError` semantics: recoverable → release, back off, re-acquire; other → pump fails
- [x] 2.5 Verify lock-loss behavior surfaces through the pump state machine (states, notifications, `WaitForState`)
- [x] 2.6 Views holder/consumer conformance (decided 2026-11-19, folded into this change): `views` `buildPump` pins the consumer name via the pump option — `proj.consumerName` (defaults to the domain; the existing `ConsumerName` override applies — today it only takes effect by riding the conflated holder path); `WithHolder` becomes label-only. Regression test: a custom holder does not change the lock partition or resume position (see `specs/view-projection-framework/spec.md`)

## 3. Schema Migrations

- [x] 3.1 Create `pkg/indexer/embedding/migrations/vector.go` with `//go:embed "vector/*.sql"` for embedded SQL
- [x] 3.2 Migration 000001: create `vector` and `vchord` extensions
- [x] 3.3 Migration 000002: create `indexes` table (domain, stream, name with UNIQUE constraint)
- [x] 3.4 Migration 000003: create `encoders` table (id, name with UNIQUE, created_at — no dimension, no config)
- [x] 3.5 Migration 000004: create `index_encoders` join table (index_id → indexes, encoder_id → encoders, UNIQUE(index_id, encoder_id))
- [x] 3.6 Migration 000005: create dimension tables (`embedded_documents_{N}` and `embedded_vectors_{N}` for N in 384, 768, 1024, 2560, 4096) referencing `index_encoders(id)`, with VectorChord `vchordrq` indexes
- [x] 3.7 Write down migrations for all (drop dimension tables, join table, encoders, indexes, extensions — unwind everything)
- [x] 3.8 Implement `MigrateVectorDB(ctx context.Context, dbURL string) error` using `golang-migrate` (matching pgcqrs migrator pattern)
- [x] 3.9 Conformance: `event_id` on the documents tables so search returns real event IDs — amend migration 000005 in place (decided 2026-11-19: nothing shipped, no database carries the old form); the amendment also switches the `vchordrq` index operator class from `vector_l2_ops` to `vector_cosine_ops` (cosine-similarity decision, see design); capture the event envelope ID in the store write path; search selects `ed.event_id`
- [x] 3.10 Conformance: single-current-embedding writes — decided uniform with the views framework (2026-11-19): the `UNIQUE(index_encoder_id, identity)` constraint stays; store `append` switches from plain INSERT to upsert (`ON CONFLICT ... DO UPDATE`); Delete removes immediately (no tombstones, no vacuum)
- [x] 3.11 Verify `golang-migrate` pgx driver works with VectorChord PostgreSQL (testcontainers image `tensorchord/vchord-postgres:pg18-v1.1.1`, decided 2026-11-21 — migration 000001 requires the `vchord` extension, so stock postgres images fail)
- [x] 3.12 Migration 000006: `positions` table (`index_id → indexes` with `UNIQUE(index_id)`, `position`, `updated_at`) — the vector store's per-index consumer position record for store-owned lag reporting (decided 2026-11-20, see design); up migration creates it, down migration drops it
- [x] 3.13 Extract the shared migration runner (decided 2026-11-20, see design): one helper in `internal/migrator` owning the golang-migrate setup (iofs source from `embed.FS`, pgx destination, `Up`/`Version`/`Steps(-1)`, `errors.Is(err, migrate.ErrNoChange)`, correct `ErrNilVersion` for `Version`, joined Close errors); collapse `MigratePrimary`/`MigratePrimaryVersion`/`MigratePrimaryDown` onto it — fixing the `Version()` `no change` copy-paste bug; `MigrateVectorDB` becomes a thin public wrapper delegating to the helper
- [x] 3.14 Add a `vector` subcommand to `cmd/migrator` (decided 2026-11-20, see design): applies the embedding migrations via the shared internal runner; vector DB URL via flag or `PGCQRS_VECTOR_POSTGRES_URL` env var (mirroring `PGCQRS_STORAGE_POSTGRES_URL`) — not the primary config (`./migrator primary` ritual gains its vector counterpart)
- [x] 3.15 Local-dev stack for the vector database (decided 2026-11-21): add a second PostgreSQL service to `deploy/docker-compose/dependencies.yaml` — image `tensorchord/vchord-postgres:pg18-v1.1.1`, own port (26114), own named volume, healthcheck, on the `pgcqrs_dev` network — a separate instance from `pg18`, not the primary with extensions bolted on; export `PGCQRS_VECTOR_POSTGRES_URL` in `dev.sh` (mirroring the `PGCQRS_STORAGE_POSTGRES_URL` pattern at dev.sh:164/200) so `./migrator vector` and the example binary have a standing local target

## 4. Vector Store

- [x] 4.1 Define `Store` interface (Upsert, Search, DeleteByIdentity) — all operations scoped by `index_encoder_id`
- [x] 4.2 Implement auto-registration: ensure index, encoder, and join rows exist (upserts on conflict)
- [x] 4.3 Implement write path: select dimension table based on vector length, transactional insert into `embedded_documents_{N}` + `embedded_vectors_{N}` (as currently written; switches to upsert per 3.10)
- [x] 4.4 Implement search fully: base similarity search exists; remaining — metadata predicate filtering, `min_score` enforcement (minimum cosine similarity: exclude results with score below the threshold), returning event IDs from the documents table, and resolving the index/encoder join as a pure lookup (today's `Search` auto-registers via `ensureIndexEncoder`, contradicting the unknown-encoder error scenario)
- [x] 4.5 Unsupported vector dimension fails the write with a clear error (supported: 384, 768, 1024, 2560, 4096 — currently falls through to a nonexistent-table SQL error)
- [x] 4.6 Record the consumer position per processed event in the store write path: ONE transaction per event covering all of the event's actions plus the position upsert (views-parity atomicity, per the consistency-model requirement — the per-action `Upsert` shape folds into a per-event apply), issued even when the plugin returns no actions (mirroring views' per-event persist — decided 2026-11-20); the position upsert carries views' monotonic guard (only advances, never regresses — see `views` `writePosition`); the transaction first ensures the `indexes` row exists — the `positions.index_id` FK requires it even when the event produced no actions (review finding); search reads it for `lastIndexedEventID`

## 5. gRPC Search Service

- [x] 5.1 Define proto for search service: `SearchRequest` with `domain`, `stream`, `index`, `encoder`, `dimension`, `query`, `top_k`, `min_score` (minimum cosine similarity), `predicates`; `SearchResponse` with `results`, `encoder`, `dimension`, `last_indexed_event_id`
- [x] 5.2 Implement search RPC handler: look up `index_encoders` join by domain, stream, index, encoder → get `index_encoder_id` → select dimension table → call `plugin.EmbedQuery(ctx, query, encoder)` → search filtered by `index_encoder_id` → return results
- [x] 5.3 Include lag information in search response: `lastIndexedEventID` read from the vector store's per-index `positions` record (uniform with the views framework's store-owned projection version; transport `GetPosition` round-trip superseded — decided 2026-11-20; stream-head comparison dropped — decided 2026-11-19)
- [x] 5.4 Handle unknown targets: return a clear error if the target index has never been written (no `indexes` row) or the requested encoder is not registered for it

## 6. Example Binary

- [x] 6.1 Create example plugin that projects entity state over a stream (e.g., "incident" events) with plugin-provided vectors and `EmbedQuery` implementation
- [x] 6.2 Create example `main.go` that wires plugin, vector store, consumer loop (the embedding indexer on the shared pump), and the gRPC search service (schema applied via `./migrator vector`, not example-owned migration wiring — decided 2026-11-20; local target is the dependencies-stack vchord service from 3.15)
- [x] 6.3 Demonstrate multiple encoders (e.g., 384D + 1024D) in the example plugin

## 7. Tests

- [x] 7.1 Write unit tests for EmbedAction processing under the single-current-embedding model (upsert-overwrite on append, atomic replace, immediate delete, replay idempotency; per-encoder scoping — replace/delete under one encoder leave other encoders untouched, identity-wide removal composes from per-encoder deletes, and two encoders sharing a dimension table stay distinct — decided 2026-11-20)
- [x] 7.2 Write unit tests for the consumer loop with in-memory pgcqrs transport + lock (on the shared pump)
- [x] 7.3 Write unit tests for vector store abstraction with in-memory backend
- [x] 7.4 Write unit tests for auto-registration of indexes, encoders, and join table entries
- [x] 7.5 Write storage integration tests for the vector store against a real VectorChord PostgreSQL via testcontainers, per the repo's `storage-integ` pattern — pinned image `tensorchord/vchord-postgres:pg18-v1.1.1` (decided 2026-11-21; migration 000001 requires the `vchord` extension, so stock postgres images fail)
- [x] 7.6 Write tests for migrator (apply up, apply down, verify unwind) — against the same VectorChord testcontainer as 7.5 (migration 000001 needs the image's extensions)
- [x] 7.7 Run full test suite and verify all pass

## 8. Query2 Hygiene (discovered during review)

- [x] 8.1 Document in query2 that `After` does not apply to `OnID` queries (shipped: `query2` package docs)
- [x] 8.2 Add tests verifying the documented behavior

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

## 11. Observability (decided 2026-11-20)

- [x] 11.1 Emit spans for per-event dispatch (plugin `HandleEvent` + action application to the store), store operations (write/search/delete), search request handling (embed + search), and migrator runs, following the package-level tracer pattern
- [x] 11.2 Report metrics: events processed, embedding actions applied by type, store write failures, search requests served (successes and failures) — attributed to the derived `{domain, stream, index}` consumer name
- [x] 11.3 Verify pump-foundation metrics (state transitions, lock loss, watch failures, heartbeats) remain attributable to embedding indexers without foundation changes
