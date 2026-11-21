## Context

The pgcqrs project provides JSON event storage with multi-tenancy and query-by-structure (kind, property equality, JSON subset). There is no semantic search capability. External tools would like to index event content for free-text similarity search.

The consumer position tracking and consumer locks systems have shipped (archived changes `consumer-position-tracking`, `consumer-locks`, and `pump-resilience`). The shared `pkg/indexer` foundation now provides a generic `Pump[L]` — lock acquisition via `Wire[L].WaitForLock`, replay-to-live event streaming via `query2.Watch`, position heartbeating, a state machine with notifications, backoff, and handler-error recoverability semantics. The view-projection framework (`pkg/indexer/views`) already rides on it. This framework builds on the same foundation rather than reimplementing a consumer loop.

VectorChord is a PostgreSQL extension for vector search. It requires its own PostgreSQL instance (separate from pgcqrs) with the `vchord` extension installed. The framework targets this separate database for vector storage.

## Goals / Non-Goals

**Goals:**
- Go library at `pkg/indexer/embedding` for building embedding indexers
- Plugin interface: users implement `Plugin` with `HandleEvent(event) → []EmbedAction`
- Plugins provide pre-computed vectors (framework does not embed text during indexing)
- Consumer loop: rides on the shared `indexer.Pump[L]`; an embedding `Indexer` adapter builds a `query2.Query` from the plugin specification, dispatches each event to the plugin, and applies the returned actions to the store
- Framework-owned database schema via embedded SQL migrations (golang-migrate pattern)
- Vector store: PostgreSQL + VectorChord, shared database across multiple indexer instances
- Normalized schema: `indexes`, `encoders`, `index_encoders` join table, dimension tables
- Auto-registration of encoders on first use (no pre-defined list)
- Multiple encoders supported concurrently per indexer
- gRPC search service: search(query, encoder, dimension, top_k, min_score, predicates) → results with event_id + metadata
- Migrator function for applying VectorChord DB schema on deploy
- Example binary showing the full flow

**Non-Goals:**

- Not a replacement for pgcqrs's built-in query system
- No HTTP endpoints (gRPC only)
- No web UI or dashboard
- No runtime DDL (all schema changes via migrations)
- No reimplementation of the consumer loop: lock acquisition, heartbeating, watch/replay, and retry semantics are inherited from the shared `pkg/indexer` pump
- No validation of vectors against an encoder's declared dimension (the framework trusts plugin-provided vectors; the physical schema constrains which dimension tables exist)

## Decisions

**Decision: Rebuild the consumer loop on the shared pump foundation**
An early stub of this framework (`pkg/indexer/embedding/pump.go`) sketched a bespoke consumer loop predating the generic pump. That stub is superseded: the embedding framework implements the `indexer.Indexer` interface (`Query() *query2.Query`) — the same pattern as `views.Indexer` — registering query2 handlers from the plugin specification, dispatching each event to `plugin.HandleEvent`, and applying returned actions to the vector store. Lock acquisition (`Wire[L].WaitForLock`), position resume and dedup, heartbeating, backoff, the state machine, and lock-loss handling are all inherited from `indexer.Pump[L]` rather than reimplemented here.

**Decision: Specification kinds drive the query; domains are a dispatch guard**
`Specification.Kinds` selects which events reach the plugin: the Indexer adapter registers query2 handlers for exactly the declared kinds. `Specification.Domains` is a guard, not a fan-out: the pump is inherently scoped to one `(domain, stream)` partition, so when a plugin declares a non-empty domain list the adapter skips (does not dispatch) events from partitions outside that list — protecting a plugin from being wired to a partition it did not ask for. An empty list means every domain the host runs the pump for. The framework never spawns pumps across domains itself; the host's binary decides which partitions to run.

**Decision: Framework is a Go library, not a gRPC service**
The user compiles the framework into their binary with their plugin. The framework optionally serves a gRPC search endpoint. This avoids needing a plugin protocol while keeping the door open for language-agnostic search clients.

**Decision: Plugin maintains its own projection state**
The `HandleEvent` callback receives one event at a time in order. The plugin maintains its own in-memory entity state. The framework does not manage plugin state — replay from consumer position naturally rebuilds it. This is simpler and more flexible than having the framework deserialize and pass state.

**Decision: Plugin provides pre-computed vectors**
The plugin is responsible for invoking its own encoder and providing the vector in `EmbedAction`. The framework does not embed text during indexing. The plugin includes an `Encoder` name field in each action for journaling purposes. This keeps encoding logic in the plugin where it belongs, while the framework journals which encoder produced which embeddings.

**Decision: Framework does not validate vector length against an encoder's declared dimension**
The framework does not validate that the vector length matches any encoder's declared dimension; the plugin is trusted to provide correct vectors. The physical schema constrains what can be stored: dimension tables exist for 384, 768, 1024, 2560, and 4096, and the framework writes to the table matching the vector length. A vector whose length has no dimension table fails the store write with a clear error — this is a schema constraint surfacing, not a framework-level validation.

**Decision: EmbedAction types are separate messages (Append, Replace, Delete)**
The plugin API keeps three action types, but under the single-current-embedding model their store semantics converge: Append upserts the embedding for the identity (atomically overwriting any existing one); Replace atomically removes the existing embedding and inserts the new one (equivalent to Append for existing identities); Delete removes the embedding immediately. The store enforces one current embedding per (index, encoder, identity) — the plugin controls *what* is current, the schema enforces *that only one thing is*.

**Decision: Consistency model is uniform with the views framework**
The vector store follows the views framework's current-state model rather than a version-history model: exactly one current embedding per (index, encoder, identity), atomic latest-wins writes, immediate deletes (no tombstones), and no background vacuum. Each stored embedding records the event ID that produced it — the mutation version, analogous to `views.Entity.Version` — and search results carry it. The search response reports the consumer position (`last_indexed_event_id`, via the transport's `GetPosition`) — analogous to the views projection version. Clients judge staleness from these, exactly as views clients do with `After`/`version` awareness. An earlier sketch of this design considered versioned rows with a retention horizon (tombstones, as-of reads, a vacuum job pruning by age or count); it was rejected in favor of uniformity with the shipped, specced views semantics. Deeper read constraints (an `After`/`UntilVersion` analog on search) can follow the views pattern if a concrete use case demands them; they are not part of this change.

**Decision: Framework owns the schema via embedded SQL migrations**
The framework owns the VectorChord database schema. Migrations are embedded in the framework binary using `//go:embed` and applied via `golang-migrate` (matching the pgcqrs migrator pattern). The user does not create DDL manually. Down migrations unwind everything (drop tables, indexes, extensions).

**Decision: Separate migrator command/subcommand**
The migrator is exposed as a function (`MigrateVectorDB(ctx, dbURL)`) that the user calls from a subcommand or separate binary. This is triggered on deploy to apply schema changes before the indexer starts. Verification is implicit — if `migrator.Up()` succeeds, the schema is valid.

**Decision: Normalized schema with join tables**
The database uses a normalized schema with four tables: `indexes` (domain, stream, name), `encoders` (name only), `index_encoders` (join table linking indexes to encoders), and dimension tables (`embedded_documents_{N}`, `embedded_vectors_{N}`) referencing the join table. This provides referential integrity via foreign keys, avoids data duplication, and cleanly separates concerns.

**Decision: Encoders table is minimal (name only)**
The `encoders` table stores only `id`, `name`, and `created_at`. No dimension column — dimension is implied by the vector length at write time. No config column — the plugin manages its own encoder configuration. This keeps the table as a simple registry of "which encoder names have been seen."

**Decision: Index is implicit (created on first write)**
No validation or pre-creation of indexes. The index "exists" once data is written to the vector store. Search works once there is something to search. The normalized tables handle partitioning naturally via foreign keys.

**Decision: Consumer locks prevent duplicate pumps**
The consumer name — the lock partition and position key — is derived deterministically by the framework from the `{domain, stream, index}` triple (e.g. an encoding like `embedding-{domain}.{stream}.{index}`; the index segment may be slug-prefixed for readability). Two instances of the same index on the same partition resolve to the same consumer name, so the consumer lock prevents them from processing concurrently, and restarts resume the same consumer position.

**Decision: Holder identity is caller-provided or randomly generated**
The holder identifies the running process instance for observability (e.g., `ListLocks` "held by"): the caller provides it (Kubernetes pod name, hostname) when they have a meaningful identity, and the framework generates a random instance identifier as the default when they don't. The holder is always distinct from the consumer name: it labels who holds the lock, never which lock is held.

**Decision: Search requires encoder name and dimension**
The search request includes `encoder` and `dimension` parameters. The search handler uses `encoder` to look up the `index_encoders` join, and `dimension` to select the table. The client is responsible for knowing the dimension of the encoder they used. This keeps the framework simple and avoids storing dimension redundantly.

**Decision: Plugin provides query embedding for search**
The search handler calls `plugin.EmbedQuery(ctx, text, encoderName)` to embed the search query. The plugin handles all encoding logic. The framework does not need a separate encoder registry or constructor injection for search.

**Decision: Multiple encoders per indexer instance**
An indexer may use multiple encoders concurrently (e.g., 384D for summaries, 1024D for full text). Each `EmbedAction` specifies which encoder produced the vector. The framework writes to the appropriate dimension table based on the vector length.

**Decision: Search is scoped to a specific indexer**
Search requests target a specific indexer by `{domain, stream, index}`. The search handler embeds the query text using the specified encoder, searches the corresponding dimension table filtered by `index_encoders.id`, and returns results. This keeps search fast and focused.

**Decision: Search returns event IDs only**
The search response includes event IDs and plugin-provided metadata. The event ID is the event that produced the embedding — the stored mutation version, uniform with the views framework's entity version. The client fetches full event bodies from pgcqrs separately if needed. This keeps the vector store focused on search and avoids duplicating event data.

**Decision: Deletion handling deferred**
PGCQRS core does not support event deletion. When/if it does, a `HandleDelete(identity)` callback can be added to the plugin interface. For now, the indexer only handles event creates.

**Decision: Consume the shipped Wire interface (WaitForLock)**
The indexer framework consumes the shipped `indexer.Wire[L Lock]` interface: `WaitForLock(ctx, domain, stream, consumer, holder, ttl) (L, int64, time.Duration, error)` — one call that blocks until the lock is available and returns the lock handle, the stored consumer position, and the server-derived heartbeat interval. This preserves bidi-stream heartbeating on gRPC (the lock handle is a `*v1.KeepAlive` stream) while letting the memory transport use `*v1.MemoryLock`. The earlier two-operation shape this design described (`TryAcquire` then `NewKeepAlive`) was superseded by `WaitForLock` when the pump foundation shipped.

**Decision: Pump foundation gains an additive consumer-name option**
The shipped pump passes the holder string for both the consumer and holder arguments of `WaitForLock`, so a distinct lock partition cannot be expressed. This change adds an additive option to `indexer.Pump` (e.g. `WithConsumer(name)`) that sets the consumer name explicitly; when unset, the pump keeps today's consumer==holder behavior so existing callers are unaffected. The embedding framework always sets it to the derived `{domain, stream, index}` consumer name.

**Decision: Fix the views holder/consumer conflation in this change**
The same conflation is a live footgun in the views client: `views.WithHolder("pod-7")` documents itself as a holder label but currently changes the lock partition and resets the consumer position (the pump receives the holder string for both roles), while the views spec already requires the opposite — consumer name defaults to the projection name with a `ConsumerName` override (which was never implemented). This change fixes views as part of the foundation amendment: `views` `buildPump` pins the consumer name (projection name, or the now-implemented `ConsumerName` override), making `WithHolder` label-only and conforming the implementation to the views spec. Decided 2026-11-19: folded into this change rather than spun out, so the additive option and its one consumer land in the same review and implementation pass.

**Decision: Memory and gRPC transports are consumed as shipped**
The memory transport's lock and wire support (`v1.MemoryWire` returning `*v1.MemoryLock`) and the gRPC adapter's (`v1.GrpcWire` returning `*v1.KeepAlive`) shipped with the archived `consumer-locks` and `pump-resilience` changes. Both satisfy `indexer.Wire[L]`. No transport expansion is part of this change.

**Decision: Use Watch for event streaming**
The pump builds a `query2.Query` from the embedding `Indexer` adapter with `After(lockPosition)` and watches it: `Watch.TickWithID` handles replay of existing events and transitions to live streaming automatically. A dedup guard skips events at or below the resumed position. This is inherited from the shared pump.

**Decision: Position advances after each event, piggybacked on heartbeats**
Position tracks the last fully processed event ID. The shared pump advances its position after each event's handlers complete (including the vector store write) and reports it on the next heartbeat; a local dedup guard skips events at or below the position, and a heartbeat conflict reconciles the position from the server. The position therefore reflects what has been fully processed, not just received.

**Decision: Plugin errors follow handler-error semantics**
If the plugin returns an error from `HandleEvent`, the embedding adapter propagates it as a query2 handler error. Errors implementing `indexer.HandlerError` with `Recoverable() == true` (e.g., `*indexer.RecoverableError`) cause the pump to release, back off, and re-acquire the lock, resuming from the stored position; any other error fails the pump and returns to the caller. The plugin controls the semantics; the framework does not skip events.

**Decision: Heartbeat interval comes from the lock grant; TTL is configurable**
`WaitForLock` returns the server-derived heartbeat interval, which the pump clamps to never exceed the configured lock TTL (`indexer.WithTTL` option). The watch tick timeout is 90% of that interval: when no event arrives within it the pump sends a proactive heartbeat, and event-driven heartbeats piggyback the position otherwise.

## Schema

### Tables

```sql
-- Indexes: {domain, stream, name} tuple
CREATE TABLE indexes (
    id          BIGSERIAL PRIMARY KEY,
    domain      TEXT NOT NULL,
    stream      TEXT NOT NULL,
    name        TEXT NOT NULL,
    created_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(domain, stream, name)
);

-- Encoders: minimal registry (name only)
CREATE TABLE encoders (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    created_at  TIMESTAMPTZ DEFAULT now()
);

-- Index-Encoder join: the four-part relationship
CREATE TABLE index_encoders (
    id          BIGSERIAL PRIMARY KEY,
    index_id    BIGINT REFERENCES indexes(id) ON DELETE CASCADE,
    encoder_id  BIGINT REFERENCES encoders(id) ON DELETE CASCADE,
    created_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_id, encoder_id)
);

-- Dimension tables (384 example, repeat for 768, 1024, 2560, 4096)
CREATE TABLE embedded_documents_384 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    identity            TEXT NOT NULL,
    event_id            BIGINT NOT NULL,
    text                TEXT NOT NULL,
    metadata            JSONB DEFAULT '{}',
    created_at          TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_encoder_id, identity)
);

CREATE TABLE embedded_vectors_384 (
    id                  BIGSERIAL PRIMARY KEY,
    index_encoder_id    BIGINT REFERENCES index_encoders(id) ON DELETE CASCADE,
    document_id         BIGINT REFERENCES embedded_documents_384(id) ON DELETE CASCADE,
    vector              vector(384) NOT NULL,
    created_at          TIMESTAMPTZ DEFAULT now()
);

CREATE INDEX ON embedded_vectors_384 USING vchordrq (vector vector_l2_ops);
```

> **Conformance notes (2026-11-19 review):**
> - Search results SHALL carry the originating event's ID (see the
>   `Search returns matching events` requirement). The documents tables need an
>   `event_id` column captured from the event envelope at write time; search
>   then selects `ed.event_id` instead of a vector-row primary key. Migration
>   000005 is amended in place (decided 2026-11-19: nothing has shipped, so no
>   follow-up migration is needed).
> - `UNIQUE(index_encoder_id, identity)` stays: the store follows the views
>   framework's current-state model (one current embedding per identity per
>   index/encoder; Append upserts, Replace converges with Append, Delete
>   removes immediately — decided 2026-11-19). The store's append path must
>   therefore write with `ON CONFLICT ... DO UPDATE` rather than a plain
>   INSERT; the spec's former multi-embedding text has been amended to match.

### Down Migrations

Down migrations drop everything: dimension tables, `index_encoders`, `encoders`, `indexes`, extensions. No data preservation on downgrade.

## Risks / Trade-offs

- [Risk] Plugin projection state is lost on restart → Mitigation: replay from Watch with afterID rebuilds state. This is the intended design.
- [Risk] Embedder API rate limits or failures stall the consumer loop → Mitigation: the plugin returns an error; recoverable errors (`indexer.RecoverableError`) release the lock and re-acquire with backoff, resuming from the stored position, while non-recoverable errors fail the pump and return to the caller.
- [Risk] VectorChord requires PostgreSQL connection separate from pgcqrs → Mitigation: the framework accepts a separate `*pgxpool.Pool` for the vector store. This is explicit in the constructor.
- [Risk] Large embeddings (4096D) require significant storage → Mitigation: pre-dimensioned tables make the dimension choice visible. The user picks the encoder matching their cost/quality trade-off.
- [Risk] Position advances before vector store write confirms → Mitigation: the pump advances position after event processing (including the vector store write) and reports it on the next heartbeat. A crash between processing and position update causes re-delivery on restart (at-least-once delivery, exactly-once observable processing via latest-wins upsert).
- [Risk] Multiple indexers sharing a database could cause contention → Mitigation: normalized schema with foreign keys provides clean partitioning. VectorChord handles concurrent writes. Consumer locks prevent duplicate pumps.
- [Risk] Search requires encoder availability for query embedding → Mitigation: plugin implements `EmbedQuery` method. Search handler calls plugin directly. No separate encoder registry needed.
- [Risk] Plugin provides incorrect vector length → Mitigation: the framework does not validate against a declared encoder dimension. A length with no dimension table (only 384/768/1024/2560/4096 exist) fails the write with a clear error; a wrong-but-supported length stores successfully and yields incorrect search results — a plugin bug, not a framework bug.

## Open Questions

- ~~Should the framework support multiple indexes per stream (different encoders, different extractors)?~~ **Decided:** Yes — multiple encoders per indexer are supported. Each `EmbedAction` specifies which encoder produced the vector. Search targets a specific encoder.

- ~~Heartbeat timing defaults?~~ **Decided:** `WaitForLock` returns the server-derived heartbeat interval (clamped to the configured TTL); the pump uses a 90% watch-timeout margin and heartbeats proactively when idle. TTL configurable via the Option pattern.

- ~~Who owns the VectorChord database schema?~~ **Decided:** Framework owns it via embedded SQL migrations. User does not create DDL manually. Migrator applied on deploy.

- ~~How are encoders registered?~~ **Decided:** Auto-registration on first use. No pre-defined list. Encoder name included in each `EmbedAction` for journaling.

- ~~Can multiple pumps process the same index concurrently?~~ **Decided:** No. Consumer locks prevent this. Consumer name encodes the full `{domain, stream, index}` triple.

- ~~How does the search service embed queries?~~ **Decided:** Plugin implements `EmbedQuery(ctx, text, encoderName)`. Search handler calls plugin directly. No separate encoder registry.

- ~~Should the encoders table store dimension?~~ **Decided:** No. Dimension is implied by vector length at write time. Client specifies dimension at search time.

- ~~Should the encoders table store config?~~ **Decided:** No. Plugin manages its own encoder configuration. Framework only journals encoder names.

## Review Findings

### Query2: OnID + After semantics (confusion noted)

During review, confusion arose about combining `OnID` and `After` in query2:

- `OnID(42)` = "I want this specific event"
- `After(50)` = "I want events after this position"

These are fundamentally different operations. The server-side code correctly ignores `afterID` for `OnID` clauses — explicit ID lookups shouldn't be filtered by position. If you want both specific events AND events after a position, you need two separate queries.

**Intent:** The proto (`QueryIn`) is frozen/deprecated. The query2 package defines expectations. query2 currently allows combining `OnID` and `After`, which silently ignores `After` for `OnID` — this is confusing and should be addressed.

**Decision:** Document that `After` does not apply to `OnID` queries. Do not error when both are set.

**Status (2026-11-19):** documented in the `query2` package docs (`query.go`, `query2.go`). A test verifying the documented interplay remains open (see tasks).
