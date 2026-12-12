# semantic-search-service Specification

## Purpose
Defines a deployable view-specialized semantic-search service that owns vectorized storage and serves store/search/version gRPC APIs while worker clients own the PGCQRS pump and consumer lock.

## Requirements

### Requirement: Semantic-search service owns vector storage and query APIs
The service SHALL expose `SemanticSearchStore.ApplyMutations` and `SemanticSearchQuery.Search`/`Version` only. It SHALL NOT own the PGCQRS pump, consumer lock, worker lease, or task stream; those are client-side view-engine concerns. Vector state SHALL live in a separate vector database.

#### Scenario: Store and query services are available
- **WHEN** semantic-search is activated in a deployment
- **THEN** it serves store apply, search, and version gRPC operations backed by the configured vector database

#### Scenario: No service-owned pump or worker lease is exposed
- **WHEN** a client inspects the semantic-search gRPC surface
- **THEN** it finds no pump, consumer-lock, worker-lock, or task-stream service for semantic search

#### Scenario: Vector database is separate by configuration
- **WHEN** the service starts with a semantic-search store URL
- **THEN** it uses that store for vector state and does not reuse the primary PGCQRS database implicitly

### Requirement: Consumer identity derives from index scope
The service SHALL derive the consumer name deterministically from `(domain, stream, index)` using exactly `semanticsearch-<domain>.<stream>.<index>` for stored position and version reads; this value SHALL NOT be carried as a separate RPC field. Client holder labels, when present through a `WithHolder` option for observability, SHALL NOT change the consumer name, lock partition, or stored position. Different index scopes SHALL have independent positions.

#### Scenario: Same index scope resolves the same consumer position
- **GIVEN** an index scope `(domain, stream, index)` with stored position 500
- **WHEN** any worker applies an event for that scope
- **THEN** the service reads and writes the same consumer position 500 for that scope

#### Scenario: Consumer name is derived on both sides
- **GIVEN** an index scope `(domain, stream, index)`
- **WHEN** a worker and the service resolve its consumer identity
- **THEN** both derive `semanticsearch-<domain>.<stream>.<index>` without a consumer-name wire field

#### Scenario: Holder labels do not change identity
- **WHEN** two client instances use different holder labels for the same index scope
- **THEN** the service uses the same consumer name, lock-partition identity, and stored position

#### Scenario: Different index scopes use independent positions
- **WHEN** events are applied to two different index scopes
- **THEN** the service maintains separate stored positions for those scopes

### Requirement: Store applies event mutations and position atomically
`ApplyMutations` SHALL accept one event ID and either `EmbeddingMutations` or `Skip`. It SHALL commit all vector mutations and the event position in one transaction. Empty mutation batches and `Skip` SHALL record position without changing vector state. The first upsert of an encoding scope SHALL create `(encoding name, dimension)` as one row.

#### Scenario: Upsert overwrites current key embedding
- **WHEN** a store apply contains an upsert for the same index scope, encoding, and key
- **THEN** the new embedding becomes current for subsequent searches

#### Scenario: Delete removes key embedding
- **WHEN** a store apply contains a delete for an index scope, encoding, and key
- **THEN** subsequent searches do not return that key for that encoding

#### Scenario: One event produces multiple mutations
- **WHEN** a store apply contains multiple upserts and deletes for one event
- **THEN** the service commits all mutations and one position in a single transaction

#### Scenario: Skip records position without state change
- **WHEN** a store apply contains `Skip` for an event
- **THEN** the service records the event position and leaves vectorized state unchanged

#### Scenario: Empty batch records position
- **WHEN** a store apply contains an empty `EmbeddingMutations` batch
- **THEN** the service records the event position without changing vectorized state

#### Scenario: First upsert creates encoding scope
- **WHEN** an upsert uses an encoding name and dimension not yet recorded for the index
- **THEN** the service creates that encoding scope as one row and stores the embedding

### Requirement: Stored positions are monotonic and replay-safe
The store SHALL record a position for every applied event, including `Skip` and empty batches, and SHALL never move it backwards on replay. Replayed events MAY reapply deterministic last-write-wins mutations. The store SHALL NOT reject them solely because their event ID is at or below the current position.

#### Scenario: Replay does not lower position
- **WHEN** a redelivered event is applied after a later position was recorded
- **THEN** the stored position remains at the higher value

#### Scenario: Replayed mutations are reapplied
- **WHEN** a deterministic mutation batch is redelivered after pump recovery
- **THEN** last-write-wins mutations are reapplied without an event-ID dedup rejection

#### Scenario: Invalid apply does not advance position
- **WHEN** a store apply fails validation or transaction commit
- **THEN** the service leaves vectorized state and stored position unchanged

### Requirement: Vector-store position is not a resume authority
The vector-store position SHALL be reported as `last_indexed_event_id` and used for version waits. It SHALL NOT be used by workers as a pump resume input or as an authority for deciding which events to replay. The PGCQRS consumer position remains the sole resume authority; the framework SHALL deliver events after that position, and deterministic replay-safe mutations SHALL make redelivery converge.

#### Scenario: Position reporting does not drive resume
- **WHEN** a worker starts or recovers for an index scope
- **THEN** the service reports vector-store position only for lag/version reads and never supplies a resume position to the worker

#### Scenario: Framework replay makes redelivery harmless
- **GIVEN** the authoritative consumer position is behind events available in the stream
- **WHEN** the framework resumes and delivers those events again
- **THEN** deterministic mutations converge and the vector-store position is not lowered

### Requirement: Legacy embedding data is not migrated
The semantic-search schema SHALL be created in a fresh or explicitly unwound vector database. It SHALL NOT translate legacy `embedding-*` vectors, encoder registrations, join-table rows, or positions into dimension-aware encoding scopes. Indexes SHALL be rebuilt by new workers replaying watched events from the authoritative PGCQRS consumer position.

#### Scenario: Legacy vector database is not imported
- **WHEN** an operator points the new migrator or service at a vector database containing legacy embedding data
- **THEN** no legacy vectors, encoders, or positions are imported and the operator uses a fresh or unwound database

### Requirement: Schema migrations are command-owned
`semanticsearch/migrations` SHALL own the VectorChord schema via embedded migrations applied by `./migrator vector` with a DDL-capable credential, not at service startup or by `vectorpg.PostgresStore` with a runtime DML credential (distinct per phase). State is current-only (no history, tombstones, or background vacuum); deletes are immediate. One migration set per vector database.

#### Scenario: Migrator applies schema on deploy
- **WHEN** an operator runs `./migrator vector up` with a DDL-capable vector-store endpoint
- **THEN** it applies the embedded vector migrations without requiring user-created DDL

#### Scenario: Store endpoint form matches core
- **WHEN** an operator configures the vector-store endpoint for migrator or service
- **THEN** it uses scheme-less `user:pass@host:port/db?sslmode=disable` matching core `PGCQRS_STORAGE_POSTGRES_URL` (service prepends `postgres://`, migrator `pgx://`); full `postgres://`/`postgresql://` DSN acceptance is deferred

#### Scenario: Down migration unwinds the vector schema
- **WHEN** an operator runs `./migrator vector down`
- **THEN** the vector tables, indexes, and extensions created by the migrations are dropped

#### Scenario: Delete is immediate
- **WHEN** a delete mutation commits for a key
- **THEN** subsequent searches do not return that key and no tombstone is retained

### Requirement: Stored vectors use dimension-aware encoding scopes
The store SHALL key embeddings by `(index scope, encoding name, logical dimension, key)`. `dimension` MUST be positive; writes SHALL require vector length equal logical dimension and pad to the smallest fixed physical table `>= d`. Searches SHALL require the same logical dimension and identical padding. Dimensions above the largest table SHALL fail. Semantic meaning SHALL NOT be validated.

#### Scenario: Declared dimension must match vector length
- **WHEN** a write supplies a vector whose length differs from its encoding dimension
- **THEN** the write fails with a clear dimension-mismatch error

#### Scenario: Dimension above the largest table fails the write
- **WHEN** a write supplies a logical dimension greater than 4096
- **THEN** the write fails with a clear unsupported-dimension error

#### Scenario: Vectors pad into a fixed table
- **WHEN** a write uses logical dimension 100 for a known encoding scope
- **THEN** the store writes it into the 384 table with zeros appended to physical length

#### Scenario: Search resolves name and dimension
- **WHEN** a search names an encoding and a dimension with no recorded scope for that index
- **THEN** the service reports that the encoding does not exist

#### Scenario: Query logical dimension must match
- **WHEN** a search names a known encoding scope with a different logical dimension
- **THEN** the service fails with a clear dimension-mismatch validation error

#### Scenario: Padded cosine is equivalent
- **WHEN** writes and queries use the same logical dimension and identical zero padding
- **THEN** cosine ranking and score match the unpadded vectors

#### Scenario: Zero vector is rejected
- **WHEN** a write or query supplies an all-zero vector
- **THEN** the service returns a clear validation error

### Requirement: Co-hosted semantic search requires explicit activation
The pgcqrs service MAY co-host only when `semantic-search.enabled` and `semantic-search.url` are set; by default it SHALL NOT register. Co-hosting SHALL register store/query gRPC handlers in-process, not via a localhost self-dial, and SHALL NOT require an upstream PGCQRS URL. Env overrides are `PGCQRS_SEMANTIC_SEARCH_ENABLED` and `PGCQRS_SEMANTIC_SEARCH_STORE_URL`. In-memory service runtime backends need no store URL; co-hosting still requires activation and a store URL.

#### Scenario: Default pgcqrs service does not expose semantic-search
- **WHEN** the pgcqrs service starts without `semantic-search.enabled` set to true
- **THEN** it does not register semantic-search store or query gRPC services

#### Scenario: Env override wins over config file
- **GIVEN** `CFG_PRIMARY` sets or omits semantic-search fields
- **WHEN** matching `PGCQRS_SEMANTIC_SEARCH_*` env vars are set
- **THEN** the env values take precedence for semantic-search activation and store URL

#### Scenario: Explicit activation co-hosts semantic-search
- **WHEN** the pgcqrs service starts with `semantic-search.enabled` true and a `semantic-search.url`
- **THEN** it registers semantic-search store and query gRPC services on its gRPC server

#### Scenario: Co-hosted service has no upstream PGCQRS URL
- **WHEN** semantic-search is co-hosted in the pgcqrs service
- **THEN** its service configuration requires no pgcqrs URL and it does not dial its own listener

#### Scenario: In-memory service runtime requires no store URL
- **WHEN** the service runtime uses an in-memory semantic-search backend for tests or simple use
- **THEN** no `semantic-search.url` is required and no co-host registration is implied

### Requirement: Standalone semantic search requires only store configuration
A standalone semantic-search container SHALL use `semantic-search.url`. It SHALL NOT require an upstream PGCQRS URL because the pump is client-side, and it SHALL NOT connect to the core PGCQRS database. The store URL is distinct from the client endpoint override `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL`; env overrides are `PGCQRS_SEMANTIC_SEARCH_ENABLED` and `PGCQRS_SEMANTIC_SEARCH_STORE_URL`. The primary PGCQRS database URL SHALL NOT be reused implicitly.

#### Scenario: Standalone container uses its own configuration
- **WHEN** the dedicated semantic-search container starts with `semantic-search.url`
- **THEN** it serves store and query gRPC services against that vector store

#### Scenario: Standalone service requires no upstream PGCQRS URL
- **WHEN** the dedicated semantic-search container starts
- **THEN** it does not open a PGCQRS stream, consumer-lock, or upstream URL connection

#### Scenario: Standalone service has no core database connection
- **WHEN** the dedicated semantic-search container starts with only its vector-store URL
- **THEN** it serves store, query, and version waits from that store and its local notifier without opening a core PGCQRS database connection

#### Scenario: Client endpoint is distinct from store configuration
- **WHEN** a client targets a standalone container via `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL`
- **THEN** that URL selects the service endpoint and is distinct from `semantic-search.url`

#### Scenario: Primary PGCQRS database URL is not reused implicitly
- **WHEN** a host has primary PGCQRS configuration but no `semantic-search.url`
- **THEN** the semantic-search service does not start against the primary PGCQRS database by default

#### Scenario: Same server with a different schema is user-managed
- **WHEN** a host points the service at the same physical database server as PGCQRS using a different schema
- **THEN** that configuration is user-managed and outside implicit support

### Requirement: Co-hosted and standalone deployments share one contract
The co-hosted pgcqrs service and the dedicated standalone container SHALL expose the same store/query gRPC services and SHALL satisfy the same semantic-search behavioral requirements. Clients SHALL target either topology through service endpoint configuration without changing application code.

#### Scenario: Client targets co-hosted deployment
- **WHEN** a client uses the default pgcqrs gRPC endpoint with co-hosted semantic-search enabled
- **THEN** store and query gRPC services are available with the same contract as standalone

#### Scenario: Client targets standalone deployment
- **WHEN** a client's `v1.Config` loads `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` pointing to the dedicated standalone container endpoint
- **THEN** store and query gRPC services are available with the same contract as co-hosted

#### Scenario: Client overrides to the co-hosted listener
- **GIVEN** a co-hosted pgcqrs gRPC listener with semantic-search enabled
- **WHEN** a client's `v1.Config` loads `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` pointing to that same listener
- **THEN** store and query gRPC services are available with the same contract and the system owns the configured connection

### Requirement: Standalone service has published release images
The release process SHALL cross-compile the standalone service binary for supported Linux architectures and package each binary into a versioned container image using the standalone Dockerfile. Published image tags SHALL include Docker Hub and GHCR names. The image ENTRYPOINT SHALL run the standalone semantic-search service with the same config/env contract as locally built images.

#### Scenario: Release images are built from release binaries
- **WHEN** the release workflow builds the semantic-search tarball for `linux/amd64` or `linux/arm64`
- **THEN** it packages the matching cross-compiled static binary into the standalone image

#### Scenario: Standalone images are published with versioned tags
- **WHEN** a semantic-search release is published
- **THEN** Docker Hub and GHCR receive versioned standalone semantic-search images

#### Scenario: Published image uses the standalone service contract
- **WHEN** an operator runs a published standalone semantic-search image with a store URL
- **THEN** it serves the same store/query gRPC services as the locally built standalone container

### Requirement: Search responses include event identity and staleness
The query API SHALL return event IDs, keys, text, metadata, and cosine scores ordered most-similar-first; `min_score` SHALL exclude lower scores. Search and version responses SHALL include `last_indexed_event_id`, reflecting the last processed event for the requested index's declared interest, including skips/no-ops. Events outside that interest do not advance the position. A search response SHALL carry OK, Stale, or Timeout status.

#### Scenario: Search result identifies source event
- **WHEN** a search returns a match
- **THEN** the result includes event ID, key, stored text, metadata, and score

#### Scenario: Search fails when encoding does not exist
- **WHEN** a search client queries an encoding scope `(encoding name, dimension)` that does not exist for the requested index
- **THEN** the service returns a clear error indicating the encoding does not exist

#### Scenario: Search response reports lag position
- **WHEN** a client executes a search
- **THEN** the response includes the last indexed event ID for the requested index scope

#### Scenario: Invalid search limits are rejected
- **WHEN** a search request supplies a negative `top_k` or `timeout_ms`
- **THEN** the service returns a clear validation error and does not execute the search

#### Scenario: Zero search limits use defaults
- **WHEN** a search request supplies `top_k` 0 or `timeout_ms` 0
- **THEN** the service uses the default top-k or performs no wait respectively

#### Scenario: Version reports lag position
- **WHEN** a client requests semantic-search version
- **THEN** the response includes the last indexed event ID for the requested index scope

#### Scenario: Search waits for requested version
- **WHEN** a search request specifies `until_version` and `timeout_ms`
- **THEN** the service uses an index-scoped notifier without client polling and waits until the position reaches that version or the timeout elapses, returning OK or Timeout

#### Scenario: Zero timeout reports an unsatisfied wait
- **GIVEN** `until_version` is newer than the current index position and `timeout_ms` is 0
- **WHEN** the service handles the search
- **THEN** it does not wait and returns Timeout; if the target is already satisfied it returns OK

#### Scenario: Search reports stale position
- **WHEN** a search request supplies `after_version` newer than the current index position
- **THEN** the response carries Stale status alongside the current last indexed event ID and does not wait

#### Scenario: Until version takes precedence over after version
- **WHEN** a search request supplies both `until_version` and `after_version`
- **THEN** the service waits for `until_version` within `timeout_ms` and does not apply `after_version` as a separate constraint

### Requirement: Search metadata supports minimal containment filtering
The query API SHALL store and return `metadata_json`. Metadata SHOULD be minimal and include entity-resolution keys. Optional `predicates_json` SHALL be a JSON object; omitted or empty means no filter. When present it SHALL apply recursive JSON-object containment with type-sensitive values consistently across backends. Invalid JSON, JSON `null`, or non-object payloads SHALL fail validation. Advanced operators are deferred.

#### Scenario: Metadata filter narrows results
- **WHEN** a client searches with `predicates_json` containing a JSON object such as `{"entity_type":"user","entity_id":"u1"}`
- **THEN** only results whose stored metadata contains that object are returned

#### Scenario: Omitted predicates do not filter
- **WHEN** a client searches without `predicates_json` or with an empty JSON object
- **THEN** the service applies no metadata filter

#### Scenario: Nested containment is type-sensitive
- **GIVEN** stored metadata `{"labels":{"team":"search"},"tags":["r1","r2"]}`
- **WHEN** a client searches with `predicates_json` `{"labels":{"team":"search"}}`
- **THEN** the service returns that result, while a type-mismatched or non-subset predicate does not match

#### Scenario: Invalid predicate payload is rejected
- **WHEN** a client searches with `predicates_json` that is invalid JSON, JSON `null`, or not a JSON object
- **THEN** the service returns a clear validation error and does not execute the search

### Requirement: Version waits use an index-scoped notifier
The service SHALL maintain a process-local, index-scoped notifier notified after each store apply transaction, including skips and no-ops. `until_version` waits SHALL resolve from that notifier without client polling; `after_version` SHALL compare the response position directly. Until shared-store coordination exists, one active service instance SHALL serve an index; multiple replicas sharing a vector store are unsupported for version waits.

#### Scenario: Commit notifies waiters
- **WHEN** a store apply commits for a version targeted by a waiting search
- **THEN** the notifier wakes the wait and the search returns that version or later

#### Scenario: Skip commits notify waiters
- **WHEN** a `Skip` or empty batch advances the vector-store position
- **THEN** the notifier is called so `until_version` waits can resolve

#### Scenario: No client polling for waits
- **WHEN** a search waits with `until_version` and `timeout_ms`
- **THEN** the service blocks on the notifier and does not require the client to reissue the search

#### Scenario: Multi-replica waits are unsupported
- **GIVEN** two service instances pointed at the same vector store and index
- **WHEN** a commit on one instance is targeted by a wait on the other
- **THEN** the wait is not guaranteed to resolve and the deployment is outside support

### Requirement: Store and query endpoints use a trusted-network model
The service SHALL accept `ApplyMutations`, `Search`, and `Version` from any client that can reach the configured gRPC endpoint in v1. It SHALL NOT require per-client credentials, per-method authorization, or a separate mutation listener. Interceptor/hook extension points SHALL remain available for a future cross-cutting authentication and authorization change.

#### Scenario: Any connected client may apply mutations
- **WHEN** a client reaches the semantic-search gRPC endpoint and calls `ApplyMutations`
- **THEN** the service validates the request contract and applies it without a service-specific client credential or role check

### Requirement: Semantic-search service operations emit traces and metrics
The service SHALL emit spans covering store applies, vector writes, search, and version. Migration execution is owned by the `./migrator vector` command, which wraps a third-party migration library, and SHALL NOT be covered by service spans or metrics; operators observe schema state through the command output and `./migrator vector version`. Metrics SHALL report apply/search/version outcomes attributable to index scope and encoding where applicable.

#### Scenario: Store apply is traced and measured
- **WHEN** a client applies mutations or skip through the store API
- **THEN** spans cover handling and persistence and metrics record the outcome attributed to index scope and encoding where applicable

#### Scenario: Search request is traced and measured
- **WHEN** a client searches through the query API
- **THEN** spans cover search handling and metrics record the outcome attributed to index scope and encoding

#### Scenario: Store operations are traced and measured
- **WHEN** the service writes mutations or reads position
- **THEN** spans cover the store operation and metrics record failures and outcomes attributable to index scope and encoding where applicable
