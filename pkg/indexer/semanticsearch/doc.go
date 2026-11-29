// Package semanticsearch provides a view-specialized indexer for vector search.
//
// Application workers project PGCQRS events into embeddings; query clients issue
// similarity searches with vectors supplied by the application. The service owns
// vector state, search/version RPCs, and the reported last-indexed position. It
// does not watch PGCQRS, embed text, or own the consumer lock.
//
// # Quick Start
//
// The runnable example at examples/semantic-search shows the complete flow:
//
//   - Load environment configuration into v1.Config and create a v1.System.
//   - Choose an [Index] with domain, stream, and index name.
//   - Declare event kinds with [WithKinds] and a projection with [WithHandler].
//   - Create [WithWorker], wait for `indexer.PumpStateWatching`, then create [WithQuery].
//   - Call [QueryClient.Search] with an [Encoding], a query vector, and options
//     such as [TopK] and [UntilIndexed].
//
// A handler returns [Mutations] with upserts and deletes. A nil or empty result
// records a skip so the index position still advances; use `WorkerClient.Skip`
// when the reason matters. [Index] identity is (domain, stream, index), and the
// declared kind set is bound to that identity. Use a new index name to change it.
//
// # BYO Vectors and Search
//
// Embeddings are supplied by the caller. [Upsert] carries an opaque key, vector,
// text, and minimal metadata; [Delete] removes one key. An [Encoding] is the logical
// (name, dimension) pair that scopes vectors. Search is cosine-only and ordered
// most-similar-first; [SearchResults] reports [Status] as OK, Stale, or Timeout.
// The fnv1a subpackage is a deterministic lexical helper for demos and tests, not
// a server-side embedding service.
//
// # Positions and Waits
//
// The PGCQRS consumer position is the worker resume authority. Vector-store position
// is reported as last_indexed_event_id for version reads and waits. [After] reports
// Stale without waiting; [UntilIndexed] waits server-side for a relative timeout.
// Version waits use a process-local notifier, so deploy one active search-service
// instance per index.
//
// # Topology and Connectivity
//
// [WithWorker] and [WithQuery] resolve a backend from the v1.System semantic-search
// subsystem: in-process memory, the co-hosted gRPC service, or a dedicated
// PGCQRS_SEMANTIC_SEARCH_SERVICE_URL endpoint. Workers still need PGCQRS memory or
// gRPC transport for the pump and consumer lock; a configured endpoint permits
// query-only clients on HTTP hosts. [WithMemory] overrides the configured backend
// for tests.
//
// See docs/semantic-search.md for operator activation, URLs, topologies, and
// migration commands.
//
// # Storage Internals
//
// [MemoryStore] and [PostgresStore] implement the vector [Store]: dimension-aware
// encoding scopes, atomic event mutation and position commits, and store-owned
// positions. [MigrateVectorDB] applies the embedded VectorChord schema with a
// DDL-capable URL; services use a DML-capable URL at runtime.
package semanticsearch
