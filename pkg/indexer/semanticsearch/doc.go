// Package semanticsearch provides the reusable vector store behind the
// semantic-search service: dimension-aware encoding scopes, atomic event
// mutation applies, cosine similarity search, and store-owned positions.
//
// A store is scoped by an [Index] triple whose deterministic consumer name is
// shared with the worker's PGCQRS consumer lock. The vector-store position is
// reporting state for version reads; the PGCQRS consumer position remains the
// sole resume authority. Two implementations are available: [MemoryStore] for
// unit tests and in-memory hosts, and [PostgresStore] backed by VectorChord.
// The schema is owned by embedded migrations applied with [MigrateVectorDB].
package semanticsearch
