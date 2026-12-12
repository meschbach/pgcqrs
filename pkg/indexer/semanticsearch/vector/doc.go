// Package vector defines the leaf domain types and in-memory store for
// semantic-search vectors.
//
// Reach for it when defining indexes, encodings, mutations, or in-process storage; it does not
// define client wiring, transports, PostgreSQL, or migrations. Use semanticsearch for clients and
// vectorpg for durable storage.
//
// # Mental Model
//
// [Index] identifies one index and derives its consumer name. [Encoding] scopes vectors by encoder
// name and logical dimension; [PhysicalDimension] and [ValidateVector] map that scope to storage.
// [Mutations] carries [Upsert] and [Delete] changes, and [SearchResult] is a ranked match.
// [MemoryStore] applies mutations, searches, and reports position.
//
// # Contracts
//
// Logical dimensions pad to fixed widths in [PhysicalDimensions]; padding preserves cosine scores.
// Position is reporting/version state, not a pump resume authority. Stores keep one current value
// per (index, encoding, key), apply event mutations last-write-wins, and do not dedup by event ID.
//
// See examples/semantic-search for host wiring and docs/semantic-search.md for operator guidance.
package vector
