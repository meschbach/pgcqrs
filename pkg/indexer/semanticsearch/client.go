package semanticsearch

import (
	"context"
	"fmt"

	"github.com/meschbach/pgcqrs/pkg/indexer"
)

// Status reports whether a search satisfied its version constraints.
type Status int

const (
	// StatusOK means no version constraint is outstanding.
	StatusOK Status = iota
	// StatusStale means an After constraint is behind the index position.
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
	Results            []SearchResult
	Status             Status
	LastIndexedEventID int64
	Encoding           Encoding
}

// WorkerClient is the lifecycle handle returned by WithWorker. It owns the
// pump and runs the BYO projection callback synchronously with store applies.
type WorkerClient interface {
	Apply(ctx context.Context, eventID int64, mutations *Mutations) error
	Skip(ctx context.Context, eventID int64, reason string) error
	WaitForState(ctx context.Context, target indexer.PumpState) error
	State() indexer.PumpState
	Close() error
	LastError() error
	Errors() <-chan error
}

// QueryClient issues vector searches and version reads for one index.
type QueryClient interface {
	Search(ctx context.Context, encoding Encoding, query []float32, opts ...SearchOption) (*SearchResults, error)
	Version(ctx context.Context) (int64, error)
	Close() error
}
