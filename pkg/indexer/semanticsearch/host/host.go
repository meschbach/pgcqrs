package host

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"
	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/service"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
)

// Config selects the store behind a semantic-search host.
type Config struct {
	// StoreURL is the runtime (DML-capable) vector-store DSN. It is required
	// unless Memory is true.
	StoreURL string
	// Memory selects the in-memory store; StoreURL is ignored in that mode.
	Memory bool
}

// Host owns the vector store and the process-local notifier shared by the
// store and query services.
type Host struct {
	ctx       context.Context
	store     semanticsearch.Store
	notifiers *service.NotifierRegistry
	pool      *pgxpool.Pool
}

// New creates a host. A memory host needs no URL; the PostgreSQL host requires
// one and uses it only to build the runtime pool. No schema migration or
// upstream PGCQRS connection happens here.
func New(ctx context.Context, cfg Config) (*Host, error) {
	h := &Host{
		ctx:       ctx,
		notifiers: service.NewNotifierRegistry(),
	}
	if cfg.Memory {
		h.store = semanticsearch.NewMemoryStore()
		return h, nil
	}
	if cfg.StoreURL == "" {
		return nil, errors.New("semantic-search store URL is required")
	}
	pool, err := pgxpool.New(ctx, cfg.StoreURL)
	if err != nil {
		return nil, fmt.Errorf("create semantic-search store pool: %w", err)
	}
	h.pool = pool
	h.store = semanticsearch.NewPostgresStore(pool)
	return h, nil
}

// Register adds the store and query services to server. Both handlers share
// the host's notifier registry so version waits observe local applies.
func (h *Host) Register(server grpc.ServiceRegistrar) {
	semanticsearchgrpc.RegisterSemanticSearchStoreServer(server, service.NewStoreHandler(h.store, h.notifiers))
	semanticsearchgrpc.RegisterSemanticSearchQueryServer(server, service.NewQueryHandler(h.store, h.notifiers))
}

// Store returns the vector store backing the registered services.
func (h *Host) Store() semanticsearch.Store {
	return h.store
}

// Notifiers returns the registry shared by the store and query handlers.
func (h *Host) Notifiers() *service.NotifierRegistry {
	return h.notifiers
}

// Close releases the host's store resources.
func (h *Host) Close() error {
	if h.pool == nil {
		return nil
	}
	h.pool.Close()
	return nil
}

// Serve registers the services on a new gRPC server and serves listener until
// the host's context ends or the listener fails.
func (h *Host) Serve(listener net.Listener) error {
	server := grpc.NewServer(grpc.StatsHandler(otelgrpc.NewServerHandler()))
	h.Register(server)
	served := make(chan error, 1)
	go func() {
		served <- server.Serve(listener)
	}()

	select {
	case <-h.ctx.Done():
		server.GracefulStop()
		return <-served
	case problem := <-served:
		return problem
	}
}
