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

**Decision: Domain-oriented file layout (no `types.go`)**
The rebuilt package adopts the views framework's file-naming ideology: every file is named for its domain concept and responsibility, never a generic bucket. The indexer tree already works this way — `views/` names every file for its concept (`handler.go`, `reduce_context.go`, `result.go`, `pgstore.go`, `doc.go`) and no `types.go` exists anywhere else under `pkg/indexer` — so embedding conforms rather than invents. Target layout, with the views parallel in parentheses: `plugin.go` — the extension point (`Plugin` interface + `Specification`, split out of `types.go`); `event.go` — the `Event` handed to `HandleEvent` (`reduce_context.go`); `actions.go` — the `EmbedAction` return vocabulary (`result.go`); `indexer.go` — the `Indexer` adapter replacing the `pump.go` stub (`views/indexer.go`); `store.go` — the `Store` abstraction + `SearchResult` (`store.go`); `pgstore.go` — `PostgresStore` + `execInTx` + SQL, split out of today's `store.go` (`pgstore.go`); `doc.go` — package documentation, replacing the package comment that currently lives on `migrator.go` and describes only migrations (`doc.go`); `migrator.go` and `migrations/` unchanged. Future files follow the same ideology: `memory_store.go` for the in-memory test backend (`memory.go`), `search_service.go` for the gRPC search service. Decided 2026-11-20: the layout lands with the task 2.1 rebuild — files are created under their new names rather than renamed afterward, so no separate rename pass churns history.

**Decision: Specification kinds drive the query; domains are a dispatch guard**
`Specification.Kinds` selects which events reach the plugin: the Indexer adapter registers query2 handlers for exactly the declared kinds. `Specification.Domains` is a guard, not a fan-out: the pump is inherently scoped to one `(domain, stream)` partition, so when a plugin declares a non-empty domain list the adapter skips (does not dispatch) events from partitions outside that list — protecting a plugin from being wired to a partition it did not ask for. Guard-skipped partitions write nothing to the vector store — no actions and no position record — so a miswired pump leaves no index trace and searches against that index fail as not-found. An empty list means every domain the host runs the pump for. The framework never spawns pumps across domains itself; the host's binary decides which partitions to run.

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

**Decision: Every action is scoped to one (index, encoder, identity) grain**
Append, Replace, and Delete each name an encoder and operate only within that (index, encoder) scope — the same grain as the store's `UNIQUE(index_encoder_id, identity)`. Replace swaps the identity's embedding under the named encoder only; Delete removes the identity's embedding under the named encoder only; neither touches the identity's embeddings under other encoders. Two encoders may share a dimension table (two distinct 384D encoders both write `embedded_vectors_384`) — they are separate `index_encoders` rows and never overwrite each other. N embeddings under a single (index, encoder, identity) are rejected outright: a deterministic encoder given the same input adds nothing, so reusing one encoding twice is meaningless — the 2026-11-19 single-current-embedding model stands. Identity-wide removal composes from one delete per encoder the plugin uses, which the plugin can do because it maintains its own state (see the plugin-state decision). The plural type names (`ReplaceEmbeddings`, `DeleteEmbeddings`) and the "removes all embeddings for the identity" doc comments are fossils of the pre-amendment multi-embedding sketch; the stale comments are corrected in the `actions.go` rewrite (task 2.1). Decided 2026-11-20.

**Decision: Consistency model is uniform with the views framework**
The vector store follows the views framework's current-state model rather than a version-history model: exactly one current embedding per (index, encoder, identity), atomic latest-wins writes, immediate deletes (no tombstones), and no background vacuum. Each stored embedding records the event ID that produced it — the mutation version, analogous to `views.Entity.Version` — and search results carry it. The search response reports the consumer position (`last_indexed_event_id`, read from the vector store's per-index `positions` record — decided 2026-11-20, superseding the transport `GetPosition` mechanism) — analogous to the views projection version. Clients judge staleness from these, exactly as views clients do with `After`/`version` awareness. An earlier sketch of this design considered versioned rows with a retention horizon (tombstones, as-of reads, a vacuum job pruning by age or count); it was rejected in favor of uniformity with the shipped, specced views semantics. Deeper read constraints (an `After`/`UntilVersion` analog on search) can follow the views pattern if a concrete use case demands them; they are not part of this change.

**Decision: Event ID reaches the store as an explicit parameter, following the views adapter shape**
The store write path needs the originating event's ID: it is the stored mutation version — the event ID is the join point enabling read-after semantics, letting clients compare their own last-seen event against what the index reports (per-entity `event_id` in results, `last_indexed_event_id` in search responses). The schema conformance notes record what the column is for; this decision records how it travels. The mechanism is the views adapter's: `views.Indexer` passes the envelope ID alongside the handler's result (`store.Persist(ctx, result, e.ID)`), keeping the handler's vocabulary free of framework bookkeeping. The embedding `Indexer` adapter does the same — the store write API gains an `eventID` parameter, applied to every action the adapter dispatches; the `EmbedAction` types do not carry it. Actions remain the plugin's vocabulary for *what* changed; the event ID is the framework's record of *which event produced it* — the same separation views maintains between `ReduceResult` and its `eventID` parameter. Decided 2026-11-20.

**Decision: The vector store owns the consumer position (store-owned lag reporting)**
Views reports lag by asking the store, never the pump: `Persist` records the position per processed event (`writePosition`) and any reader gets it via `Version()` — correct on any replica, since reads never touch the pump's in-memory tracker. Embedding's authority is split (vectors in VectorChord, position in pgcqrs), so views' answer adapts as a `positions` table in the VectorChord schema: the store write path upserts the per-index position once per processed event — including events that produced no actions, mirroring views' per-event persist — and, because `positions.index_id` references `indexes(id)`, first ensures the target `indexes` row exists within the same transaction (a stream whose first processed events produce no actions would otherwise violate the FK before any action-bearing write creates the row; see the schema conformance notes) — and search reads `last_indexed_event_id` from the same database it is already querying. This is topology-proof: the `EmbedQuery` requirement puts the search service on every replica (anywhere the plugin is), while only the lock holder has a live pump tracker (non-holders block in `WaitForLock`, so an in-process accessor would report garbage there) — rejected. A transport `GetPosition` round-trip (the 2026-11-19 mechanism) is also superseded: heartbeat-stale and a cross-system hop per search. Dual-tracking is precedented — views heartbeats the position to pgcqrs for pump resume while writing the store version for reads; here the pgcqrs consumer position remains authoritative for lock resume and dedup, and the vector store's copy serves read semantics. Future direction noted 2026-11-20: richer optimistic-locking semantics (version-gated reads across multiple nodes) can build on the store-owned position record when a concrete use case demands them; out of scope for this change. Decided 2026-11-20.

**Decision: Framework owns the schema via embedded SQL migrations**
The framework owns the VectorChord database schema. Migrations are embedded in the framework binary using `//go:embed` and applied via `golang-migrate` (matching the pgcqrs migrator pattern). The user does not create DDL manually. Down migrations unwind everything (drop tables, indexes, extensions).

**Decision: Vector schema ships as a `vector` subcommand of the repo migrator**
The operator-facing surface is `./migrator vector` in this repo's `cmd/migrator`, completing the existing deploy ritual (`./migrator primary` for the pgcqrs schema, `./migrator vector` for the VectorChord schema). The vector DB URL is supplied via flag or environment variable — not the service's `CFG_PRIMARY` config, since the VectorChord database is host-side infrastructure and the service config schema does not grow a vector field. `MigrateVectorDB(ctx, dbURL)` is internal plumbing beneath the subcommand — a public symbol for in-module callers, but not advertised product surface (decided 2026-11-20: not all public Go APIs are product; the command users run is). It delegates to the shared internal runner (see the internal-helper decision). Deploy runs the subcommand before the indexer starts; verification is implicit — if the migrations apply, the schema is valid. Local dev follows the repo's dependency-stack pattern: `deploy/docker-compose/dependencies.yaml` gains a second PostgreSQL service running the pinned vchord image — a separate instance from `pg18`, per the separate-database requirement — so `./migrator vector` and the embedding example have a standing local target (task 3.15). Roles split by credential (decided 2026-11-21): migration 000001's `CREATE EXTENSION` requires the container superuser, so the dev stack's migrator invocations pass the superuser DSN via the `--url` flag only; `PGCQRS_VECTOR_POSTGRES_URL` stays the app-user runtime DSN consumed by hosts — that user holds runtime DML only (granted via `ALTER DEFAULT PRIVILEGES` on the superuser's future tables and sequences, database owned by the superuser so the app user has no DDL), so hosts never hold DDL credentials. Decided 2026-11-21.

**Decision: Migration runs go through one internal helper**
Four call sites inline the same golang-migrate setup — `MigratePrimary`, `MigratePrimaryVersion`, `MigratePrimaryDown` (`internal/migrator`) and `MigrateVectorDB` (embedding) — and they have already drifted: the internal functions attach a logger while the embedding wrapper prints nothing, both compare errors stringly (`err.Error() != "no change"` instead of `errors.Is(err, migrate.ErrNoChange)`), and `MigratePrimaryVersion` misuses the `no change` comparison for `Version()` (which returns `migrate.ErrNilVersion`, not a change result) — a latent bug. This change extracts the setup into one helper in `internal/migrator` (embed.FS-backed source, pgx destination, `Up`/`Version`/`Steps` operations, `ErrNoChange` via `errors.Is`, correct `ErrNilVersion` handling, Close-error joining per repo convention); the three internal functions collapse onto it, and `MigrateVectorDB` remains the public thin wrapper delegating to it — `pkg/` importing `internal/` within the same module is established practice (`pkg/v1` already does), and the public signature leaks nothing. Decided 2026-11-20: carried in this change rather than spun out — the embedding migrator is already in scope (section 3), so the extraction lands in the same review. Future direction noted 2026-11-20: golang-migrate may eventually be replaced by a purpose-built, cleaner migrator; the helper localizes that swap to one package.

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

**Decision: Similarity is cosine; score is similarity, higher is better**
Vector search ranks by cosine similarity — operator `<=>`, index operator class `vector_cosine_ops` — not Euclidean distance. Text embeddings are conventionally compared by cosine, and plugin-provided vectors cannot be assumed normalized, so L2 would skew rankings for any encoder that does not normalize. `score` in results is therefore a similarity where higher is more similar, and `min_score` is a minimum-similarity threshold excluding results with `score` below it. Note the store converts before returning: pgvector's `<=>` operator (VectorChord is operator-compatible) yields cosine *distance*, so the store reports `score = 1 - distance` to satisfy the higher-is-better contract. The operator-class change folds into the migration 000005 amendment already in flight (task 3.9) — nothing has shipped, so no follow-up migration is needed. Decided 2026-11-21.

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
The same conflation is a live footgun in the views client: `views.WithHolder("pod-7")` documents itself as a holder label but currently changes the lock partition and resets the consumer position (the pump receives the holder string for both roles), while the views spec already requires the opposite — consumer name defaults to the projection name with a `ConsumerName` override. That override exists (`views.ConsumerName`) and even takes effect today, but only by riding the conflated holder path: it sets the holder, which the pump passes as the consumer, so it moves the lock partition along with the label. What was never implemented is the independence. This change fixes views as part of the foundation amendment: `views` `buildPump` pins the consumer name (`proj.consumerName`, which defaults to the domain — the existing `ConsumerName` override applies; the projection-name storage identity is a separate concept and must not drive the lock partition), making `WithHolder` label-only and conforming the implementation to the views spec. Decided 2026-11-19: folded into this change rather than spun out, so the additive option and its one consumer land in the same review and implementation pass.

**Decision: Correct the superseded pump requirement in the views spec**
The main views spec's `Pump drives the event processing loop` requirement still describes the pre-foundation wire — `Wire.TryAcquire` then `Wire.GetPosition` as two operations, and outright pump failure on handler errors or lock loss. None of that matches the shipped pump: `WaitForLock` grants the lock, stored position, and heartbeat interval in one call; recoverable handler errors and lock loss release, back off, and re-acquire; heartbeat conflicts reconcile the position from the server. The drift is fallout from the `consumer-locks`/`pump-resilience` archives not updating the views spec. Corrected via this change's views delta rather than a standalone hygiene change — same precedent as the holder/consumer fold-in above: the change already modifies this spec, and the corrected text describes the foundation this change builds on (scenarios verified against `pkg/indexer/pump.go`). The delta syncs into the main spec at archive. Decided 2026-11-21.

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

**Decision: Traces and metrics are objectives of this change**
The framework instruments its own path, not just the inherited pump. Spans: per-event dispatch (plugin `HandleEvent` invocation and application of returned actions), store operations (write/search/delete), search request handling, and migrator runs — following the repo's package-level tracer pattern so embedding spans compose with the pump foundation's. Metrics: events processed, embedding actions applied by type, store write failures, and search requests served (successes and failures), attributed to the consumer name derived from `{domain, stream, index}` so per-index series are distinguishable; pump-foundation metrics (state transitions, lock loss, watch failures, heartbeats) are inherited as-is from the shared pump. Trace coverage is verified by code evidence (spans present at the decided sites), not by span-asserting tests — decided 2026-11-21: spans are diagnostics, and asserting on them couples tests to incidental structure (span names, attributes) the same way log-line assertions do, with little defect-detection value. Decided 2026-11-20.

**Decision: Host-experience parity with the views framework (phase 2 elegance pass)**
The initial implementation recorded above was built AI-autonomously and missed the host-experience bar: the example binary came out at 397 lines — roughly three times the sibling `view-projection` example — hand-rolling wiring, dispatch, shutdown, and position workarounds the views framework had already solved for its hosts. The cleanup doctrine is now codified in AGENTS.md ("Examples and Host-Facing API Quality"); this decision records the adopt/reject catalog mined from the sibling framework per that doctrine. Decided 2026-11-22.
Adopted — `NewPlugin` construction with typed dispatch: `embedding.OnKind[T](kind, handler)` registers a typed handler per kind (the pattern of `views.OnKind`, `projection.go`), `embedding.OnEncoder(name, fn)` registers the query-embedding function per encoder name (the query-side analog, killing the name-switch in `EmbedQuery`), and `embedding.WithDomains` sets the domain guard; the built plugin derives `Specification().Kinds` from the registered handlers so the host never repeats the kind list. The low-level `Plugin` interface remains the escape hatch; `NewPlugin` builds on it, exactly as `views.NewProjection` builds on raw handlers.
Adopted — one-call wiring: a `v1.LockConnectivity` transport feature (the pattern of `v1.ViewConnectivity`/`ViewFeature`, `transport.go`) declared by the memory and gRPC transports feeds `embedding.With(ctx, sys, index, plugin, store, opts...)`, which resolves the wire (`v1.NewMemoryWire`/`v1.NewGrpcWire`), starts the pump on it, and returns a lifecycle client — the pattern of `views.With`. `With` reuses the existing `PumpOption` set (holder, TTL, slug) rather than inventing a parallel option type; a transport exposing no lock backend fails loudly, mirroring `views.classifyConnectivity`.
Adopted — client lifecycle: the returned `IndexerClient` exposes `WaitForState`, `State`, `Close`, `LastError`, and `Errors` (the pattern of `views.Client`): `Close` cancels the pump context and returns nil, the pump's shutdown `context.Canceled` is absorbed by the wrapper rather than surfaced, and genuine pump failures report through `LastError`/`Errors`. This retires the host-side string comparison of `"context canceled"` (a verification smell the initial implementation committed).
Adopted — memory transport assigns the first event ID 1, matching the gRPC/service convention: today the memory transport hands the first submit ID 0, which collides with the documented `LockResult.Position` semantics ("0 means no position recorded", `lock.go`) and forced the example to burn a warm-up event consuming ID 0. The fix strengthens that documented convention (no event ever has ID 0) and retires the workaround. Five sites in `memory.go`: the packet gains its stored `id`, submit assigns `len(packets)+1`, the by-ID lookups (`GetEvent`, `GetEnvelope`) translate ID to index, and `AllEnvelopes` reports the stored ID.
Consciously rejected — `Store.Get` read-back / a `ReduceContext` analog: phase 1 removed the mutex such a read-back would have justified (the pump serializes `HandleEvent` one-at-a-time and the example's `EmbedQuery` owns no projection state), so plugin-owned in-memory state remains the documented model with no new `Store` interface method. Revisit only if a plugin's query path needs projection state.
Consciously rejected — a `StoreFromEnv` helper: vector-store selection stays host code (the example's named `vectorStore` function); the env-variable convention already mirrors `./migrator vector`'s `PGCQRS_VECTOR_POSTGRES_URL` handling and needs no framework surface.
Consciously rejected (deferred) — an `UntilVersion`-style wait primitive for the embedding framework: the example polls `store.Position` — the framework's own store-owned lag reporting — and the example's poll loop is consciously accepted in the interim. The original trigger ("follow views when a concrete use case demands them") is superseded by the host decision of 2026-11-22: defer the primitive into a holistic cross-center consistency review (see Open Questions), so it lands as an instance of one agreed wait contract rather than a one-off. The adoption analysis is ready when that change set opens: Phase A is the in-process port of `views.Notifier.WaitForVersion` (an `embedding.Notifier` emitted by the Indexer adapter after each `ApplyEvent`, mirroring views/indexer.go's notify hook, exposed as `WaitForPosition`); Phase B is the remote port (`UntilPosition` search-request constraint resolved inside the search service, mirroring views' `UntilVersionConstraint` server-side resolution). The post-phase-2 position semantics (event IDs 1-based, position 0 unambiguously "nothing processed") make the contract clean to specify.
The measurable bar this pass is held to: the example's `main.go` lands around 110 lines with the plugin and toy encoder in sibling files, comparable to `view-projection`'s host experience. Measured outcome (2026-11-22): `main.go` 129 lines (the search demo and store selection also split into their own files, `search.go` and `store.go`), `plugin.go` 106, `encoder.go` 31 — 338 total against the pre-pass 397 single file, with the transport switch, kind/encoder switches, warm-up event, string-compared shutdown, and hand-rolled pump ceremony all gone; `view-projection`'s 146-line total covers less surface (no search service, no position wait, no dual encoders). Revised 2026-11-22 after host review: the production responsibility split was not apparent — the example conflated the producer role with the indexer host and left the position poll's demo-only role unexplained. The clarity pass names the roles in the package doc (producers, indexer host, operator, search clients), makes the producer stand-in a named seam (`seedDemoData`), and documents `waitForPosition` as demo synchronization with the production alternative stated (search-response `lastIndexedEventID`). `main.go` 158 lines, 367 total — the growth is the role documentation itself.

**Decision: Lock release survives shutdown cancellation (systest-found defects, 2026-11-22)**
The first embedding systest (a Close-then-second-instance lock handoff) exposed that the documented "releases the lock on shutdown" behavior was false in the shared pump foundation, two ways. First, the pump's deferred `lock.Release(ctx)` ran on the already-canceled shutdown context, so any wire honoring `ctx.Done` (memory's simulated network; gRPC call contexts) never executed the release and the lock lingered a full TTL — every indexer restart blocked its successor up to 30s. The release now rides `context.WithoutCancel` with a short timeout. Second, on gRPC the keepalive bidi stream — the channel heartbeats and the release ride — was opened on the acquiring context, so cancellation tore it down before the release could land; the stream is a session handle, not a single RPC, and now outlives the acquiring context, with `Release` closing it via `CloseSend` (acquisition waits still abort on cancel). Both are corrections to documented semantics rather than new design; the regression gates are `TestPumpReleasesLockOnShutdown` and the embedding systest's handoff leg, which now completes in tens of milliseconds over both wires.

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

-- Positions: the vector store's per-index consumer position record,
-- upserted once per processed event; read by search for lag reporting.
CREATE TABLE positions (
    id          BIGSERIAL PRIMARY KEY,
    index_id    BIGINT NOT NULL REFERENCES indexes(id) ON DELETE CASCADE,
    position    BIGINT NOT NULL,
    updated_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_id)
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

CREATE INDEX ON embedded_vectors_384 USING vchordrq (vector vector_cosine_ops);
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
> - `positions` (decided 2026-11-20): the vector store owns the per-index
>   consumer position for lag reporting — upserted once per processed event in
>   the same transaction as the event's actions (zero-action events included,
>   mirroring views' per-event persist), read by search for
>   `last_indexed_event_id`. New migration 000006; nothing has shipped, so no
>   earlier migration is amended.
> - The per-event position upsert (task 4.6) must ensure the target `indexes`
>   row exists in the same transaction: `positions.index_id` references
>   `indexes(id)`, and a stream whose first processed events produce no actions
>   would otherwise violate the FK before any action-bearing write creates the
>   row. The `indexes` row therefore appears on the first processed event, not
>   only on the first write; `encoders` and `index_encoders` rows still appear
>   only on the first action-bearing write.

### Down Migrations

Down migrations drop everything: dimension tables, `positions`, `index_encoders`, `encoders`, `indexes`, extensions. No data preservation on downgrade.

## Risks / Trade-offs

- [Risk] Plugin projection state is lost on restart → Mitigation: replay from Watch with afterID rebuilds state. This is the intended design.
- [Risk] Embedder API rate limits or failures stall the consumer loop → Mitigation: the plugin returns an error; recoverable errors (`indexer.RecoverableError`) release the lock and re-acquire with backoff, resuming from the stored position, while non-recoverable errors fail the pump and return to the caller.
- [Risk] VectorChord requires PostgreSQL connection separate from pgcqrs → Mitigation: the framework accepts a separate `*pgxpool.Pool` for the vector store. This is explicit in the constructor.
- [Risk] VectorChord test and local-dev infrastructure requires a non-stock image — migration 000001 creates the `vchord` extension, which stock postgres images lack → Mitigation: pinned image `tensorchord/vchord-postgres:pg18-v1.1.1` (official-image base, pg18 matching the repo baseline, x86_64 + aarch64) for testcontainers and local dev. Decided 2026-11-21.
- [Risk] Large embeddings (4096D) require significant storage → Mitigation: pre-dimensioned tables make the dimension choice visible. The user picks the encoder matching their cost/quality trade-off.
- [Risk] A crash between a completed event and the next position report causes re-delivery → Mitigation: position never leads the store — the pump advances it only after each event's handlers complete (including the vector store write), and the store's per-index position record commits in the same transaction as the event's actions (decided 2026-11-20), so reported lag can never overstate what is indexed. A crash in the heartbeat window resumes from the last reported position and re-delivers the event: at-least-once delivery, exactly-once observable processing via latest-wins upsert (the replay-is-idempotent guarantee). The residual, stated plainly: side effects beyond returned actions re-fire on redelivery — plugins must keep their observable effects within returned actions and be deterministic across redelivery, which the replay-is-idempotent guarantee already assumes.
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

- Cross-center consistency of wait and lag reporting (open — deferred by host decision 2026-11-22 to a later change set): the system's centers of computation evolved their read-progress/wait semantics independently. The pgcqrs primary (Postgres event store) exposes consumer positions via transports and push via query2 watches; the views framework puts lag authority in the store (projection versions), with in-process notifier push (`Notifier.WaitForVersion`) and remote waits resolved server-side (`UntilVersionConstraint`); the embedding framework puts lag authority in the VectorChord store's per-index position record but has no wait primitive at all — readers poll; the shared pump foundation exposes only its state machine (`WaitForState`) and the blocking `WaitForLock`, never its progress. The review should enumerate, per center: where lag authority lives, which waits are push vs poll vs constraint-propagated, which are in-process-only vs wire-capable, and what the user-visible vocabulary is (`WaitForState`, `WaitForLock`, `UntilVersion`, a future `UntilPosition`). Its output is one consistent wait contract with naming, plus adopt/retire decisions per center — the embedding primitive (Phase A/B analysis above) then lands as an instance of that contract.

## Review Findings

### Query2: OnID + After semantics (confusion noted)

During review, confusion arose about combining `OnID` and `After` in query2:

- `OnID(42)` = "I want this specific event"
- `After(50)` = "I want events after this position"

These are fundamentally different operations. The server-side code correctly ignores `afterID` for `OnID` clauses — explicit ID lookups shouldn't be filtered by position. If you want both specific events AND events after a position, you need two separate queries.

**Intent:** The proto (`QueryIn`) is frozen/deprecated. The query2 package defines expectations. query2 currently allows combining `OnID` and `After`, which silently ignores `After` for `OnID` — this is confusing and should be addressed.

**Decision:** Document that `After` does not apply to `OnID` queries. Do not error when both are set.

**Status (2026-11-19):** documented in the `query2` package docs (`query.go`, `query2.go`). A test verifying the documented interplay remains open (see tasks).
