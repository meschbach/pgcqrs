// Package fnv1a provides a client-side baseline text encoder for lexical
// similarity search. It hashes lowercased whitespace tokens with FNV-1a 32-bit
// feature hashing into term-frequency buckets and L2-normalizes the result so
// vectors can be scored with cosine similarity.
//
// This is a deliberately simple helper for demos and tests. It is not a
// semantic embedding model and not a server-owned vectorizer registry. It has
// no IDF, stemming, synonyms, or context: similarity reflects lexical overlap
// only, not semantic quality. Hash collisions conflate unrelated words into the
// same bucket, and that gets worse at small dimensions; repeated words also
// dominate the vector.
//
// Encode returns a zero vector for empty or whitespace-only text. The service
// rejects zero write and query vectors, so callers must avoid submitting that
// vector. Choosing a dimension that fits the deployment's store/table limits
// is a separate deployment concern.
package fnv1a
