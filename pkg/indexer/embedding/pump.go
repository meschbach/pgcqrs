package embedding

import (
	"context"
	"errors"
	"time"

	"github.com/meschbach/go-junk-bucket/pkg/emitter"
	indexer "github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// Pump drives the embedding indexer consumer loop.
type Pump struct {
	wire     indexer.Wire[*v1.KeepAlive]
	domain   string
	stream   string
	index    string
	consumer string
	holder   string
	plugin   Plugin
	store    Store
	opts     pumpOptions

	// TODO: use state dispatcher for state change notifications
	state emitter.MutexDispatcher[indexer.PumpStateEvent] // revive:disable-line:unused
}

type pumpOptions struct {
	ttl time.Duration
}

// Option configures a Pump.
type Option func(*pumpOptions)

// WithTTL sets the lock TTL for the pump.
func WithTTL(ttl time.Duration) Option {
	return func(o *pumpOptions) { o.ttl = ttl }
}

// NewPump creates a new Pump with the given options.
func NewPump(wire indexer.Wire[*v1.KeepAlive], domain, stream, index, consumer, holder string, plugin Plugin, store Store, opts ...Option) *Pump {
	o := pumpOptions{ttl: v1.DefaultLockTTL}
	for _, opt := range opts {
		opt(&o)
	}
	return &Pump{
		wire:     wire,
		domain:   domain,
		stream:   stream,
		index:    index,
		consumer: consumer,
		holder:   holder,
		plugin:   plugin,
		store:    store,
		opts:     o,
	}
}

// Run starts the event processing loop.
func (p *Pump) Run(ctx context.Context) error {
	backoff := indexer.NewBackoff()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		retry, err := p.runTick(ctx)
		if err == nil {
			backoff.Reset()
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if retry {
			time.Sleep(backoff.NextBackOff())
			continue
		}
		return err
	}
}

func (p *Pump) runTick(ctx context.Context) (retry bool, retErr error) {
	lock, lockPosition, heartbeatInterval, err := p.wire.WaitForLock(ctx, p.domain, p.stream, p.consumer, p.holder, p.opts.ttl)
	if err != nil {
		return true, err
	}
	defer func() { retErr = errors.Join(retErr, lock.Release(ctx)) }()

	if heartbeatInterval > p.opts.ttl {
		heartbeatInterval = p.opts.ttl
	}

	// Build query based on plugin specification
	// Better approach: get stream from context? Or construct differently - let us look up how it's typically done
	// Actually easier to pass stream transport; but our wire is different. Let us refactor.
	return p.runWithLock(ctx, lock, lockPosition, heartbeatInterval)
}

func (p *Pump) runWithLock(_ context.Context, _ *v1.KeepAlive, _ int64, _ time.Duration) (retry bool, retErr error) {
	// We need the stream transport; but the wire in general case gives us via other means
	// For now, this is a simplified structure
	return false, nil
}
