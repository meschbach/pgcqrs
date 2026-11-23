package embedding

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// IndexerClient is the lifecycle handle embedding.With returns, mirroring
// views.ProjectionClient: pump state, a clean Close, and error reporting.
type IndexerClient interface {
	// WaitForState blocks until the pump reaches the target state or the
	// context is canceled. Lock loss and recovery surface through states.
	WaitForState(ctx context.Context, target indexer.PumpState) error
	// State returns the pump's current state.
	State() indexer.PumpState
	// Close stops the pump and releases its lock. The resulting cancellation
	// is the expected shutdown path, not a failure.
	Close() error
	// LastError returns the pump's terminal error, or nil if it has not failed.
	LastError() error
	// Errors receives pump failures; the channel closes when the pump exits.
	Errors() <-chan error
}

// With wires an embedding indexer against the given system and starts its
// pump — the pattern of views.With. The transport's declared lock
// connectivity selects the consumer-lock wire (in-process for memory, remote
// for gRPC); options are the pump's (WithHolder, WithTTL, WithSlug). The
// store must already have its schema applied (MigrateVectorDB or
// ./migrator vector).
func With(ctx context.Context, sys *v1.System, index Index, plugin Plugin, store Store, opts ...PumpOption) (IndexerClient, error) {
	lockWire, ok := sys.Transport.(v1.LockWireFeature)
	if !ok {
		return nil, fmt.Errorf("transport %T does not declare lock connectivity", sys.Transport)
	}
	connectivity := lockWire.LockConnectivity()
	switch {
	case connectivity.GRPC != nil:
		return startClient(ctx, sys, v1.NewGrpcWire(connectivity.GRPC), index, plugin, store, opts)
	case connectivity.Memory:
		return startClient(ctx, sys, v1.NewMemoryWire(sys.Transport), index, plugin, store, opts)
	default:
		return nil, fmt.Errorf("transport %T exposes no lock connectivity (memory or gRPC required)", sys.Transport)
	}
}

// Client manages the lifecycle of one running embedding indexer pump. It is
// generic over the lock type, mirroring views.Client; With instantiates the
// backend, so hosts see the non-generic IndexerClient.
type Client[L indexer.Lock] struct {
	pump    *Pump[L]
	cancel  context.CancelFunc
	lastErr atomic.Value
	errChan chan error
}

// startClient assembles the pump on the resolved wire and runs it.
func startClient[L indexer.Lock](ctx context.Context, sys *v1.System, wire indexer.Wire[L], index Index, plugin Plugin, store Store, opts []PumpOption) (IndexerClient, error) {
	pump, err := NewPump[L](ctx, sys, wire, index, plugin, store, opts...)
	if err != nil {
		return nil, err
	}

	client := &Client[L]{pump: pump, errChan: make(chan error, 1)}
	pumpCtx, cancel := context.WithCancel(ctx)
	client.cancel = cancel
	go func() {
		defer cancel()
		// Cancellation — whether from Close or the parent context — is the
		// expected shutdown path, not a pump failure.
		if err := pump.Run(pumpCtx); err != nil && !errors.Is(err, context.Canceled) {
			client.lastErr.Store(err)
			select {
			case client.errChan <- err:
			default:
			}
		}
		close(client.errChan)
	}()
	return client, nil
}

// WaitForState blocks until the pump reaches the target state or the context
// is canceled.
func (c *Client[L]) WaitForState(ctx context.Context, target indexer.PumpState) error {
	return c.pump.WaitForState(ctx, target)
}

// State returns the pump's current state.
func (c *Client[L]) State() indexer.PumpState {
	return c.pump.State()
}

// Close stops the pump and releases its lock. The pump exits with its
// context's cancellation — the expected shutdown path — which is not
// surfaced through LastError or Errors.
func (c *Client[L]) Close() error {
	if c.cancel != nil {
		c.cancel()
	}
	return nil
}

// LastError returns the pump's terminal error, or nil if it has not failed.
func (c *Client[L]) LastError() error {
	if v := c.lastErr.Load(); v != nil {
		if err, ok := v.(error); ok {
			return err
		}
	}
	return nil
}

// Errors returns a channel receiving pump failures; the channel closes when
// the pump exits.
func (c *Client[L]) Errors() <-chan error {
	return c.errChan
}

// compile-time check that the backend client satisfies the handle With returns.
var _ IndexerClient = (*Client[*v1.MemoryLock])(nil)
