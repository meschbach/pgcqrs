package semanticsearch

import (
	"context"
	"errors"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// backend is the client-side seam between domain-facing semantic-search clients
// and one transport. Implementations own transport-specific apply, search, and
// version execution; clients own validation, spans, metrics, and lifecycle.
type backend interface {
	Apply(ctx context.Context, index Index, eventID int64, outcome applyOutcome) error
	Search(ctx context.Context, index Index, encoding Encoding, query []float32, cfg searchConfig) (*SearchResults, error)
	Version(ctx context.Context, index Index) (int64, error)
}

// resolveBackend selects the backend once at client construction. An explicit
// memory store wins; otherwise the system-owned semantic-search subsystem
// provides either a gRPC connection or a shared in-memory store. The returned
// backend does not own those resources.
func resolveBackend(sys *v1.System, store Store) (backend, error) {
	if sys == nil || sys.Transport == nil {
		return nil, errors.New("semantic search requires a pgcqrs system transport")
	}
	if store != nil {
		return &memoryBackend{store: store}, nil
	}
	subsystem, err := sys.SemanticSearch()
	if err != nil {
		return nil, err
	}
	if conn := subsystem.GRPCConn(); conn != nil {
		return newGRPCBackend(conn), nil
	}
	if store := subsystem.Store(); store != nil {
		return &memoryBackend{store: store}, nil
	}
	return nil, errors.New("system exposes no semantic-search backend (grpc or memory)")
}
