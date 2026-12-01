package semanticsearch

import (
	"context"
	"errors"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// backend.go does client-side backend selection and defines the domain-client seam. Wire shaping
// lives in backend_grpc.go and grpc_wire.go; this file must not import a concrete transport.

// backend is the client-side seam between domain-facing semantic-search clients
// and one transport. Implementations own transport-specific apply, search, and
// version execution; clients own validation, spans, metrics, and lifecycle.
type backend interface {
	Apply(ctx context.Context, index vector.Index, eventID int64, outcome applyOutcome) error
	Search(
		ctx context.Context,
		index vector.Index,
		encoding vector.Encoding,
		query []float32,
		cfg searchConfig,
	) (*SearchResults, error)
	Version(ctx context.Context, index vector.Index) (int64, error)
}

// resolveBackend selects the backend once at client construction. An explicit
// memory store wins; otherwise the system-owned semantic-search subsystem
// provides either a gRPC connection or a shared in-memory store. The returned
// backend does not own those resources.
func resolveBackend(sys *v1.System, store VectorStore) (backend, error) {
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
