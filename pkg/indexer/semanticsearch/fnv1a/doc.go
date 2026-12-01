// Package fnv1a provides a client-side baseline text encoder for lexical similarity search.
//
// Reach for it in demos and tests that need a deterministic encoder without a model; it is not a
// semantic embedding model or a server-owned vectorizer registry. Use a real embedding client when
// semantic quality matters.
//
// # Mental Model
//
// [Encoder] hashes lowercased whitespace tokens with FNV-1a 32-bit feature hashing into
// term-frequency buckets and L2-normalizes the result. [NewEncoder] sets the vector dimension,
// [Encoder.Encode] produces a vector, and [Encoder.Dimension] reports its length.
//
// # Contracts
//
// Similarity reflects lexical overlap only: no IDF, stemming, synonyms, or context. Hash collisions
// conflate unrelated words, worsening at small dimensions, and repeated words dominate the vector.
// [Encoder.Encode] returns a zero vector for empty or whitespace-only text; the service rejects zero
// write and query vectors, so callers must avoid submitting it. Choosing a dimension that fits the
// deployment's store/table limits is a separate deployment concern.
//
// See examples/semantic-search for a host that projects events with this encoder, and
// docs/semantic-search.md for operator guidance.
package fnv1a
