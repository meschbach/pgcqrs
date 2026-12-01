package v1

import (
	"context"
	"fmt"
	"sync"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	"google.golang.org/grpc"
)

// SemanticSearchVectorStore is the vector-store contract required by the v1
// semantic-search subsystem. It is defined at the consumer so concrete stores
// in pkg/indexer/semanticsearch/vector can satisfy it without depending on v1.
type SemanticSearchVectorStore interface {
	Apply(ctx context.Context, index vector.Index, eventID int64, mutations *vector.Mutations) error
	Search(ctx context.Context, index vector.Index, encoding vector.Encoding, query []float32, topK int, minScore float32, predicates map[string]any) ([]vector.SearchResult, error)
	Position(ctx context.Context, index vector.Index) (int64, error)
}

// SemanticSearchSubsystem is the semantic-search backend associated with a System.
type SemanticSearchSubsystem interface {
	GRPCConn() *grpc.ClientConn
	Store() SemanticSearchVectorStore
	Close() error
}

type semanticSearchSubsystem struct {
	conn      *grpc.ClientConn
	store     SemanticSearchVectorStore
	owned     bool
	closeOnce sync.Once
	closeErr  error
}

func newSemanticSearchSubsystem(conn *grpc.ClientConn, store SemanticSearchVectorStore, owned bool) *semanticSearchSubsystem {
	return &semanticSearchSubsystem{conn: conn, store: store, owned: owned}
}

func (s *semanticSearchSubsystem) GRPCConn() *grpc.ClientConn {
	return s.conn
}

func (s *semanticSearchSubsystem) Store() SemanticSearchVectorStore {
	return s.store
}

func (s *semanticSearchSubsystem) Close() error {
	if !s.owned {
		return nil
	}
	s.closeOnce.Do(func() {
		s.closeErr = s.conn.Close()
	})
	return s.closeErr
}

// SemanticSearchNotSupported indicates that the transport exposes no semantic-search connectivity.
type SemanticSearchNotSupported struct {
	Transport string
}

func (e *SemanticSearchNotSupported) Error() string {
	return fmt.Sprintf("transport %s has no semantic-search connectivity", e.Transport)
}

func (s *System) semanticSearchSubsystem() (SemanticSearchSubsystem, error) {
	s.semanticSearchOnce.Do(func() {
		if s.semanticSearch != nil {
			return
		}
		transport, err := s.semanticSearchFromTransport()
		s.semanticSearch, s.semanticSearchErr = transport, err
	})
	return s.semanticSearch, s.semanticSearchErr
}

func (s *System) semanticSearchFromTransport() (SemanticSearchSubsystem, error) {
	if s.Transport == nil {
		return nil, &SemanticSearchNotSupported{Transport: "<nil>"}
	}
	if semantic, ok := s.Transport.(SemanticSearchFeature); ok {
		connectivity := semantic.SemanticSearchConnectivity()
		if connectivity.GRPC != nil {
			return newSemanticSearchSubsystem(connectivity.GRPC, nil, false), nil
		}
		if connectivity.Memory {
			return newSemanticSearchSubsystem(nil, vector.NewMemoryStore(), false), nil
		}
	}
	return nil, &SemanticSearchNotSupported{Transport: fmt.Sprintf("%T", s.Transport)}
}

// SemanticSearch returns the semantic-search subsystem for the system.
func (s *System) setSemanticSearchSubsystem(subsystem SemanticSearchSubsystem) {
	s.semanticSearchOnce.Do(func() {
		s.semanticSearch = subsystem
	})
}

// SemanticSearch returns the semantic-search subsystem for the system.
func (s *System) SemanticSearch() (SemanticSearchSubsystem, error) {
	return s.semanticSearchSubsystem()
}
