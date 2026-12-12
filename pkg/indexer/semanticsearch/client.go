package semanticsearch

import (
	"context"
	"fmt"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	"github.com/meschbach/pgcqrs/pkg/indexer"
)

// client.go does define the domain-facing client interfaces and result types. Construction and
// lifecycle live in client_options.go, query.go, and worker.go; this file holds no transport logic.

// Status reports whether a search satisfied its version constraints.
type Status int

const (
	// StatusOK means no version constraint is outstanding.
	StatusOK Status = iota
	// StatusStale means the index has not reached the After target.
	StatusStale
	// StatusTimeout means an UntilIndexed wait expired before its target.
	StatusTimeout
)

// String returns a readable status name.
func (s Status) String() string {
	switch s {
	case StatusOK:
		return "OK"
	case StatusStale:
		return "Stale"
	case StatusTimeout:
		return "Timeout"
	default:
		return fmt.Sprintf("Status(%d)", int(s))
	}
}

// SearchResults is the domain-facing shape of one vector search.
type SearchResults struct {
	// Results contains matches ordered by descending cosine similarity.
	Results []vector.SearchResult
	// Status reports whether the search satisfied its version constraints.
	Status Status
	// LastIndexedEventID is the reported vector-store position, not the pump resume authority.
	LastIndexedEventID int64
	// Encoding is the logical encoding used for the search.
	Encoding vector.Encoding
}

// VectorStore is the storage contract required by semantic-search clients.
// It is defined at the client so concrete stores satisfy it implicitly.
type VectorStore interface {
	// Apply atomically commits one event's mutations and position. Nil or empty mutations still
	// advance position.
	Apply(ctx context.Context, index vector.Index, eventID int64, mutations *vector.Mutations) error
	// Search returns current vectors in one encoding scope, ordered most-similar-first.
	Search(
		ctx context.Context,
		index vector.Index,
		encoding vector.Encoding,
		query []float32,
		topK int,
		minScore float32,
		predicates map[string]any,
	) ([]vector.SearchResult, error)
	// Position reports the last committed event ID, or vector.IndexNotFoundError for an unwritten
	// index.
	Position(ctx context.Context, index vector.Index) (int64, error)
}

// WorkerClient is the lifecycle handle returned by WithWorker. It owns the
// pump and runs the BYO projection callback synchronously with store applies.
type WorkerClient interface {
	// Apply commits one event's mutations. Nil or empty mutations are recorded as a Skip.
	Apply(ctx context.Context, eventID int64, mutations *vector.Mutations) error
	// Skip records a declared-kind event as intentionally producing no vectors.
	Skip(ctx context.Context, eventID int64, reason string) error
	// WaitForState blocks until the pump reaches target or ctx ends.
	WaitForState(ctx context.Context, target indexer.PumpState) error
	// State reports the pump's current lifecycle state.
	State() indexer.PumpState
	// Close cancels the pump without waiting for it to exit.
	Close() error
	// LastError returns the pump's terminal error, or nil before termination or after clean
	// cancellation.
	LastError() error
	// Errors returns terminal pump failures and closes when the pump exits.
	Errors() <-chan error
}

// QueryClient issues vector searches and version reads for one index.
type QueryClient interface {
	// Search issues a vector-only search with typed results and status.
	Search(ctx context.Context, encoding vector.Encoding, query []float32, opts ...SearchOption) (*SearchResults, error)
	// Version reports the vector-store position for the index, not the PGCQRS consumer position.
	Version(ctx context.Context) (int64, error)
	// Close releases client resources. Query clients do not own the backend connection, so it
	// returns nil.
	Close() error
}
