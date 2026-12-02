// Package semanticsearch provides worker and query clients for vector-search indexes.
//
// Application code projects PGCQRS events into caller-supplied embeddings and queries them by
// similarity. This package owns client wiring; it does not embed text, implement storage, serve
// RPCs, or apply migrations. Use vector for domain types, vectorpg for durable storage, the
// service subpackage for the server, and fnv1a only as a demo/test helper.
//
// # Mental Model
//
// [WithWorker] registers typed projections with [OnKind] (or raw payloads with [OnRawKind]) and
// runs a pump against the PGCQRS consumer lock; each handler returns [vector.Mutations] or skips.
// [WithQuery] creates a [QueryClient] for search and version reads. [SearchResults] carries matches
// and a [Status] of OK, Stale, or Timeout; [TopK], [After], and [UntilIndexed] shape query calls.
//
// See examples/semantic-search for host wiring and docs/semantic-search.md for operator
// activation, URLs, topologies, and migrations.
//
// # Contracts
//
// [vector.Index] identity is (domain, stream, index), and declared kinds are bound to it; change
// kinds by using a new index name. A kind may be registered only once. A nil or empty handler
// result records a Skip so vector-store position advances. The PGCQRS consumer position is the
// worker resume authority; vector-store position is reporting state returned as
// last_indexed_event_id. Search is cosine-only and ordered most-similar-first. Version waits are
// process-local, so run one active search-service instance per index. Workers require a memory or
// gRPC PGCQRS transport for the pump and lock; a dedicated endpoint permits query-only clients on
// HTTP hosts. [WithHolder] is an observability label only.
package semanticsearch
