# Semantic Search (Operator Guide)

Semantic search is a view-specialized indexer. Worker clients own the PGCQRS pump and consumer lock;
a separate store/query service owns vector state. This document covers the operator surface: URLs,
activation, topologies, migrations, and the contract assumptions those choices depend on. See
`docs/view-projections.md` for the shared pump model and `docs/system-tests.md` for test topology
details. For application code, start with `pkg/indexer/semanticsearch/doc.go` and the runnable
`examples/semantic-search/main.go`; this guide covers the operator surface.

## Contract and ownership

- The gRPC contract is exactly `semanticsearch.v1.SemanticSearchStore.ApplyMutations` and
  `semanticsearch.v1.SemanticSearchQuery.Search` / `semanticsearch.v1.SemanticSearchQuery.Version`.
  `ApplyMutations` carries one event's `Upsert`/`Delete` mutations (1:N) or `Skip`; commits mutations
  and position atomically; and notifies local version waiters. Search is vector-only and returns
  cosine-ranked results with a status (`OK`, `Stale`, `Timeout`).
- There is no service-owned pump, consumer lock, worker lease, task stream, holder/lock ID, or
  consumer-name field on the wire in v1. Workers declare event kinds to `semanticsearch.WithWorker`,
  which registers one `OnKind` (typed payload) or `OnRawKind` (raw JSON) per kind, runs the pump over
  the PGCQRS memory/gRPC transport, and calls `ApplyMutations` from the handler.
  `semanticsearch.WithQuery` issues search/version calls only.
- Both client and service derive the consumer name as `semanticsearch-<domain>.<stream>.<index>`.
  It is not a wire field. `WithHolder` is an observability label only: it does not change the
  consumer, lock partition, or stored position. Declared interest is bound to that index identity;
  changing the kind set requires a new index name.
- The PGCQRS consumer position is the sole resume authority. The vector-store position is reported
  as `last_indexed_event_id` for version reads and waits, never used by workers to resume. Workers
  do not compare, reset, or reconcile the two positions and have no independent retries. Handler
  failures use `indexer.HandlerError` recovery semantics identical to views; mutations must be
  deterministic per `(scope, event_id)` so replay converges under last-write-wins.
- `until_version` waits are served by a process-local, index-scoped notifier. Deploy **one active
  search-service instance per index**: multi-replica `until_version` waits are unsupported and
  deferred. Extra worker replicas only provide standby/takeover through the PGCQRS consumer lock.
  This notifier is **service-side**; see the pure in-memory exception below.
- The store/query endpoint is **trusted-network only** in v1: any client that can reach it may call
  store and query RPCs, including `ApplyMutations`. There are no per-client credentials, per-method
  authorization, or split listeners. Authentication and authorization are a cross-cutting follow-up.

### Client backend seam

`semanticsearch.WithWorker` and `semanticsearch.WithQuery` resolve one internal backend at client
construction. The gRPC backend owns request/response shaping, gRPC status translation, and wire-level
wait fields; the `v1.System` semantic-search subsystem owns the connection. The memory backend calls
the shared in-process vector store, implements version waits in the framework because there is no service
notifier, and never owns that store. In pure in-memory `memoryBackend` mode (no semantic-search service),
`until_version` is satisfied by **internal 10 ms re-checks of `store.Position`** (`waitForPosition`),
not `service.NotifierRegistry`; callers never poll. An in-memory **service runtime** (`service.Runtime`
memory + gRPC) still uses `service.NotifierRegistry`. (Known cleanup candidate; behavior is unchanged.) Both clients own validation, spans/metrics, and lifecycle, and
the seam is intentionally not public API. These are implementation notes, not operator choices:
topology is still selected by the URLs and config described below.

## Protocol and sequence

The indexer host is the bridge between two independent services. PGCQRS core owns the stream, the
consumer lock, and the resume position. The semantic-search service owns vectors, search, and the
vector-store position. The host is the only process that talks to both.

### Write path (worker)

```mermaid
sequenceDiagram
    autonumber
    participant P as Producer
    participant C as PGCQRS core
    participant W as Worker host
    participant S as Search service
    participant V as Vector store

    P->>C: Submit event
    W->>C: WaitForLock(domain, stream, consumer, ttl)
    C-->>W: LockGranted(position, heartbeat_interval)
    W->>C: KeepAlive open and bind (bidirectional)
    W->>C: Query.Watch(QueryIn with after=position)
    C-->>W: QueryOut(envelope)
    W->>W: OnKind decode and project
    Note over W: handler returns mutations, or nil for Skip
    W->>S: ApplyMutations(scope, event_id, mutations or skip)
    S->>V: Apply vectors and position in one transaction
    V-->>S: committed position
    S->>S: Notifier.Notify(index, event_id)
    S-->>W: last_indexed_event_id
    W->>C: KeepAlive heartbeat(position=event_id)
    C-->>W: lock status, conflict carries current position
    loop next event
        C-->>W: QueryOut
    end
    Note over W,C: on idle, KeepAlive heartbeat repeats the current position
```

`Query.Watch` is **server-streaming**; the bidirectional stream here is the lock `KeepAlive`. The
worker sends `Bind`, `Heartbeat` (carrying its position), and `Release`; the service replies with
lock status and conflicts. `WaitForLock` itself is server-streaming and yields the grant. See
[view-projections.md](view-projections.md#streams) for the shared pump stream model.

The worker's in-memory position advances only after `ApplyMutations` succeeds. A failed apply leaves
the position unchanged. A recoverable handler error drops the lease, backs off, reacquires the lock,
and replays from the last PGCQRS-reported position. The service does not deduplicate by event ID; the
vector position only moves forward, so replay converges under last-write-wins.

### Read path (query)

```mermaid
sequenceDiagram
    autonumber
    participant Q as Query client
    participant S as Search service
    participant N as NotifierRegistry
    participant V as Vector store

    Q->>S: Search(scope, encoding, vector, top_k, min_score, predicates, until_version)
    S->>V: Position(scope)
    alt until_version is above the current position
        S->>N: WaitForVersion(index, target, timeout_ms)
        Note over N: local ApplyMutations calls wake waiters
        N-->>S: reached, or deadline
    end
    S->>V: Search(scope, encoding, vector, top_k, min_score, predicates)
    V-->>S: ranked results
    S->>V: Position(scope)
    V-->>S: last_indexed_event_id
    S-->>Q: results and status OK, Stale, or Timeout
```

`Version` is a single `Position` read and returns the vector-store position. `until_version` waits
are served from the process-local notifier, so only one search-service instance may be active per
index. `after_version` compares the same position and reports `Stale` without waiting.

Storage/domain types live in `pkg/indexer/semanticsearch/vector`; PostgreSQL storage lives in
`pkg/indexer/semanticsearch/vectorpg`. Migrations stay in `pkg/indexer/semanticsearch/migrations` and
are applied only by `./migrator vector`. Consumer-owned narrow interfaces sit at `v1`, semantic-search
clients, and service handlers so concrete stores do not define the interfaces they satisfy.

## URL table

Keep these three names distinct; none is an alias for another.

| Name | Used by | Meaning and constraints |
|------|---------|-------------------------|
| `PGCQRS_SERVICE_URL` (pgcqrs HTTP/gRPC service listener) | Workers and default gRPC query clients | Existing PGCQRS gRPC endpoint for pump, watch, and consumer lock, and the default semantic-search endpoint when co-hosted. Co-hosted clients need no semantic-specific override, but they still need the pgcqrs endpoint and its credentials/CAs as applicable. |
| `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` | Clients only | Client endpoint override loaded by `v1.Config`, used to configure the `System`'s semantic-search subsystem before any client is created. It permits query-only clients on HTTP hosts (workers still require a pgcqrs memory/gRPC transport). The `System` owns and closes that connection, reusing `PGCQRS_GRPC_CA` TLS settings. Distinct from the service's store URL. |
| `semantic-search.url` / `PGCQRS_SEMANTIC_SEARCH_STORE_URL` | Service and migrator only | Vector-store endpoint. The migrator uses a DDL-capable credential; runtime uses a DML-capable credential; distinct credentials per phase are allowed. Never reuse the primary PGCQRS database URL. Same physical database server with a different schema is user-managed and is not implicitly supported. **Scheme-less** `user:pass@host:port/db?sslmode=disable`, matching core `PGCQRS_STORAGE_POSTGRES_URL`; service prepends `postgres://` and migrator `pgx://`. A full `postgres://`/`postgresql://` DSN is not currently accepted (it would double-prepend); full-DSN support is deferred to a future configuration update, consistent with core. |

Example applications receive **no** store URL in any topology; they use service URLs only.

## Activation and runtime config

The `semantic-search` JSON block lives beside `storage` in the pgcqrs config:

```json
{
  "storage": { "primary": { "url": "pgcqrs:secret@localhost:5432/pgcqrs" } },
  "semantic-search": {
    "enabled": false,
    "url": "pgcqrs:secret@vchord:5432/pgcqrs_vector?sslmode=disable"
  }
}
```

- Co-hosting requires both `enabled: true` and a non-empty `url`. The subsystem is **off by default**;
  no store/query services are registered otherwise. Environment overrides are
  `PGCQRS_SEMANTIC_SEARCH_ENABLED` and `PGCQRS_SEMANTIC_SEARCH_STORE_URL`, applied after `CFG_PRIMARY`
  JSON parsing; when set, env wins. Co-hosting registers handlers in-process and never self-dials
  localhost or connects to an upstream PGCQRS service.
- The standalone command reads `CFG_SEMANTIC_SEARCH` (or `CFG_PRIMARY` if unset), requires a store
  URL, and serves `SemanticSearchStore`/`SemanticSearchQuery` on
  `PGCQRS_SEMANTIC_SEARCH_LISTENER_ADDRESS` (default `0.0.0.0:9003`):

  ```bash
  export CFG_SEMANTIC_SEARCH=/etc/pgcqrs/semantic-search.json
  export PGCQRS_SEMANTIC_SEARCH_STORE_URL='pgcqrs:secret@vchord:5432/pgcqrs_vector?sslmode=disable'
  ./semantic-search
  ```

  It does not connect to the core PGCQRS database. In-memory hosts used by tests need no URL, but
  pgcqrs co-host and standalone registration both require an explicit store URL.

## Deployment topologies

| Mode | Service process | Client semantic endpoint | Purpose |
|------|-----------------|--------------------------|---------|
| Memory | `v1.System.SemanticSearch()` auto-configures one shared in-process backend | None | Unit tests and simple hosts |
| A | pgcqrs co-hosted | Default pgcqrs gRPC connection, no override | Default co-hosted path |
| B | pgcqrs co-hosted | `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` pointed at the same co-hosted gRPC listener | Configured-subsystem resolution only, not a second deployment |
| C | Standalone `semantic-search` service | `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` pointed at the dedicated listener | Dedicated deployment boundary |

The dev Compose stack includes a `semantic-search` container publishing gRPC on host port `26003`
with its own vector-store URL (`docker-compose.yaml`). The pgcqrs container also enables co-hosted
semantic search with that same runtime store URL. All service modes use the same store/query
contract, and all workers keep pump and consumer lock on their PGCQRS transport. `run-examples.sh`
exercises memory, A, B, and C without giving the example a store URL. Release builds publish
`meschbach/pgcqrs-semantic-search:<tag>` and the matching `ghcr.io` image from the cross-compiled
Linux binaries.

## Migrations and legacy data

```bash
export PGCQRS_SEMANTIC_SEARCH_STORE_URL='postgres:admin-secret@vchord:5432/pgcqrs_vector?sslmode=disable'
./migrator vector up              # apply vector schema; --url '<DDL DSN>' also works
./migrator vector version         # report applied version
./migrator vector down            # unwind one migration
```

Migrations are applied by the migrator command with a DDL-capable DSN, **never at service startup**
with the runtime DML DSN. This split is why the dev stack gives the migrator a superuser DSN and the
service a DML-only role (`deploy/docker-compose/vchord/setup.sql`). Static SQL cannot
interpolate environment variables; operator instructions there name the env var but the SQL grants
remain explicit. The migrator wraps a third-party migration library and is intentionally outside the
service's span/metric contract: observe schema state with `./migrator vector version` and the
command output. Schema correctness is covered by migration round-trip tests.

There is no schema translation or data-preserving migration from legacy embedding data. Encoder
registrations, vectors, and positions from `embedding-*` indexes are discarded. Use a fresh vector
database or explicitly unwind the legacy schema:

```bash
for _ in 1 2 3 4 5 6; do ./migrator vector down; done
./migrator vector up              # recreate the current schema, including positions keyed by consumer
```

`./dev.sh db-vector-dev` performs that full unwind when it detects an existing vector schema. After
unwinding, rebuild indexes by worker replay from the authoritative PGCQRS consumer position under the
new consumer name.

## Encoding, search, and predicates

- Encoding is a logical `(encoder, dimension)` pair. `dimension` must be positive; writes zero-pad
  to the smallest fixed physical table `>= d` (384, 768, 1024, 2560, 4096) and record `d`. Write and
  query dimensions must match; dimensions above 4096 are rejected, as are zero vectors.
- `fnv1a` is a client-side lexical hashing helper, not a service vectorizer registry: it hashes
  lowercased whitespace tokens into term-frequency buckets and L2-normalizes. It has collisions,
  no IDF/stemming/synonyms/context, and repeated words dominate. Empty text produces a zero vector
  that the service rejects, so callers must avoid it. Store/table limits are a separate deployment
  concern.
- `metadata_json` should stay minimal and include entity-resolution keys (for example, entity type
  and id) so clients can resolve results. `predicates_json` is a JSON-object containment filter:
  nested objects and arrays are matched recursively with type-sensitive values; omitted or empty
  means no filter; invalid JSON, JSON `null`, and non-object payloads are validation errors.
  Advanced operators (path/`in`, OR, ranges, richer matchers) are deferred.
- `until_version` waits for `last_indexed_event_id` with a relative `timeout_ms` (zero disables
  waiting); an unsatisfied target returns `Timeout`. `after_version` reports `Stale` without waiting
  and is ignored when `until_version` is set. `top_k` is non-negative and zero selects the service
  default.

## Local verification

```bash
./dev.sh up                 # build, unit tests, migrations, containers, examples, system tests
./dev.sh storage-integ      # storage integration tests, including semanticsearch
./dev.sh db-vector-dev      # apply vector schema with the DDL-capable dev DSN
./dev.sh db-vector-version  # report vector schema version
./dev.sh semantic-search    # run the example in memory mode (no store URL in the app process)
./dev.sh examples           # all example topologies
```

Target a specific topology manually with the example app (it never receives a store URL):

```bash
# A: co-hosted, no override (requires semantic-search activation in the pgcqrs config)
PGCQRS_SERVICE_TRANSPORT=grpc PGCQRS_SERVICE_URL=localhost:26001 \
  go run ./examples/semantic-search

# B: co-hosted, override to the same listener
PGCQRS_SERVICE_TRANSPORT=grpc PGCQRS_SERVICE_URL=localhost:26001 \
  PGCQRS_SEMANTIC_SEARCH_SERVICE_URL=localhost:26001 \
  go run ./examples/semantic-search

# C: standalone container on its dedicated listener
PGCQRS_SERVICE_TRANSPORT=grpc PGCQRS_SERVICE_URL=localhost:26001 \
  PGCQRS_SEMANTIC_SEARCH_SERVICE_URL=localhost:26003 \
  go run ./examples/semantic-search
```
