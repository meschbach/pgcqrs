# embedding-indexer-framework Specification

## Purpose
TBD - created by archiving change semantic-search-indexer. Update Purpose after archive.

## Requirements
### Requirement: Plugin can declare event interest
The plugin SHALL provide a specification of which events it wants to process, including which domains and which event kinds. Kind interest SHALL select which events are dispatched to the plugin. Domain interest SHALL act as a guard: when a non-empty domain list is declared, events from partitions outside the list SHALL NOT be dispatched; an empty list SHALL match every domain the pump serves. The framework SHALL NOT spawn pumps across domains itself.

#### Scenario: Plugin declares interest in specific kinds
- **WHEN** a plugin specifies interest in domain "incidents", kind "IncidentCreated"
- **THEN** the framework only invokes HandleEvent for events matching those criteria

#### Scenario: Domain guard skips undeclared domains
- **GIVEN** a plugin declaring interest in domain "incidents" only
- **WHEN** the host runs a pump for the same plugin on a "billing" partition
- **THEN** HandleEvent is not invoked for "billing" events

### Requirement: Plugin receives events in order
The framework SHALL deliver events to the plugin in the order they were stored in the stream, one at a time.

#### Scenario: Events delivered sequentially
- **GIVEN** a stream with events at IDs [100, 101, 102]
- **WHEN** the framework replays from position 99
- **THEN** HandleEvent is called in order for events 100, 101, 102

### Requirement: Plugin provides pre-computed vectors
The plugin SHALL invoke its own encoder and provide the resulting vector in each EmbedAction. The framework SHALL NOT embed text during indexing. The framework SHALL NOT validate the vector against an encoder's declared dimension. The EmbedAction SHALL include an `Encoder` name field for journaling purposes.

#### Scenario: Plugin provides vector in AppendEmbedding
- **WHEN** HandleEvent returns AppendEmbedding with encoder="bge-small", identity="incident-42", vector=[0.12, -0.34, ...], text="critical failure in auth", metadata={"severity":"high"}
- **THEN** the framework stores the vector row linked to the identity and journals the encoder name

#### Scenario: Framework does not validate vector against a declared encoder dimension
- **WHEN** HandleEvent returns AppendEmbedding with a vector whose length matches one of the dimension tables
- **THEN** the framework writes to the dimension table matching the vector length without validating it against any encoder-declared dimension

#### Scenario: Unsupported vector length fails the write
- **WHEN** HandleEvent returns AppendEmbedding with a vector length for which no dimension table exists
- **THEN** the store write fails with a clear error (a schema constraint, not a framework validation)

### Requirement: Consistency model is uniform with the views framework
The vector store SHALL follow the views framework's current-state model: exactly one current embedding per identity (per index and encoder), atomic latest-wins writes, immediate deletes (no tombstones), and each stored embedding SHALL record the event ID that produced it (the mutation version). All actions from a single event SHALL apply atomically in one transaction together with that event's position record. There SHALL be no version history, tombstones, or background vacuum.

#### Scenario: Latest write wins
- **GIVEN** identity "incident-42" has an embedding under encoder "bge-small"
- **WHEN** a later event produces a new embedding for the same identity and encoder
- **THEN** the new embedding is the only one visible to subsequent searches

#### Scenario: Replay is idempotent
- **GIVEN** the pump re-delivers an event after a restart
- **WHEN** the plugin returns the same embedding actions for that event
- **THEN** the store's visible state is unchanged (latest-wins upsert of identical content)

#### Scenario: Actions from one event apply atomically
- **WHEN** HandleEvent returns an AppendEmbedding and a DeleteEmbeddings for a single event
- **THEN** both actions and the event's position record commit in one transaction
- **AND** a failure partway through the event applies none of them

### Requirement: Plugin can set an embedding for an identity
The plugin SHALL be able to return an AppendEmbedding action, which sets the embedding for the given identity, atomically overwriting any existing embedding for that identity within the same index and encoder.

#### Scenario: Plugin appends embedding for a new identity
- **WHEN** HandleEvent returns AppendEmbedding with encoder="bge-small", identity="incident-42", vector=[...], text="critical failure in auth", metadata={"severity":"high"}
- **THEN** the framework stores the vector row linked to the identity, tagged with the originating event ID

#### Scenario: Plugin appends an embedding for an existing identity
- **GIVEN** identity "incident-42" already has an embedding under encoder "bge-small"
- **WHEN** HandleEvent returns a new AppendEmbedding for the same identity and encoder
- **THEN** the previous embedding is atomically replaced by the new one

### Requirement: Plugin can replace embeddings for an identity
The plugin SHALL be able to return a ReplaceEmbeddings action, which atomically removes any existing embedding for the given identity within the same index and encoder and stores the new one. Under the single-current-embedding model this converges with AppendEmbedding for existing identities. The action SHALL NOT affect the identity's embeddings under other encoders.

#### Scenario: Plugin replaces the embedding for an entity
- **GIVEN** identity "incident-42" has an existing embedding under encoder "bge-small"
- **WHEN** HandleEvent returns ReplaceEmbeddings with encoder="bge-small", identity="incident-42", vector=[...], text="updated description"
- **THEN** the previous embedding is removed and the new one is stored, atomically

#### Scenario: Replace leaves other encoders untouched
- **GIVEN** identity "incident-42" has embeddings under encoder "bge-small" and encoder "bge-large"
- **WHEN** HandleEvent returns ReplaceEmbeddings with encoder="bge-small", identity="incident-42", vector=[...]
- **THEN** the bge-small embedding is replaced and the bge-large embedding is unchanged

### Requirement: Plugin can delete embeddings for an identity
The plugin SHALL be able to return a DeleteEmbeddings action, which removes the embedding for the given identity within the same index and encoder immediately — no tombstone, matching the views framework's delete semantics. The action SHALL NOT affect the identity's embeddings under other encoders; identity-wide removal composes from one delete per encoder the plugin uses.

#### Scenario: Plugin deletes the embedding for an entity
- **GIVEN** identity "incident-42" has an existing embedding under encoder "bge-small"
- **WHEN** HandleEvent returns DeleteEmbeddings with encoder="bge-small", identity="incident-42"
- **THEN** the framework removes the bge-small embedding for identity "incident-42"; subsequent searches under encoder "bge-small" do not return it

#### Scenario: Delete leaves other encoders untouched
- **GIVEN** identity "incident-42" has embeddings under encoder "bge-small" and encoder "bge-large"
- **WHEN** HandleEvent returns DeleteEmbeddings with encoder="bge-small", identity="incident-42"
- **THEN** the bge-small embedding is removed and the bge-large embedding remains searchable

#### Scenario: Identity-wide removal composes from per-encoder deletes
- **GIVEN** identity "incident-42" has embeddings under encoders "bge-small" and "bge-large"
- **WHEN** HandleEvent returns DeleteEmbeddings for ("bge-small", "incident-42") and ("bge-large", "incident-42")
- **THEN** no embedding for identity "incident-42" remains searchable under any encoder

### Requirement: Framework owns database schema via migrations
The framework SHALL own the VectorChord database schema. Migrations SHALL be embedded in the framework binary and applied via `golang-migrate`. The user SHALL NOT create DDL manually. Down migrations SHALL unwind everything (drop tables, indexes, extensions).

#### Scenario: Migrator applies schema on deploy
- **WHEN** the user runs the migrator subcommand with a VectorChord DB URL
- **THEN** the framework applies all migrations, creating extensions, tables, and VectorChord indexes

#### Scenario: Migrator is idempotent
- **WHEN** the migrator is run and schema is already at the latest version
- **THEN** the migrator reports "no change" and exits successfully

#### Scenario: Down migration unwinds everything
- **WHEN** the user runs the down migration
- **THEN** all tables, indexes, and extensions are dropped

### Requirement: Normalized schema with join tables
The database SHALL use a normalized schema: `indexes` (domain, stream, name), `encoders` (name only), `index_encoders` (join table), and dimension tables (`embedded_documents_{N}`, `embedded_vectors_{N}`) referencing the join table.

#### Scenario: Indexes table stores index identity
- **WHEN** the framework writes an embedding for domain="prod", stream="events", index="semantic"
- **THEN** a row exists in `indexes` with domain="prod", stream="events", name="semantic"

#### Scenario: Encoders table stores encoder names
- **WHEN** the framework encounters encoder name "bge-small" for the first time
- **THEN** a row exists in `encoders` with name="bge-small"

#### Scenario: Join table links index to encoder
- **WHEN** the framework writes an embedding for index "prod.events.semantic" with encoder "bge-small"
- **THEN** a row exists in `index_encoders` linking the index to the encoder

#### Scenario: Dimension tables reference join table
- **WHEN** the framework writes a vector for a 384D encoder
- **THEN** the vector row in `embedded_vectors_384` references `index_encoders(id)` via `index_encoder_id`

### Requirement: Encoder auto-registration on first use
The framework SHALL auto-register encoders in the `encoders` table when they are first encountered in an EmbedAction. No pre-defined list of encoders is required. The `encoders` table SHALL store only `id`, `name`, and `created_at` — no dimension or config columns.

#### Scenario: First use of encoder registers it
- **WHEN** the framework receives an EmbedAction with encoder="bge-small" for the first time
- **THEN** the framework inserts a row into `encoders` with name="bge-small"

#### Scenario: Subsequent use does not re-register
- **GIVEN** encoder "bge-small" is already registered
- **WHEN** the framework receives another EmbedAction with encoder="bge-small"
- **THEN** no insert occurs (encoder already registered)

### Requirement: Multiple encoders per indexer
An indexer instance SHALL support multiple encoders concurrently. Each EmbedAction SHALL specify which encoder produced the vector. The framework SHALL write to the appropriate dimension table based on the vector length.

#### Scenario: Indexer uses multiple encoders
- **WHEN** a plugin returns AppendEmbedding with encoder="bge-small" (384D vector) and AppendEmbedding with encoder="bge-large" (1024D vector)
- **THEN** the framework writes to `embedded_vectors_384` for the first action and `embedded_vectors_1024` for the second

#### Scenario: Two encoders sharing a dimension table stay distinct
- **GIVEN** a plugin using two distinct 384D encoders, "bge-small" and "minilm"
- **WHEN** HandleEvent returns AppendEmbedding with encoder="bge-small" and AppendEmbedding with encoder="minilm" for the same identity
- **THEN** both vectors live in `embedded_vectors_384` under distinct `index_encoders` entries — neither overwrites the other

### Requirement: Index is implicit (created on first write)
No validation or pre-creation of indexes SHALL be required by the framework. The index SHALL exist once data is written to the vector store. Search SHALL work once there is something to search.

#### Scenario: First write creates the index implicitly
- **WHEN** the framework writes the first embedding for a new index
- **THEN** rows appear in `indexes`, `encoders`, `index_encoders`, and the appropriate dimension tables

### Requirement: Consumer locks prevent duplicate pumps
The consumer name SHALL be derived deterministically by the framework from the `{domain, stream, index}` triple, so that multiple instances of the same index resolve to the same lock partition, and the consumer lock mechanism SHALL prevent them from processing concurrently. The holder identity SHALL be provided by the caller when available (e.g., pod name) or randomly generated by the framework otherwise; it labels the lock holder for observability and SHALL NOT affect the lock partition.

#### Scenario: Lock prevents duplicate processing
- **GIVEN** Pump A holds the lock for consumer "embedding-prod.events.semantic"
- **WHEN** Pump B calls WaitForLock for the same consumer
- **THEN** Pump B blocks without processing events until Pump A's lock is released or expires
- **AND** the two pumps never process the partition concurrently

#### Scenario: Restarts resume the same partition
- **GIVEN** an indexer for domain "prod", stream "events", index "semantic" held by holder "pod-a" and then restarted as "pod-b"
- **WHEN** the new instance starts
- **THEN** it resolves the same consumer name and resumes from the same stored consumer position

#### Scenario: Holder defaults to a generated identity
- **WHEN** the caller creates a pump without supplying a holder identity
- **THEN** the framework generates a random instance identity for the holder label; the consumer name is unaffected

### Requirement: Indexer acquires lock before consuming events
The framework SHALL acquire a consumer lock (via the shared pump's `WaitForLock`) before beginning event consumption and SHALL maintain the lock throughout processing via heartbeats on the returned lock handle.

#### Scenario: Indexer acquires lock on startup
- **WHEN** the framework starts for consumer "embedding-prod.events.semantic", domain "prod", stream "events"
- **THEN** it calls WaitForLock on pgcqrs and only begins processing once the lock is granted (with the stored consumer position and heartbeat interval)

#### Scenario: Indexer heartbeats the granted lock
- **GIVEN** the framework has been granted the lock via WaitForLock
- **WHEN** the pump is processing events or idly watching
- **THEN** it heartbeats the lock handle (piggybacking position) and releases the lock on shutdown

#### Scenario: Indexer stops processing on lock loss
- **GIVEN** the framework holds a granted lock
- **WHEN** heartbeating the lock fails (the lock is lost or stolen)
- **THEN** the framework stops event processing and surfaces the failure per the pump's state machine

### Requirement: Indexer advances position after each event
The framework SHALL advance the consumer position immediately after each event is processed, including the vector store write.

#### Scenario: Position advances after event processing
- **GIVEN** the framework has processed event ID 250
- **WHEN** the event processing completes (including vector store write)
- **THEN** the internal position tracker records 250 as the last processed event ID

#### Scenario: Position advances with heartbeat
- **GIVEN** the framework has processed events up to ID 250
- **WHEN** the framework heartbeats the granted lock handle
- **THEN** the heartbeat includes position=250

### Requirement: Plugin errors stop processing
The framework SHALL stop event processing when the plugin returns an error from HandleEvent. Recoverable errors (per the shared pump's handler-error semantics) SHALL release the lock, back off, and resume from the stored position; non-recoverable errors SHALL fail the pump and return the error to the caller. The framework SHALL NOT skip the failed event.

#### Scenario: Non-recoverable plugin error fails the pump
- **GIVEN** the framework is processing event ID 100
- **WHEN** HandleEvent returns a non-recoverable error
- **THEN** the framework stops event processing and returns the error to the caller

#### Scenario: Recoverable plugin error resumes from position
- **GIVEN** the framework is processing event ID 100
- **WHEN** HandleEvent returns a recoverable error
- **THEN** the framework releases the lock, backs off, re-acquires, and resumes from the stored position (event ID 100 is re-delivered, not skipped)

### Requirement: Search service is embedded and optional
The framework SHALL provide an embedded gRPC search service that the host MAY enable alongside its indexer. The framework is a library: indexing SHALL NOT depend on the search service being served, and the search requirements below apply when the host has enabled it.

#### Scenario: Indexing proceeds without the search service
- **GIVEN** a host running an embedding indexer with the search service not enabled
- **WHEN** events are submitted to the stream
- **THEN** the indexer acquires its lock, processes events, and advances position — no search endpoint is served

#### Scenario: Host enables the search service
- **WHEN** the host enables the embedded search service
- **THEN** search requests are served per the search requirements

### Requirement: Plugin provides query embedding for search
The plugin SHALL implement an `EmbedQuery(ctx, text, encoderName)` method that embeds search query text using the specified encoder. The search handler SHALL call this method to embed queries. The framework SHALL NOT have a separate encoder registry for search.

#### Scenario: Search handler calls plugin for query embedding
- **WHEN** a search request arrives with query="authentication failure", encoder="bge-small"
- **THEN** the search handler calls `plugin.EmbedQuery(ctx, "authentication failure", "bge-small")` and receives a vector

### Requirement: Search is scoped to a specific indexer
The search service SHALL accept requests targeting a specific indexer by `{domain, stream, index}`. The search handler SHALL embed the query text using the plugin, search the corresponding dimension table filtered by `index_encoders.id`, and return results.

#### Scenario: Search targets specific indexer
- **WHEN** a client searches with domain="prod", stream="events", index="semantic", encoder="bge-small", dimension=384, query="authentication failure", top_k=5
- **THEN** the service searches `embedded_vectors_384` via the `index_encoders` join and returns up to 5 results

#### Scenario: Search fails for an index that was never written
- **WHEN** a client searches with domain="prod", stream="events", index="never-created"
- **THEN** the service returns an error indicating the index does not exist

### Requirement: Search requires encoder name and dimension
The search request SHALL include `encoder` and `dimension` parameters. The search handler SHALL use `encoder` to look up the `index_encoders` join, and `dimension` to select the table. The client is responsible for knowing the dimension of the encoder they used.

#### Scenario: Search uses specified encoder and dimension
- **WHEN** a client searches with encoder="bge-small", dimension=384
- **THEN** the service looks up `index_encoders` for the encoder and searches `embedded_vectors_384`

#### Scenario: Search fails for unknown encoder
- **WHEN** a client searches with encoder="unknown-encoder"
- **THEN** the service returns an error indicating the encoder is not registered

### Requirement: Search returns matching events
The search service SHALL accept a free-text query, embed it using the plugin, perform a vector similarity search, and return results including event IDs and plugin-provided metadata. The event_id SHALL be the event that produced the embedding (the stored mutation version, uniform with the views framework's entity version).

#### Scenario: Search returns top matches
- **WHEN** a client searches with query="authentication failure", encoder="bge-small", dimension=384, top_k=5
- **THEN** the service returns up to 5 results, each with event_id, score, and metadata

#### Scenario: Search with metadata predicates
- **WHEN** a client searches with query="failure", encoder="bge-small", dimension=384, and predicates=[{"severity": "critical"}]
- **THEN** results are filtered to only include vectors whose metadata matches the predicates

### Requirement: Search similarity is cosine
The search service SHALL rank results by cosine similarity: `score` SHALL be a similarity where higher is more similar, results SHALL be ordered most-similar-first, and the `min_score` request parameter SHALL be a minimum-similarity threshold excluding results with `score` below it. The VectorChord indexes SHALL use a cosine operator class.

#### Scenario: Results are ranked most-similar-first
- **GIVEN** identities "a", "b", "c" whose embeddings have cosine similarities 0.9, 0.5, 0.7 to the query
- **WHEN** a client searches with top_k=3
- **THEN** results are returned in order a, c, b with their scores

#### Scenario: min_score excludes weak matches
- **WHEN** a client searches with min_score=0.6
- **THEN** results with a similarity score below 0.6 are excluded from the response

### Requirement: Search lag is reported
The search response SHALL include the index's last processed event ID (the consumer position), uniform with the views framework's projection version. The position SHALL reflect all events the pump has processed — including events that produced no embedding actions — so a staleness check does not misjudge a caught-up index as stale when recent events produced no embedding actions. Clients use it to judge staleness relative to their own knowledge of the stream.

#### Scenario: Search reports the indexed position
- **WHEN** a client calls Search
- **THEN** the response includes lastIndexedEventID (the consumer position at query time)

#### Scenario: Lag reflects processed events, not only indexed ones
- **GIVEN** the pump has processed through event ID 300, where events 250-300 produced no embedding actions
- **WHEN** a client calls Search
- **THEN** the response's lastIndexedEventID is 300, not the highest stored embedding's event ID

### Requirement: Indexer operations emit traces
The framework SHALL emit OpenTelemetry spans covering its processing path: per-event dispatch (plugin `HandleEvent` invocation and application of returned actions to the store), store operations (write, search, delete), and migrator runs. Spans SHALL follow the project's package-level tracer pattern so embedding traces compose with the pump foundation's spans.

#### Scenario: Event dispatch is traced
- **WHEN** the framework dispatches an event to the plugin and applies its returned actions to the store
- **THEN** a span covers the dispatch and store application

#### Scenario: Search request is traced
- **WHEN** a search request is served
- **THEN** spans cover the query embedding and the vector store search

#### Scenario: Migrator run is traced
- **WHEN** the vector database migrations are applied
- **THEN** a span covers the migrator run

### Requirement: Indexer operations report metrics
The framework SHALL report metrics for events processed, embedding actions applied (by action type), store write failures, and search requests served (successes and failures). Metrics SHALL be attributable to the consumer name derived from `{domain, stream, index}`. Pump-foundation metrics (state transitions, lock loss, watch failures, heartbeats) are inherited by riding the shared pump.

#### Scenario: Metrics attribute to the indexer's consumer
- **GIVEN** an embedding indexer for domain "prod", stream "events", index "semantic"
- **WHEN** its metrics are recorded
- **THEN** they are attributable to the consumer derived from the `{domain, stream, index}` triple, alongside inherited pump-foundation metrics

### Requirement: Plugin can be built from typed handlers
The framework SHALL provide a plugin construction helper where the host registers a typed handler per event kind and a query-embedding function per encoder name. The specification's kind list SHALL derive from the registered handlers; the host SHALL NOT repeat it. The typed handler SHALL receive the JSON-decoded event payload and the envelope. `EmbedQuery` SHALL dispatch by the registered encoder name; an unregistered encoder SHALL produce an error. The low-level `Plugin` interface SHALL remain available as the escape hatch.

#### Scenario: Typed handler receives the decoded event
- **WHEN** an event of a registered kind arrives at a plugin built from typed handlers
- **THEN** the handler for that kind receives the event payload decoded from JSON, alongside the envelope, and returns embedding actions

#### Scenario: Kinds derive from registrations
- **GIVEN** a plugin built with typed handlers for kinds "IncidentCreated" and "IncidentUpdated"
- **THEN** its specification declares exactly those kinds, and only those events reach its handlers

#### Scenario: Query embedding dispatches by registered encoder
- **WHEN** a search request names encoder "bge-small" and the plugin registered a query function under that name
- **THEN** the plugin embeds the query with that function's encoder

#### Scenario: Unregistered query encoder errors
- **WHEN** a search request names an encoder the plugin did not register
- **THEN** the plugin returns an error naming the encoder

### Requirement: One-call wiring resolves the transport's lock connectivity
The framework SHALL provide a one-call construction that resolves the consumer-lock wire from the system's transport — in-process for memory transports, remote for gRPC, per the transport's declared lock connectivity — starts the pump, and returns a client handle. The client handle SHALL expose lifecycle (`WaitForState`, `Close`) and error reporting (`LastError`, `Errors`); `Close` SHALL stop the pump without reporting the resulting cancellation as a failure. Transports exposing no lock backend SHALL fail loudly rather than defaulting.

#### Scenario: Memory transport wires in-process
- **WHEN** the host calls the one-call wiring against a memory-backed system
- **THEN** the pump runs on the in-process lock wire and the client reaches the watching state

#### Scenario: Unsupported transport fails loudly
- **WHEN** the host calls the one-call wiring against a transport exposing no lock connectivity (e.g. HTTP)
- **THEN** wiring returns an error naming the transport, rather than defaulting to a backend

#### Scenario: Close stops the pump cleanly
- **GIVEN** a client from the one-call wiring with its pump in the watching state
- **WHEN** the host calls `Close`
- **THEN** the pump stops and releases its lock; the cancellation is not reported through `LastError` as a failure
