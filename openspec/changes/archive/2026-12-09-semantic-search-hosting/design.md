# Design

## Context

See `proposal.md` for motivation. The shipped `semantic-search-indexer` change provides a host-compiled embedding framework: plugin-driven event dispatch, a vector store abstraction with PostgreSQL/VectorChord and memory implementations, schema migrations, and an embeddable gRPC search handler whose request takes query text and calls `plugin.EmbedQuery`. It does not provide a deployable app-facing service topology, a `v1` connectivity pattern like views/locks, or a worker/client contract for bring-your-own embedding. That host-compiled path is retired here; its vector store, VectorChord schema, position, and query logic are reusable and move into the new service.

This change reconciles semantic search as a **view-specialized split**, mirroring KV views. The worker client runs the same `query2`/pump loop as a view projection: it declares the event kinds it can project, holds the PGCQRS consumer lock, and applies projection mutations through a service-owned store RPC. The semantic-search service owns vectorized state, search, version waits, and deployment wiring; it does not own the pump or a service-local worker lease. Query clients need only a semantic-search service URL and no PGCQRS or vector database credentials; in co-hosted mode that URL is the PGCQRS gRPC endpoint, while standalone uses `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL`. Worker clients use their existing PGCQRS transport plus that service URL and never receive vector database credentials.

## Goals / Non-Goals

**Goals:**
- Mirror KV views: declared kinds become `OnKind` registrations; the pump owns lock, replay, dedup, position, and state transitions.
- Keep the pump and consumer lock client-side in `semanticsearch.WithWorker`; the service exposes only vector store/search/version gRPC APIs.
- Bind declared interest to index identity; position advances only for events matching that interest, including skip/no-op outcomes.
- Reuse the PGCQRS consumer lock as the sole authority. Additional worker instances contend for that lock; no separate worker lease, task stream, holder ID, or lock ID exists.
- Apply 1:N vector mutations and position atomically in the store RPC, matching `views.PGStore.Persist`; pump heartbeat remains the same view-engine mechanism.
- Define deployable topologies: in-process memory, pgcqrs co-hosted store/query service when the vector subsystem is explicitly activated (available in the default monolith deployment only when explicitly activated), and a standalone semantic-search service in its own container. Neither topology needs an upstream PGCQRS URL in the service.
- Make the remote contract gRPC-only and BYO-vector: workers supply vectors; search clients supply query vectors. No server-owned vectorizer registry in v1.
- Model vectorized state as K/V where key is opaque/client-owned and value includes vector, text, metadata, and encoding metadata needed for storage/search.
- Provide `views.With`-style `v1` connectivity for memory/gRPC with no vector DB URL in app code; no PGCQRS DB credentials are needed, while default gRPC clients still require the PGCQRS endpoint unless an explicit semantic-search service override is set.
- Keep vector DB separate by supported/default configuration; same physical DB/different schema is user-managed, not implicitly supported.
- Retire the host-compiled `pkg/indexer/embedding` plugin/text-query package; move only its real storage, schema, position, and query value into `semanticsearch`.

**Non-Goals:**
- HTTP vector/search endpoints.
- Server-managed embedding models, model registry, or external embedding API integration in v1.
- Dynamic plugin loading in either deployment topology.
- Implicit same-database/schema co-location between primary PGCQRS and vector storage.
- Replacing pgcqrs structural query APIs.
- Preserving `embedding-indexer-framework` compatibility or keeping the old plugin/indexer/search-service surface alongside the new service.
- A wildcard/`OnAny` watch; events outside declared interest are invisible to that index.
- A service-owned pump, service-local worker lock, task stream, or holder/lock-based submission validation.

## Decisions

### Decision: Baseline encoder lives in a dedicated fnv1a package
Extract the example's local `embedText` into `pkg/indexer/semanticsearch/fnv1a` as a client-side helper: FNV-1a 32-bit
feature hashing of lowercased whitespace tokens, term-frequency buckets by `hash % dimension`, then L2 normalization.
The package docs SHALL name the algorithm and its pitfalls: collisions conflate unrelated words (worse at small
dimensions), no IDF/stemming/synonyms/context, repeated words dominate, and empty text yields a zero vector that the store rejects — lexical overlap only, not semantic quality. It is for demos/tests/basic lexical similarity, never a service-owned vectorizer registry; real deployments bring their own encoders (e.g. Ollama/OpenRouter/local models). Rationale: the package name states the algorithm, keeps the core `semanticsearch` package clean, and keeps examples runnable without contradicting BYO-vector v1.

### Decision: Retire the host-compiled embedding package; move reusable storage
`pkg/indexer/embedding` is source material, not a maintained compatibility surface.

| Source area | Action |
|---|---|
| `store.go`, `pgstore.go`, `memory_store.go`, `errors.go`, `otel.go`/`metrics.go` patterns, `migrations/vector/*`, VectorChord test harness | Move into `pkg/indexer/semanticsearch` |
| Encoding lookup, predicate handling, memory concurrency, supported dimensions, error text, observability attributes | Adapt to `(encoder name, dimension)` scopes, notifier waits, BYO query vectors, JSONB-equivalent filtering, and index/encoding attribution |
| `plugin.go`, `indexer.go`, `event.go`, `client.go`, `search_service.go`, `grpc/search.proto` and generated files, plugin/indexer/text-query tests and example wiring | Delete |

Rationale: importing the old package would couple the new service to a sealed `EmbedAction` vocabulary, name-only encoder lookup, and embedding-shaped errors/metrics, while the new contract needs dimension-aware scopes, a notifier, and new proto messages. Moving keeps the working VectorChord SQL and position semantics without preserving the obsolete plugin API. Migration ownership moves with the schema: `internal/migrator/migrator.go` SHALL import the new migrations package; one migration set per vector DB avoids `schema_migrations` collisions. Migrations SHALL be applied by the migrator command with a DDL-capable DSN, not by service startup with the runtime app DSN. The moved `positions` table SHALL be re-keyed from the legacy `index_id` uniqueness to the deterministic consumer name derived from `(domain, stream, index)`; this is internal schema mechanics required by the consumer-identity decision, not a compatibility surface. Down migrations SHALL unwind the re-keyed schema.

### Decision: Migrator CLI uses nested repository verbs

The operator surface SHALL be `./migrator primary up|down|version` and `./migrator vector up|down|version`.
Flat forms (`primary`, `down`, `version`, `vector`, `vector-down`, `vector-version`) are retired. Rationale:
the two repositories get identical rituals and the verb is explicit; the old flat family existed because vector
was retrofitted beside the original primary commands. DSN rules are unchanged.

### Decision: Migration observability is owned by the migrator, not the service

Schema migrations are applied by `./migrator vector up|down|version`, which wraps the third-party
`golang-migrate` library. The service observability requirement covers runtime store applies, vector
writes, search, and version; it SHALL NOT require spans or metrics from the migrator. Instrumenting
`golang-migrate` would mean wrapping or forking a library this project does not own, and the cost is
not justified. Operators observe migration state through the command output and
`./migrator vector version`; schema correctness is guarded by migration round-trip tests. Rationale:
keep the telemetry contract on code this project owns and avoid coupling service observability to a
dependency's internal lifecycle.

### Decision: View-specialized split: client pump, service store/search
The semantic-search service does not watch PGCQRS. It owns vectorized storage and exposes `SemanticSearchStore` and `SemanticSearchQuery` gRPC services. The worker client owns the view-style pump.

**Reuse directly**
- `query2.Query` with one `OnKind(...)` per declared kind; no wildcard watch.
- `indexer.Pump` / `indexer.Wire` / PGCQRS consumer lock + position semantics for consumption, replay/resume, dedup, and state transitions.
- Views-like read parity where it fits: `Version` and lag visibility (`last_indexed_event_id`).
- Views-like write parity: one `ApplyMutations` RPC per handled event, carrying an event ID and 1:N mutations or skip.

**Specialize**
- Store is vector K/V projection state `(scope, encoding, key) -> embedding + text + metadata + event_id`, not `views.Store` generic entity KV.
- Query is similarity search by query vector, not `GetEntity`.
- The pump handler calls the store RPC synchronously and returns to the pump only after the call succeeds; skip/no-op outcomes also apply a store write for position.

**Deltas to note for future view-protocol evolution**
- Views write directly through a store adapter; semantic search writes through the same shape of RPC so the vector DB URL stays out of app code.
- Views `Persist` writes mutations and `consumer_positions` in one transaction; `SemanticSearchStore.ApplyMutations` MUST do the same. The pump's own heartbeat is the same view-engine mechanism and is ordered, not atomic, with that store write. The vector-store position is reporting/version state only and SHALL NOT feed pump resume or worker control flow.
- Replay safety stays with the pump engine plus in-order last-write-wins mutations, exactly as in KV views; no separate vector-store `(scope,event_id)` dedup guard is introduced. Replays MUST be safe to reapply and MUST NOT be rejected solely because `event_id <= vector position`. Workers MUST emit deterministic mutations for a given `(scope, event_id)`; non-deterministic projections can regress state on replay because there is no dedup guard.

### Decision: Declared interest is bound to index identity
`semanticsearch.WithWorker` SHALL accept the kinds it can project and register one `OnKind` per kind, mirroring `views.OnKind`. The tuple `(domain, stream, index)` is the projection identity; its declared kind set is stable for that identity. A caller that needs a different kind set SHALL use a new index name. The service and client derive the same deterministic consumer name from `(domain, stream, index)` using exactly `semanticsearch-<domain>.<stream>.<index>`; the name is not a wire field and is not backward-compatible with the legacy `embedding-...` name. Holder labels, when supplied through a `WithHolder` option for observability, do not change that consumer, lock partition, or stored position. `last_indexed_event_id` therefore means the last processed event for the declared interest, not the last event in the stream. Waits on an event kind outside that interest do not resolve; this matches KV views. Rationale: no wildcard extension is needed, position semantics stay comparable to the client's own event IDs for watched kinds, and changing interest cannot silently skip previously unmatched events under the same position.

### Decision: Worker handler mirrors KV views
A worker callback receives `v1.Envelope` and raw JSON for one declared-kind event, computes its BYO projection, and calls `SemanticSearchStore.ApplyMutations` with `Skip` or 1:N `Upsert`/`Delete` mutations. The pump advances only after that call succeeds. Workers do not retry submissions on their own. Recoverable failures follow `indexer.HandlerError` semantics: release/reacquire the PGCQRS consumer lock, resume from stored position, and re-deliver the event. Non-recoverable failures stop the pump. Rationale: this is the same boundary KV views use; an independent task queue or submission retry layer would permit out-of-order commits and duplicate engine responsibility.

### Decision: PGCQRS consumer lock is the sole authority
There is no service-local worker lease and no holder/lock ID in the worker contract. The pump uses the existing PGCQRS consumer lock keyed by the deterministic consumer name; additional worker instances for the same index wait on that lock and take over after loss or release. Different index scopes are separate lock partitions and may run concurrently. Additional replicas provide standby/takeover availability rather than parallel processing for one index, because all replicas contend for the same PGCQRS lock. Rationale: mirrors KV views exactly and avoids a second lease with separate recovery semantics.

### Decision: PGCQRS consumer position is the sole resume authority (closed)
**Formal position for this change:** The shared pump resumes from the PGCQRS consumer position associated with the derived consumer name. The vector-store position is reported as `last_indexed_event_id` and used for version waits only; it is never a pump resume input. Workers SHALL NOT compare, reset, or reconcile the two positions. Recovery is framework-driven: the pump re-delivers events after the authoritative resume position, and deterministic last-write-wins mutations make redelivery harmless. This closes the dual-position question for v1. Vector-authoritative resume, worker-side position guards, and cross-store reconciliation are rejected alternatives requiring a separate future change.

### Decision: semantic-search gRPC endpoint is trusted-network in v1 (closed)
**Formal position:** Any client able to reach the semantic-search gRPC endpoint MAY call store and query RPCs, including `ApplyMutations` and `Version`. This change introduces no per-client credentials, per-method authorization, or separate mutation listener. That matches the existing KV view trust model. Authentication and authorization are deferred to a systematic cross-cutting follow-up; interceptor/hook extension points remain available, and this trust boundary is not subject to revision inside this change.

### Decision: operator URL names are closed
**Formal position:** `semantic-search.url` remains the config key and `PGCQRS_SEMANTIC_SEARCH_ENABLED` the activation env override. `PGCQRS_SEMANTIC_SEARCH_STORE_URL` names the vector-store endpoint and is service/migrator-only; `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` names the client endpoint override. No `PGCQRS_SEMANTIC_SEARCH_URL` alias is retained in v1. Operator docs SHALL present these names in a single table that distinguishes store DSN from client endpoint. **Scheme-less DSN form, consistent with core `PGCQRS_STORAGE_POSTGRES_URL`:** `user:pass@host:port/db?sslmode=disable`; service prepends `postgres://` and migrator `pgx://`, so a full `postgres://`/`postgresql://` DSN is not currently accepted. Full-DSN support is deferred to a future configuration update.

### Decision: legacy vector data is discarded and rebuilt (closed)
**Formal position:** No data-preserving migration from the legacy embedding schema to the dimension-aware semantic-search schema is in scope. Existing `embedding-*` vector data, encoder registrations, and positions are not imported. Operators SHALL point the new service and migrator at a fresh vector database or explicitly unwind the legacy schema. New workers rebuild indexes by replaying watched events from the authoritative PGCQRS consumer position under the new `semanticsearch-<domain>.<stream>.<index>` consumer identity. This closes the compatibility question; a data-preserving migration is a separate follow-up.

### Decision: K/V vectorized state with opaque key
The storage contract is key/value oriented. `key` is opaque to the service and meaningful to the worker/client projection convention. `Upsert` carries `key`, `encoding`, `vector`, `text`, and `metadata_json`; `Delete` carries `key` and `encoding`. One source event may affect multiple keys. Rationale: supports 1:N document fan-out and keeps identity semantics flexible while vector/provider interfaces evolve. Alternative: fixed identity/entity model. Rejected as too restrictive for early v1.

### Decision: Logical dimensions are padded into fixed storage tables
`Encoding.dimension` is the logical encoder dimension and MUST be positive. Storage tables use fixed physical dimensions (384, 768, 1024, 2560, 4096). For logical dimension `d`, the store selects the smallest physical dimension `P >= d`, right-pads write and query vectors with zeros to length `P`, and records `d` in the encoding scope. Cosine similarity is unchanged by identical zero padding. Writes and searches MUST use the same logical `d` for a given encoding scope; a mismatch fails validation. Logical dimensions above the largest table are unsupported. Zero vectors SHALL be rejected on write and query. Rationale: keeps fast fixed-dimension VectorChord indexes while letting client helpers such as `fnv1a` choose any positive dimension; no runtime DDL per dimension.

### Decision: Query is vector-only; read API is views-consumer-like
`SemanticSearchQuery` exposes `Search` and `Version`. `SearchRequest` requires `query_vector` and `Encoding`; it does not accept remote text queries in v1. `SearchResponse` returns results, echoes encoding searched, includes `last_indexed_event_id` for the index's declared interest (including skip/no-op events), and carries a `status`. `SearchRequest` may specify `until_version` and `timeout_ms`; the service waits server-side until the index reaches that position or the relative timeout expires, mirroring views' `UntilVersionConstraint`. `after_version` reports Stale without waiting; unlike views' `AfterConstraint`, it compares index position rather than entity version. Rationale: no server embedding dependency; clear contract; views-like lag/version visibility without client-side polling, with that position-based delta recorded explicitly.

### Decision: Version waits use an index-scoped notifier
`until_version` waits SHALL be driven by a process-local, index-scoped notifier keyed by `(domain,stream,index)`, notified after each store apply transaction (including skip/no-op) commits the vector-store position. Co-hosted and standalone registries use the same notifier contract; clients do not poll. `after_version` compares the response position directly and never waits. Until shared-store wait coordination exists, deployments SHALL run one active search-service instance per index for wait correctness; multiple replicas sharing a vector store remain unsupported for version waits, although worker handoff via the PGCQRS consumer lock remains supported. Rationale: follows the service-side `internal/service/views.NotifierRegistry` wait pattern (`views.Notifier` is the in-process client callback registry) and avoids pulling `Position` in a loop, which the current embedding store alone cannot support.

### Decision: Views-style connectivity with two explicit client entry points
Add `SemanticSearchConnectivity`/`SemanticSearchFeature` in `pkg/v1`, parallel to `ViewConnectivity`/`LockConnectivity`, with `Memory` and `GRPC` backends. `v1.System.SemanticSearch()` returns a configured subsystem owned by the system; `semanticsearch.WithWorker(ctx, sys, spec, ...)` and `semanticsearch.WithQuery(ctx, sys, ...)` consume that subsystem, except when an explicit `WithMemory(...)` backend override is supplied. They live in `pkg/indexer/semanticsearch`, not the retired `pkg/indexer/embedding`, keeping the BYO worker/query surface separate from the deleted host-compiled constructor. The worker client also needs the PGCQRS stream and consumer-lock transport, exactly as `views.With` does; the query client needs only semantic-search service connectivity. A memory transport advertises a `Memory` capability marker and `v1.System.SemanticSearch()` auto-configures one shared in-memory vector backend. `WithMemory(...)` remains available as an explicit override, not as a requirement. For `GRPC`, the default is the pgcqrs transport connection (same URL/service, simplest co-hosted path). `v1.Config` loads `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL`; `SystemFromConfig()` dials that dedicated endpoint and registers it with the system, which owns and closes the connection. TLS reuses the pgcqrs gRPC CA/TLS convention (`PGCQRS_GRPC_CA`). HTTP is unsupported for workers. Configured endpoints work without a semantic-search transport feature, including query-only hosts whose pgcqrs transport is HTTP; the feature-backed pgcqrs connection is used only when no endpoint is configured. The override affects semantic-search RPCs only; worker clients still require a pgcqrs memory/gRPC transport for pump, watch, and consumer-lock operations, so HTTP worker clients remain unsupported. Rationale: preserves `views.With` ergonomics without overloading `embedding`, keeps vector DB URLs out of app code, and supports standalone/co-hosted deployment.

### Decision: Returned clients are domain implementations, not wire passthroughs
`WithWorker` and `WithQuery` return domain-facing client implementations that bring the protocol to life: the worker
client owns `OnKind` registration, pump lifecycle, callback dispatch, store-apply shaping, cancellation and error
propagation, with no independent retries; the query client owns typed results/options (`TopK`, `MinScore`,
`Predicates`), status mapping (OK/Stale/Timeout), gRPC-to-context error translation, and staleness helpers (`After`,
`UntilIndexed`) that map to wire fields. They are not thin wrappers over generated stubs. Rationale: matches `views.RemoteReader`/`GetOption`/`Result`, keeps polling and wire shaping out of application code, and gives the system one owner for connection lifecycle and observability.

Backend selection is resolved once at client construction behind a package-internal interface: the gRPC implementation owns wire shaping and generated clients, while the memory implementation calls the shared `Store` directly. Worker and query clients depend only on that seam, so no call site branches on backend kind. Rationale: keeps transport details out of lifecycle and query-shaping code and makes the seam explicit.

### Decision: Service runtime and activation
The service runtime serves store/query gRPC services against a configured vector store. The pgcqrs
service MAY co-host those services only when `semantic-search.enabled` is true and `semantic-search.url` is set; neither the block nor `PGCQRS_SEMANTIC_SEARCH_ENABLED` defaults to on, and no services are registered by default. A dedicated standalone container runs the same service runtime wiring with `semantic-search.url`; no upstream PGCQRS URL is needed because the pump lives in worker clients, and the standalone service SHALL NOT connect to the core PGCQRS database. Env overrides are `PGCQRS_SEMANTIC_SEARCH_ENABLED` and `PGCQRS_SEMANTIC_SEARCH_STORE_URL`; no `vector-*` config or env names are introduced. `PGCQRS_SEMANTIC_SEARCH_STORE_URL` names the vector store endpoint: the migrator invocation SHALL use a DDL-capable DSN, while the service runtime SHALL use a DML-capable DSN; operators may supply different credentials for those phases. For semantic-search settings, env overrides SHALL be applied after `CFG_PRIMARY` JSON parsing so they retain override precedence; co-hosting is available in the default monolith deployment only when explicitly enabled, not enabled by default. In-memory backends are supplied by the service runtime for tests and simple hosts and require no URL; that path is distinct from pgcqrs co-hosting and the standalone container, which both require an explicit store URL. Rationale: operator surface matches the semantic-search subsystem, keeps existing PGCQRS config untouched, and provides a dedicated deployment boundary; multi-replica wait coordination is deferred.

The service runtime SHALL live in `pkg/indexer/semanticsearch/service` as `runtime.go`, not in a separate
`host` package: `service.Runtime`, `service.RuntimeConfig`, `service.NewRuntime`, and the `Register`,
`Store`, `Notifiers`, `Close`, and `Serve` methods. Rationale: the former package/type names
stuttered and produced vague constructor/config call sites, while `host` is also the word used for
applications deploying semantic search. The service package already owns the handlers and notifier
registry, so co-locating the runtime keeps both deployment topologies on one contract without a
dedicated import alias. For co-hosting, the gRPC port resolves activation at construction and retains
only the resulting runtime; it does not keep the semantic-search DSN after wiring the handlers.

### Decision: Co-hosted service uses in-process gRPC handlers
Co-hosted semantic search SHALL NOT dial the pgcqrs listener over localhost. It SHALL register `SemanticSearchStore` and `SemanticSearchQuery` handlers in-process with the pgcqrs gRPC server. Worker clients still use the pgcqrs transport for pump/lock operations; the co-hosted service itself has no PGCQRS upstream connection. Rationale: one protocol implementation, no self-dial, no startup-ordering or TLS detour for the service.

### Decision: Both deployment topologies are supported and tested
Co-hosted and standalone hosts serve identical store/query gRPC contracts over the same vector-store code. The standalone topology is a dedicated container in the deployment configuration, configured with its own store URL; example clients use `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` when targeting it and never receive a store URL.

| Mode | Service process | Client semantic-search endpoint | What it proves |
|---|---|---|---|
| A | pgcqrs co-hosted | default pgcqrs gRPC connection, no override | default co-hosted path |
| B | pgcqrs co-hosted | `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` pointed at the same co-hosted gRPC listener | configured-subsystem resolution only, not a second deployment |
| C | standalone | `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` pointed at the dedicated listener | standalone path |

All three modes keep the pump and PGCQRS consumer lock on the worker's PGCQRS transport, use the same store/query contract, and use one active search-service instance per index for waits. Rationale: the default monolith stays simple, the configured endpoint path is exercised without adding another service, and the standalone path provides a dedicated deployment boundary; multi-replica version waits remain deferred.

### Decision: Release publishes the standalone image from cross-compiled binaries
The release workflow SHALL cross-compile `cmd/semantic-search` for each supported Linux target with `release.sh`,
then use `cmd/semantic-search/Dockerfile` to package the matching
`cmd/semantic-search/${TARGETARCH}_${TARGETOS}` static binary into scratch images for `linux/amd64` and
`linux/arm64`. CI SHALL push versioned Docker Hub and GHCR tags alongside the existing service and migrator
images and SHALL NOT compile Go inside the image. Rationale: published images use the exact binaries from the
release archive, avoid dual build paths, and reuse the existing multi-platform release staging.

## Protocol Baseline (draft)

```proto
syntax = "proto3";
package semanticsearch.v1;
option go_package = "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc";

// View-specialized store RPC. The client pump owns the PGCQRS consumer lock
// and calls this once per handled event, like views.PGStore.Persist. The
// consumer name is derived from scope on both sides and is not sent.
service SemanticSearchStore {
  rpc ApplyMutations(ApplyMutationsRequest) returns (ApplyMutationsResponse);
}

// Read/search API, views-consumer-like.
service SemanticSearchQuery {
  rpc Search(SearchRequest) returns (SearchResponse);
  rpc Version(VersionRequest) returns (VersionResponse);
}

message IndexScope {
  string domain = 1;
  string stream = 2;
  string index  = 3;
}

message Encoding {
  string encoder   = 1; // v1: BYO label; service validates storage constraints, not semantics
  uint32 dimension = 2; // positive logical dimension; equals vector length, pads to smallest fixed table
}

message ApplyMutationsRequest {
  IndexScope scope   = 1;
  int64      event_id = 2;

  oneof outcome {
    EmbeddingMutations mutations = 3;
    Skip               skip      = 4;
  }
}

message ApplyMutationsResponse {
  int64 last_indexed_event_id = 1;
}

message EmbeddingMutations {
  // One source event may affect multiple keys (1:1 common, 1:N allowed).
  repeated Upsert upserts = 1;
  repeated Delete deletes = 2;
}

message Upsert {
  string         key      = 1; // opaque to service; meaningful to worker/client
  Encoding       encoding = 2;
  repeated float vector   = 3; // packed proto3 float32
  string         text     = 4;
  bytes          metadata_json = 5; // JSON object
}

message Delete {
  string   key      = 1;
  Encoding encoding = 2;
}

message Skip {
  string reason = 1;
}

enum SearchStatus {
  SEARCH_STATUS_OK      = 0;
  SEARCH_STATUS_STALE   = 1;
  SEARCH_STATUS_TIMEOUT = 2;
}

message SearchRequest {
  IndexScope     scope        = 1;
  Encoding       encoding     = 2;
  repeated float query_vector = 3; // required in v1; BYO vector
  int32          top_k        = 4; // non-negative; zero selects service default
  optional float min_score    = 5;
  bytes          predicates_json = 6; // JSON object containment filter
  int64          until_version = 7; // wait for last_indexed_event_id >= version
  int64          timeout_ms    = 8; // non-negative relative wait budget; zero disables waiting
  int64          after_version = 9; // report Stale when behind, without waiting; ignored when until_version is set
}

message SearchResponse {
  repeated SearchResult results = 1;
  Encoding              encoding = 2;
  int64                 last_indexed_event_id = 3;
  SearchStatus          status   = 4;
}

message SearchResult {
  int64  event_id = 1;
  string key      = 2;
  string text     = 3;
  bytes  metadata_json = 4;
  float  score    = 5;
}

message VersionRequest { IndexScope scope = 1; }
message VersionResponse { int64 last_indexed_event_id = 1; }
```

Wait status note: `timeout_ms` 0 disables waiting, not the `until_version` check itself. A satisfied target returns OK; an unsatisfied target returns Timeout. `after_version` remains a non-waiting Stale check.

## Risks / Trade-offs

- [Worker availability stalls indexing] → The PGCQRS consumer lock TTL and heartbeat make stalls visible; another worker instance can take over on lock loss. Operational docs cover consumer identity and lag monitoring.
- [Worker disconnect/failure semantics - recorded, same as views] → Store-apply failures follow `indexer.HandlerError` semantics, same as view-projection pump handlers. Recoverable errors release/reacquire the consumer lock, back off, resume from stored position, and re-deliver the event; non-recoverable errors stop the pump. No independent retries beyond pump recovery. Do not revisit unless views/pump contract changes.
- [Duplicate/replayed event delivery] → Pump resume/dedup plus in-order last-write-wins mutations; no separate vector-store position guard. Event IDs outside declared interest never enter the pump.
- [Declared interest changes] → Bound to index identity; a changed kind set requires a new index name and gets its own consumer position. Accidentally reusing an index name with different kinds can mix vector state under that index, so docs and tests call out the rule.
- [BYO encoding divergence] → Encoding is explicit data in writes/searches; v1 validates storage constraints, not semantic compatibility. Encoder plugin registry/capabilities are out of scope for v1 (future separate change).
- [Metadata filtering scope - recorded, v1 minimal] → `metadata_json` is stored/returned per embedding; metadata SHOULD be minimal, filter-oriented, and include entity-resolution keys (e.g. entity type/id) so clients can resolve results. `predicates_json` is optional JSON-object containment subset match (same baseline as existing embedding store); omitted/empty object means no filter; invalid JSON, JSON `null`, or non-object payloads return a clear validation error, and memory matching MUST be recursively JSONB-equivalent with type-sensitive values. Advanced predicate operators (path/`in`, OR, ranges, WireMatcher-style metadata matchers) are deferred. Improvement note: future matcher expansion should layer richer operators on this containment baseline without breaking v1 payloads.
- [Config sprawl] → One `semantic-search` block plus `PGCQRS_SEMANTIC_SEARCH_*` env covers activation and store URL; client endpoint override stays `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL`; app code never receives a store URL or an upstream PGCQRS URL for the service.
- [Moved storage inherits old assumptions] → Logical dimensions now zero-pad into the fixed tables, so common model sizes work without per-dimension DDL; dimensions above 4096 remain unsupported. Before reuse, resolve memory/PG predicate parity and map races, logical-versus-physical scope lookup, and embedding-shaped errors/metrics. Kind-specific watch with no wildcard is resolved by declaring kinds at `WithWorker`; unregistered kinds do not advance position.
- [Delta retires existing main spec] → `embedding-indexer-framework` is retired via REMOVED requirements; archive/sync deletes it only after its still-valid behaviors are covered by `semantic-search-service` and `semantic-search-client`.
- [Authz unspecified] → v1 SHALL trust every client able to reach the semantic-search gRPC endpoint, including `ApplyMutations`; no per-method authorization, credentials, or split listeners are introduced. Keep gRPC interceptors/hooks extensible; authentication and authorization will be revisited systematically as a cross-cutting concern in a separate follow-up change.

## Migration Plan

1. Land proto/contract baseline (`SemanticSearchStore.ApplyMutations`, `SemanticSearchQuery`, shared messages) and generated code; remove the old embedding search proto from `gen-grpc.sh` and delete its generated files.
2. Move the vector store, VectorChord migrations, positions, errors, and observability patterns from `pkg/indexer/embedding` into `pkg/indexer/semanticsearch`; adapt encoding scopes, predicates, dimensions, notifier waits, and error/metric names.
3. Implement store and query handlers over the vector store with deterministic consumer identity, atomic mutation+position writes, and notifier-driven waits. No service pump or worker lock.
4. Add `v1` semantic-search connectivity feature and `semanticsearch.WithWorker`/`WithQuery` domain clients. The worker client declares kinds, builds the `query2` pump against the pgcqrs transport, and calls the store RPC; the query client supports search/version calls and version-wait options.
5. Add service runtime wiring, `semantic-search` activation config/env, a dedicated standalone container in `docker-compose.yaml`, move migrator schema ownership, delete `pkg/indexer/embedding` and its plugin/text-query tests, replace the semantic-search example and embedding systest path with the default BYO-worker flow, and update docs/dev scripts.
6. Add integration/system tests for memory, co-hosted gRPC, and standalone gRPC topologies.
7. Rollback: if migration reveals issues, disable semantic-search subsystem activation/co-host registration while keeping PGCQRS core unaffected; v1 contract remains client-pump BYO vector.

## Sibling Parity and Worked Example (R5)

### Sibling parity

The embedding column describes retired source material, not a maintained sibling.

| Capability | `views` | Legacy embedding (source) | `semantic-search-hosting` (this change) | Decision |
|---|---|---|---|---|
| Client entry | `views.With(ctx, sys, proj, ...)` | host-compiled plugin/pump | `semanticsearch.WithWorker` and `WithQuery`, domain-facing clients | Adopt |
| Connectivity | `v1.ViewConnectivity` via transport feature | N/A | `v1.System.SemanticSearch()` subsystem from memory+gRPC transport or config endpoint | Adopt |
| Kind interest | `OnKind(...)` registrations | plugin action vocabulary | declared kinds -> one `OnKind` per kind; bound to index identity | Adopt |
| Memory mode | per-client in-memory store built by `views.With` | `MemoryStore` | system-owned shared in-memory backend; `WithMemory(...)` explicit override | Adopt-with-delta |
| Remote gRPC | same pgcqrs gRPC conn | embeddable search handler | same pgcqrs conn default; config-loaded `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` override; system-owned override conn; `PGCQRS_GRPC_CA` reuse | Adopt |
| Co-host access | in-process transport | host callback | co-hosted store/query handlers in-process; no self-dial and no upstream PGCQRS URL in the service | Adopt-with-delta |
| Version/lag | `Version`, constraints, WatchChanges version | `last_indexed_event_id` | `Version` RPC + `last_indexed_event_id` and status in search; `until_version`/`timeout_ms` wait; matching kinds only | Adopt |
| Streaming attach | `WatchChanges` server->client | none for remote worker | none; client pump invokes the worker callback synchronously | Adopt |
| Worker ownership | pump consumer lock (consumer/holder, TTL) | host-compiled single pump | same pgcqrs consumer lock via client pump; standbys contend on that lock | Adopt |
| Read shape | `GetEntity`/KV | `Search` text query | `Search(query_vector)` + `Version`; no GetEntity | Intentional delta |
| Write shape | `ApplyMutations` via store/pump | plugin actions applied by indexer | `SemanticSearchStore.ApplyMutations` 1:N upsert/delete/skip, called by client pump handler | Adopt-with-delta |
| Replay safety | pump dedup + in-order last-write-wins | pump dedup | same KV pattern; no extra vector-store position guard | Adopt |
| App secrets | no DB URL in app | host had DB/runtime wiring | no vector DB URL; worker uses existing PGCQRS transport, query client needs only service URL | Adopt |

### Worked example bar (sign-off)

Target shape: replace the current host-compiled plugin example; small, same order as `examples/view-projection`, with no
infrastructure boilerplate leaking into app logic.

```text
examples/semantic-search (replacement)
- delete legacy plugin-only files: encoder.go, plugin.go, search.go, store.go
- config: operator service config supplies semantic-search block (enabled/url); example app reads only service URLs; memory mode is auto-configured by the system
- setup: resolve clients via semanticsearch.WithWorker/WithQuery(...) over v1.System.SemanticSearch()
- worker: declare typed kinds with OnKind("...", handler), run a view-style pump, and for each
          task extract text, embed via fnv1a.NewEncoder(d).Encode(text), and return
          Upsert/Delete/Skip through ApplyMutations before the pump advances
- query: Search(query_vector, UntilIndexed(eventID, timeout)) + print results, status, last_indexed_event_id
- constraints: no explicit lock acquisition, no task stream, no store URL, no polling, service URLs only
```

Acceptance bar: example demonstrates the default semantic-search contract, not framework plumbing; comparable size/order
to `examples/view-projection`; BYO-encoder path visible but simple helper keeps the demo runnable.

## Decisions Closed (formerly open)

- **EventEnvelope fields**: removed from the wire contract; the pump callback receives `v1.Envelope` with RFC3339/RFC3339Nano `When` and raw JSON. No extra metadata/headers in v1; adding them is a future compatible client API extension if a concrete worker need appears.
- **Co-host PGCQRS access**: co-hosted service registers store/query handlers in-process; no self-dial and no upstream PGCQRS URL in the service. Worker clients use the pgcqrs transport directly, like views.
- **Baseline encoder home**: `pkg/indexer/semanticsearch/fnv1a`, named for FNV-1a feature hashing; not in the core `semanticsearch` package and not in `embedding`.
- **Example fate**: replace `examples/semantic-search` rather than adding a parallel example. Delete the obsolete plugin, encoder, search-service, and store-switch files; the example uses service URLs only.
- **Activation config names**: `semantic-search` block (`enabled`, `url`) with `PGCQRS_SEMANTIC_SEARCH_ENABLED` and `PGCQRS_SEMANTIC_SEARCH_STORE_URL` env overrides; `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` is the client endpoint override. No `PGCQRS_SEMANTIC_SEARCH_URL` alias, `vector-*` names, or upstream `*-pgcqrs-url` names in the v1 operator surface.
- **Event interest and position scope**: clients declare kinds at `WithWorker`; the pump advances only for matching events; interest is bound to index identity and changing kinds requires a new index name. No wildcard watch is added.
- **Worker routing / standalone scaling**: no service-local worker lease or task stream. The worker client owns the pgcqrs consumer lock through the pump; replicas contend for that lock, matching KV views.
- **Submission replay/idempotency**: follow KV views. The pump handler applies mutations via `ApplyMutations` synchronously with no independent worker retries and no separate vector-store position guard; pump dedup plus in-order last-write-wins mutations provide replay safety.
- **Encoder plugin registry/capabilities**: out of scope for v1. v1 requires BYO vectors; any server-owned encoder/plugin registry is a separate future change and must not alter the v1 BYO-vector contract.
- **Authz policy**: v1 trusts all connecting clients for store and query, including `ApplyMutations`; no credentials, per-method authorization, or split listeners are introduced. Store/query gRPC services keep interceptor/hook extension points; authentication and authorization will be revisited systematically as a cross-cutting concern in a separate follow-up change.
