package v1

import (
	"fmt"
	"sync"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/model"
	"google.golang.org/grpc"
)

// SemanticSearchSubsystem is the semantic-search backend associated with a System.
type SemanticSearchSubsystem interface {
	GRPCConn() *grpc.ClientConn
	Store() model.Store
	Close() error
}

type semanticSearchSubsystem struct {
	conn      *grpc.ClientConn
	store     model.Store
	owned     bool
	closeOnce sync.Once
	closeErr  error
}

func newSemanticSearchSubsystem(conn *grpc.ClientConn, store model.Store, owned bool) *semanticSearchSubsystem {
	return &semanticSearchSubsystem{conn: conn, store: store, owned: owned}
}

func (s *semanticSearchSubsystem) GRPCConn() *grpc.ClientConn {
	return s.conn
}

func (s *semanticSearchSubsystem) Store() model.Store {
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

func (s *System) setSemanticSearchSubsystem(subsystem SemanticSearchSubsystem) {
	s.semanticMu.Lock()
	defer s.semanticMu.Unlock()
	s.semanticSearch = subsystem
}

// SemanticSearch returns the semantic-search backend configured for this system.
func (s *System) SemanticSearch() (SemanticSearchSubsystem, error) {
	s.semanticMu.Lock()
	defer s.semanticMu.Unlock()
	if s.semanticSearch != nil {
		return s.semanticSearch, nil
	}
	feature, ok := s.Transport.(SemanticSearchFeature)
	if !ok {
		return nil, &SemanticSearchNotSupported{Transport: fmt.Sprintf("%T", s.Transport)}
	}
	connectivity := feature.SemanticSearchConnectivity()
	switch {
	case connectivity.GRPC != nil:
		s.semanticSearch = newSemanticSearchSubsystem(connectivity.GRPC, nil, false)
	case connectivity.Memory:
		s.semanticSearch = newSemanticSearchSubsystem(nil, model.NewMemoryStore(), false)
	default:
		return nil, fmt.Errorf("transport %T exposes no semantic-search backend (grpc or memory)", s.Transport)
	}
	return s.semanticSearch, nil
}
