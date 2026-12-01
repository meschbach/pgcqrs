package vector

import "fmt"

// store.go defines the core vector domain types and consumer naming. It does not implement
// storage or validation.

// Index identifies one semantic-search index: the {domain, stream, index}
// triple that determines the consumer name and scopes every store operation.
type Index struct {
	Domain string
	Stream string
	Name   string
}

// ConsumerName derives the deterministic consumer name for an index. Client
// holder labels never change it, and it is never carried as a separate wire
// field.
func ConsumerName(domain, stream, name string) string {
	return fmt.Sprintf("semanticsearch-%s.%s.%s", domain, stream, name)
}

// ConsumerNameParts derives the deterministic consumer name from an [Index].
func ConsumerNameParts(index Index) string {
	return ConsumerName(index.Domain, index.Stream, index.Name)
}

// Encoding is the logical (encoder name, dimension) scope of a vector. The
// dimension is the caller's logical dimension; storage pads it to a fixed
// physical dimension without changing cosine scores.
type Encoding struct {
	Encoder   string
	Dimension int
}

// Upsert stores one key's current vector, text, and metadata under an encoding.
type Upsert struct {
	Key      string
	Encoding Encoding
	Vector   []float32
	Text     string
	Metadata map[string]any
}

// Delete removes one key from an encoding scope. A delete for an encoding that
// has never been written is a no-op.
type Delete struct {
	Key      string
	Encoding Encoding
}

// Mutations is one event's vector changes. Upserts and deletes are applied
// last-write-wins in order, together with the event's position, in one
// transaction.
type Mutations struct {
	Upserts []Upsert
	Deletes []Delete
}

// SearchResult is one similarity match. EventID is the event that produced the
// current value of the key; clients fetch full event bodies from pgcqrs
// separately. Score is cosine similarity, where higher is more similar.
type SearchResult struct {
	EventID  int64
	Key      string
	Text     string
	Metadata map[string]any
	Score    float32
}
