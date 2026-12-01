// Package vectorpg provides PostgreSQL/VectorChord storage for semantic-search vectors.
//
// Use it for durable vector storage; it does not define generic vector types, client wiring, or
// migration operations. Use vector for domain types and the migrator command for schema setup.
//
// # Mental Model
//
// [NewPostgresStore] creates a store over a pgx pool. [PostgresStore.Apply],
// [PostgresStore.Search], and [PostgresStore.Position] implement the storage contract with vector
// domain types. Schema setup belongs to `./migrator vector up`.
//
// # Contracts
//
// [PostgresStore] is safe for concurrent use through pgxpool.Pool. Apply validates all mutations
// before opening a transaction; empty batches still advance position. Search returns
// most-similar-first cosine matches and applies min-score and JSONB containment predicates.
// Position is reporting/version state, not a pump resume authority.
//
// See docs/semantic-search.md for operator configuration and examples/semantic-search for clients.
package vectorpg
