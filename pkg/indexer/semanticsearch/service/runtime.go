package service

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/jackc/pgx/v5/pgxpool"
	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vectorpg"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
)

// runtime.go does store selection, handler registration, serving, and lifecycle. It does not run
// schema migrations or connect to PGCQRS; those remain operator and host responsibilities.

// RuntimeStore is the vector-store contract required by the service runtime.
type RuntimeStore interface {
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

// RuntimeConfig selects the store behind a semantic-search service runtime.
type RuntimeConfig struct {
	// StoreURL is the runtime (DML-capable) vector-store DSN. It is required
	// unless Memory is true.
	StoreURL string
	// Memory selects the in-memory store; StoreURL is ignored in that mode.
	Memory bool
}

// Runtime owns the vector store and the process-local notifier shared by the
// store and query services.
type Runtime struct {
	ctx       context.Context
	store     RuntimeStore
	notifiers *NotifierRegistry
	pool      *pgxpool.Pool
}

// NewRuntime creates a runtime. A memory runtime needs no URL; the PostgreSQL runtime requires
// StoreURL. It does not apply schema migrations or connect to PGCQRS.
func NewRuntime(ctx context.Context, cfg RuntimeConfig) (*Runtime, error) {
	r := &Runtime{
		ctx:       ctx,
		notifiers: NewNotifierRegistry(),
	}
	if cfg.Memory {
		r.store = vector.NewMemoryStore()
		return r, nil
	}
	if cfg.StoreURL == "" {
		return nil, errors.New("semantic-search store URL is required")
	}
	pool, err := pgxpool.New(ctx, cfg.StoreURL)
	if err != nil {
		return nil, fmt.Errorf("create semantic-search store pool: %w", err)
	}
	r.pool = pool
	r.store = vectorpg.NewPostgresStore(pool)
	return r, nil
}

// Register adds the store and query services to server. Both handlers share
// the runtime's notifier registry so version waits observe local applies.
func (r *Runtime) Register(server grpc.ServiceRegistrar) {
	semanticsearchgrpc.RegisterSemanticSearchStoreServer(server, NewStoreHandler(r.store, r.notifiers))
	semanticsearchgrpc.RegisterSemanticSearchQueryServer(server, NewQueryHandler(r.store, r.notifiers))
}

// Store returns the vector store backing the registered services.
func (r *Runtime) Store() RuntimeStore {
	return r.store
}

// Notifiers returns the registry shared by the store and query handlers.
func (r *Runtime) Notifiers() *NotifierRegistry {
	return r.notifiers
}

// Close releases the runtime's store resources.
func (r *Runtime) Close() error {
	if r.pool == nil {
		return nil
	}
	r.pool.Close()
	return nil
}

// Serve registers the services on a new gRPC server and serves listener until
// the runtime's context ends or the listener fails.
func (r *Runtime) Serve(listener net.Listener) error {
	server := grpc.NewServer(grpc.StatsHandler(otelgrpc.NewServerHandler()))
	r.Register(server)
	served := make(chan error, 1)
	go func() {
		served <- server.Serve(listener)
	}()

	select {
	case <-r.ctx.Done():
		server.GracefulStop()
		return <-served
	case problem := <-served:
		return problem
	}
}
