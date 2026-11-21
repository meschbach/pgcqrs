package embedding

import (
	"context"
)

// Index identifies an embedding index: the {domain, stream, index} triple
// naming the vector store's indexes row and scoping every store operation.
// The same triple derives the consumer name, so one index's data and one
// index's lock partition share one identity.
type Index struct {
	Domain string
	Stream string
	Name   string
}

// Store provides vector storage for embedding indexes. All operations are
// scoped by the Index identity; embeddings within an index are further scoped
// by the action's (encoder, identity) grain.
//
// Implementations follow the views framework's current-state model: exactly one
// current embedding per (index, encoder, identity), atomic latest-wins writes,
// immediate deletes, and each stored embedding recording the event ID that
// produced it. All of one event's actions — plus that event's position record —
// commit in a single transaction, so a failure partway through an event applies
// none of them and replay of the same event is idempotent.
type Store interface {
	// ApplyEvent applies the actions the plugin produced for one event,
	// atomically: one transaction covering every action and the per-index
	// position upsert. The position upsert is issued even when actions is
	// empty (mirroring the views framework's per-event persist) and only
	// advances, never regresses.
	ApplyEvent(ctx context.Context, index Index, eventID int64, actions []EmbedAction) error
	// ResolveScope validates a search target without embedding: the index
	// must have been written, the encoder registered for it, and the
	// dimension supported. The join stays a pure lookup — never an implicit
	// registration. Search handlers call it before embedding so doomed
	// requests fail before the plugin spends encoder work; Search re-resolves
	// the scope and remains authoritative.
	ResolveScope(ctx context.Context, index Index, encoder string, dimension int) error
	// Search returns the topK embeddings most similar to the query vector
	// under the given encoder, ranked most-similar-first. Score is cosine
	// similarity: higher is more similar. A positive minScore excludes results
	// with a similarity below it; predicates subset-match the stored metadata.
	// The join of index and encoder is a pure lookup: an index that was never
	// written, or an encoder not registered for it, is an error — never an
	// implicit registration.
	Search(ctx context.Context, index Index, encoder string, dimension int, query []float32, topK int, minScore float32, predicates map[string]interface{}) ([]SearchResult, error)
	// Position reports the last processed event ID recorded for the index —
	// store-owned lag reporting, uniform with the views framework's
	// projection version. The position reflects every processed event,
	// including ones that produced no embedding actions.
	Position(ctx context.Context, index Index) (int64, error)
}

// SearchResult is one similarity match. EventID is the event that produced the
// embedding — the stored mutation version, uniform with the views framework's
// entity version; clients fetch full event bodies from pgcqrs separately.
type SearchResult struct {
	EventID  int64
	Identity string
	Text     string
	Metadata map[string]interface{}
	// Score is cosine similarity: higher is more similar.
	Score float32
}
