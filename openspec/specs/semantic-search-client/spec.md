# semantic-search-client Specification

## Purpose
Defines client APIs for declaring event interest, running a view-style BYO embedding pump, and issuing vector searches over memory or remote gRPC semantic-search connectivity.

## Requirements

### Requirement: Clients use semantic-search connectivity with view-like responsibilities
Application search clients SHALL operate through the semantic-search subsystem returned by `v1.System.SemanticSearch()`, resolved from the system configuration. Worker clients SHALL also use the application's PGCQRS transport for pump and consumer lock. No client SHALL require a vector database DSN or PGCQRS database credentials; the configured endpoint permits query-only clients without a PGCQRS endpoint.

#### Scenario: Remote query client uses semantic-search endpoint
- **WHEN** an application configures remote semantic-search connectivity via `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL`
- **THEN** it can execute query and version operations without a PGCQRS endpoint or vector database DSN

#### Scenario: Worker client uses existing PGCQRS transport
- **WHEN** an application creates a worker client from a PGCQRS system
- **THEN** the client uses that system's stream and consumer-lock transport and needs no vector database credentials

#### Scenario: Default remote client reuses pgcqrs connectivity
- **WHEN** an application uses remote semantic-search connectivity without an endpoint override
- **THEN** it reuses the pgcqrs transport gRPC connection for store/search calls and requires that endpoint but no PGCQRS database credentials

#### Scenario: In-process client uses memory connectivity
- **WHEN** tests run with in-memory semantic-search connectivity configured through the system
- **THEN** they can execute worker and query operations through the same client interface without network setup

### Requirement: semanticsearch clients resolve connectivity like views
The framework SHALL provide `semanticsearch.WithWorker` and `semanticsearch.WithQuery`, mirroring `views.With`. They SHALL resolve domain-facing clients from `v1.System.SemanticSearch()`, with explicit `WithMemory(...)` as the only override. Workers run the pump synchronously; query clients issue search/version calls. HTTP is unsupported for workers and default feature-backed calls, but a configured endpoint permits query-only HTTP clients.

#### Scenario: gRPC transport resolves through pgcqrs connection by default
- **GIVEN** a system whose transport exposes gRPC semantic-search connectivity
- **WHEN** a semanticsearch client is created without a semantic-search endpoint override
- **THEN** it uses the pgcqrs transport gRPC connection for semantic-search calls

#### Scenario: Memory system auto-configures one shared backend
- **GIVEN** a system whose memory transport reports in-process semantic-search connectivity
- **WHEN** worker and query clients are created from that system
- **THEN** they share the in-memory backend owned by `v1.System.SemanticSearch()`

#### Scenario: Explicit memory backend overrides the configured subsystem
- **GIVEN** a system with a configured semantic-search subsystem
- **WHEN** a semanticsearch client is created with an explicit memory backend option
- **THEN** it uses that backend instead of the configured one

#### Scenario: Unsupported transport fails clearly
- **WHEN** a semanticsearch client is created with a transport that does not expose semantic-search connectivity
- **THEN** it returns a clear error naming the unsupported transport

#### Scenario: Configured endpoint works without transport feature
- **GIVEN** an HTTP transport with no semantic-search feature
- **WHEN** `v1.Config` loads `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` into the system
- **THEN** the query client uses the system-owned endpoint connection and query operations proceed over gRPC

#### Scenario: Worker and query clients are separate
- **WHEN** an application needs both embedding and search
- **THEN** it creates one worker client and one query client through their respective entry points

### Requirement: Dedicated semantic-search endpoint override is explicit
Clients SHALL default to the pgcqrs gRPC endpoint for co-hosted semantic search. When `v1.Config` loads `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL`, `v1.System.SemanticSearch()` SHALL use that dedicated gRPC endpoint instead, including a standalone semantic-search container. That connection SHALL be system-owned and closed with `v1.System.Close()`, with `PGCQRS_GRPC_CA` TLS. This name is distinct from the service's `semantic-search.url` store configuration.

#### Scenario: Configured override dials dedicated endpoint
- **WHEN** `v1.Config` loads `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL`
- **THEN** `v1.System.SemanticSearch()` uses that endpoint instead of reusing the pgcqrs transport connection

#### Scenario: Override connection lifecycle is system-owned
- **GIVEN** a system configured with a dedicated semantic-search endpoint override
- **WHEN** the system is closed
- **THEN** it closes the override gRPC connection it owns along with its pgcqrs transport

#### Scenario: Override can target the co-hosted listener
- **GIVEN** a co-hosted pgcqrs gRPC listener with semantic-search enabled
- **WHEN** `v1.Config` loads `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` pointing to that same listener
- **THEN** the system creates its own connection to that listener and store/query calls succeed without application code changes

#### Scenario: Clients do not require vector-store configuration
- **WHEN** an application targets either co-hosted or standalone semantic search through a service URL
- **THEN** it requires no `PGCQRS_SEMANTIC_SEARCH_STORE_URL` or other vector-store configuration

### Requirement: Declared interest is bound to index identity
`WithWorker` SHALL accept the event kinds it can project and register one `query2.OnKind` per kind, mirroring `views.OnKind`. The tuple `(domain, stream, index)` is the projection identity; its declared kind set is stable for that identity. A caller that needs a different kind set SHALL use a new index name. No wildcard/`OnAny` watch SHALL be introduced, and events outside declared interest SHALL NOT advance that index's position.

#### Scenario: Declared kinds drive the pump query
- **WHEN** a worker declares kinds `UserCreated` and `UserUpdated`
- **THEN** its pump query registers exactly those two `OnKind` handlers

#### Scenario: Unwatched event does not advance position
- **GIVEN** an index with declared kind `UserCreated`
- **WHEN** an event of kind `OrderCreated` is appended to the stream
- **THEN** the worker does not handle it and the index position is unchanged

#### Scenario: Changing interest requires a new index
- **WHEN** a caller needs to add a kind to an existing index's interest
- **THEN** it configures a new index name instead of mutating the existing index's kind set

### Requirement: Worker clients run a view-style pump and store applies
`WithWorker` SHALL run `indexer.Pump` against the PGCQRS consumer lock with consumer name `semanticsearch-<domain>.<stream>.<index>` and a label-only `WithHolder` option. Its callback receives `v1.Envelope` and raw JSON, emits deterministic mutations for `(scope, event_id)`, and calls `SemanticSearchStore.ApplyMutations` with mutations or `Skip` before the pump advances. Workers SHALL NOT retry independently or require a task stream or lock ID.

#### Scenario: Pump holds the PGCQRS consumer lock
- **WHEN** a worker client starts for an index scope
- **THEN** its pump acquires and heartbeats the PGCQRS consumer lock for the deterministic consumer name

#### Scenario: Callback applies mutations before position advances
- **WHEN** the pump delivers a declared-kind event and the callback returns mutations
- **THEN** the client calls `ApplyMutations` with that event ID and the pump advances only after the call succeeds

#### Scenario: Callback skips an event
- **WHEN** the callback determines an event produces no vectorized change
- **THEN** it calls `ApplyMutations` with `Skip` and the pump advances after the call succeeds

#### Scenario: Recoverable failure re-delivers the event
- **GIVEN** the pump delivered event ID 100
- **WHEN** the store apply returns a recoverable error before committing
- **THEN** the pump releases/reacquires the consumer lock, resumes from stored position, and re-delivers event ID 100

#### Scenario: Standby worker contends for the same lock
- **GIVEN** another worker instance uses the same index identity
- **WHEN** it starts while the first worker holds the consumer lock
- **THEN** it waits on that lock and receives no events until takeover

#### Scenario: No task stream is exposed
- **WHEN** a worker client is created
- **THEN** it does not acquire a service-local worker lease or attach a task stream

#### Scenario: Holder label does not change worker identity
- **GIVEN** workers for the same index scope with different `WithHolder` labels
- **WHEN** either worker starts or resumes
- **THEN** both derive the same consumer name, contend for the same lock partition, and use the same stored position

#### Scenario: Worker mutations are deterministic for replay
- **GIVEN** a declared-kind event at ID 100
- **WHEN** the pump re-delivers that event after recovery
- **THEN** the callback emits the same mutations for `(scope, 100)` so last-write-wins replay converges

#### Scenario: HTTP worker remains unsupported with an override
- **GIVEN** an HTTP-transport host whose `v1.Config` loaded `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL`
- **WHEN** a query client and a worker client are created
- **THEN** the query client operates over the override while the worker client fails clearly because HTTP cannot back pump/watch or consumer locks

### Requirement: Workers use framework-driven resume
Workers SHALL resume only through the shared pump's PGCQRS consumer position. They SHALL NOT read vector-store position to decide where to resume, compare it with the consumer position, or reset either position. Redelivery SHALL be handled by framework replay and deterministic mutations.

#### Scenario: No worker-side position reconciliation
- **GIVEN** a worker restarting for an index scope
- **WHEN** the pump acquires the consumer lock
- **THEN** the worker uses the framework-provided resume position without querying or comparing vector-store position

#### Scenario: Framework owns replay after recovery
- **GIVEN** the authoritative consumer position is behind events available in the stream
- **WHEN** the pump resumes
- **THEN** redelivered events produce deterministic mutations that converge and no worker-side replay decision is made

### Requirement: Query clients support UntilIndexed-style waits
Query clients SHALL support read-after-write and lag-aware waits using `last_indexed_event_id`, including request-relative timeout behavior that matches service staleness semantics. Search results SHALL report cosine-similarity `score` where higher is more similar and results are ordered most-similar-first; `min_score` excludes results below the threshold. `top_k` SHALL be non-negative with zero selecting the service default; wait timeouts SHALL be non-negative with zero meaning no wait.

#### Scenario: Client waits for index position
- **WHEN** a client queries with an until-indexed/version constraint and timeout
- **THEN** it receives a result whose status reflects whether the target position was satisfied within timeout

#### Scenario: Wait uses declared-interest position
- **GIVEN** an event of an unwatched kind has a higher stream ID
- **WHEN** a client waits for that event ID
- **THEN** the wait does not resolve from that event and reports Timeout when its budget expires

### Requirement: Query clients can filter by minimal metadata predicates
Query clients SHALL be able to send optional `predicates_json` for JSON-object containment filtering and SHALL receive `metadata_json` on results. Metadata is minimal and filter-oriented; it SHOULD include entity-resolution keys so clients can resolve results back to source entities. Advanced predicate operators are deferred in v1.

#### Scenario: Client sends metadata containment predicate
- **WHEN** a client searches with `predicates_json` containing a JSON object
- **THEN** the request applies that containment filter and returned results include `metadata_json`

#### Scenario: Invalid predicate payload surfaces clear error
- **WHEN** a client sends invalid JSON, JSON `null`, or a non-object `predicates_json`
- **THEN** the client receives a clear validation error

### Requirement: Search clients use query vectors and read version
Search clients SHALL issue vector search requests using index scope, encoding, query vector, and optional search constraints. Search clients SHALL be able to read semantic-search version/lag through the query API.

#### Scenario: Search uses client-supplied query vector
- **WHEN** a search client submits a query vector
- **THEN** semantic search executes against that vector without server-side text embedding

#### Scenario: Client reads version
- **WHEN** a search client requests version for an index scope
- **THEN** it receives the last indexed event ID for that index's declared interest

### Requirement: Query clients provide typed results and status
The query client SHALL expose typed search results and options (`TopK`, `MinScore`, `Predicates`), translate wire statuses to a domain status of OK, Stale, or Timeout, and translate gRPC cancellation/deadline errors to context errors. The client SHALL own its timeout and close lifecycle.

#### Scenario: Client supplies search options
- **WHEN** a search client submits a query with `TopK`, `MinScore`, or `Predicates`
- **THEN** the client maps them to wire fields and returns typed results with key, text, metadata, and score

#### Scenario: Wire status maps to domain status
- **WHEN** a search response carries a wire status
- **THEN** the client returns the corresponding OK, Stale, or Timeout domain status

#### Scenario: Deadline errors map to context errors
- **WHEN** a remote query call ends in Canceled or DeadlineExceeded
- **THEN** the client returns the corresponding context error when the context is done

### Requirement: Query clients provide version-wait helpers
The query client SHALL provide `After(eventID)` and `UntilIndexed(eventID, timeout)` helpers without requiring application-side polling. `After` SHALL map to wire `after_version` and mark results stale when the index position is behind, without waiting; `UntilIndexed` SHALL map to `until_version` and `timeout_ms` so the service waits server-side. When both helpers are supplied, `UntilIndexed` SHALL take precedence and `After` SHALL NOT be applied as a separate constraint.

#### Scenario: UntilIndexed waits server-side
- **WHEN** a client searches with `UntilIndexed(eventID, timeout)`
- **THEN** the request carries `until_version` and `timeout_ms`, and the response status is OK or Timeout

#### Scenario: Zero timeout reports an unsatisfied wait
- **GIVEN** `UntilIndexed` targets an event newer than the index position with a zero timeout
- **WHEN** the client searches
- **THEN** the request carries `timeout_ms` 0, the service does not wait, and the client returns Timeout unless the target is already satisfied

#### Scenario: After reports stale index
- **WHEN** a client searches with `After(eventID)` and the index position is behind that event
- **THEN** the request carries `after_version`, the service does not wait, and the result reports a Stale status

#### Scenario: Version-wait helpers are mutually exclusive
- **WHEN** a query supplies both `UntilIndexed` and `After`
- **THEN** the request carries `until_version`/`timeout_ms` and does not apply `after_version` as a separate constraint

### Requirement: Deterministic baseline encoder helper is client-side only
The framework SHALL provide a client-side `pkg/indexer/semanticsearch/fnv1a` helper for demos, tests, and lexical similarity. It SHALL use FNV-1a 32-bit feature hashing over lowercased whitespace tokens with term-frequency buckets and L2 normalization, accept any dimension `> 0`, reject non-positive dimensions, and produce normalized vectors for cosine search.

#### Scenario: Baseline encoder is deterministic
- **WHEN** the same text and dimension are encoded with the baseline encoder
- **THEN** the resulting vector is identical across runs

#### Scenario: Baseline encoder is cosine-search compatible
- **WHEN** text is encoded with the baseline encoder for any positive dimension
- **THEN** the returned vector is normalized and can be used in cosine-similarity search, subject to store/table limits

#### Scenario: Non-positive dimension is rejected
- **WHEN** a baseline encoder is constructed with dimension zero or less
- **THEN** construction fails with a clear validation error

### Requirement: Baseline encoder docs state pitfalls and client-side scope
The `fnv1a` docs SHALL state collisions, no IDF/stemming/synonyms/context, repeated-word dominance, empty-text zero vectors, and that store/table limits are separate. They SHALL state that the service rejects zero write/query vectors, so empty text must be handled by the caller. The helper SHALL NOT be a server-owned registry.

#### Scenario: Baseline encoder pitfalls are documented
- **WHEN** a user reads the `fnv1a` package docs
- **THEN** they see those pitfalls, the separate store limits, zero-vector rejection, and that it is lexical-overlap only

### Requirement: Semantic-search client operations emit traces and metrics
Semantic-search clients SHALL emit OpenTelemetry spans around pump-driven callback handling, store applies, and query/version calls. They SHALL report metrics for those operations, attributable to index scope and encoding where applicable.

#### Scenario: Worker client operations are observed
- **WHEN** a worker client handles pumped events and calls the store API
- **THEN** spans and metrics record those operations for both memory and remote backends

#### Scenario: Query client operations are observed
- **WHEN** a search client executes search or version calls
- **THEN** spans and metrics record those operations attributed to index scope and encoding
