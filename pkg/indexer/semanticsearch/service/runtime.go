package service

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"
	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
)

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
	store     semanticsearch.Store
	notifiers *NotifierRegistry
	pool      *pgxpool.Pool
}

// NewRuntime creates a runtime. A memory runtime needs no URL; the PostgreSQL
// runtime requires one and uses it only to build the runtime pool. No schema
// migration or upstream PGCQRS connection happens here.
func NewRuntime(ctx context.Context, cfg RuntimeConfig) (*Runtime, error) {
	r := &Runtime{
		ctx:       ctx,
		notifiers: NewNotifierRegistry(),
	}
	if cfg.Memory {
		r.store = semanticsearch.NewMemoryStore()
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
	r.store = semanticsearch.NewPostgresStore(pool)
	return r, nil
}

// Register adds the store and query services to server. Both handlers share
// the runtime's notifier registry so version waits observe local applies.
func (r *Runtime) Register(server grpc.ServiceRegistrar) {
	semanticsearchgrpc.RegisterSemanticSearchStoreServer(server, NewStoreHandler(r.store, r.notifiers))
	semanticsearchgrpc.RegisterSemanticSearchQueryServer(server, NewQueryHandler(r.store, r.notifiers))
}

// Store returns the vector store backing the registered services.
func (r *Runtime) Store() semanticsearch.Store {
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
