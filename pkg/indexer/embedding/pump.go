package embedding

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// ConsumerName derives the consumer name — the lock partition and position
// key — deterministically from the {domain, stream, index} triple. Two
// instances of the same index on the same partition resolve to the same
// consumer name, so the consumer lock prevents them from processing
// concurrently and restarts resume the same stored position.
func ConsumerName(domain, stream, index string) string {
	return fmt.Sprintf("embedding-%s.%s.%s", domain, stream, index)
}

// Pump drives one embedding index partition on the shared indexer pump
// foundation. Lock acquisition (WaitForLock), position resume and dedup,
// watch-driven replay, heartbeating, backoff, the state machine, and
// lock-loss handling are all inherited from indexer.Pump[L]; the embedding
// adapter dispatches each watched event to the plugin and applies the returned
// actions to the vector store.
type Pump[L indexer.Lock] struct {
	inner  *indexer.Pump[L]
	domain string
	stream string
}

// PumpOption configures the pump assembly.
type PumpOption func(*pumpConfig)

type pumpConfig struct {
	ttl    time.Duration
	holder string
	slug   string
}

// WithTTL sets the consumer lock TTL. Defaults to v1.DefaultLockTTL.
func WithTTL(ttl time.Duration) PumpOption {
	return func(o *pumpConfig) { o.ttl = ttl }
}

// WithHolder sets the holder identity labeling which instance holds the lock
// (e.g. a Kubernetes pod name). It never affects the lock partition or the
// stored position: those stay keyed to the derived consumer name. When unset,
// the framework generates a random instance identity.
func WithHolder(name string) PumpOption {
	return func(o *pumpConfig) { o.holder = name }
}

// WithSlug prefixes the derived consumer name with a readability slug, keeping
// the encoding deterministic: two instances of the same index with the same
// slug still resolve to the same partition.
func WithSlug(slug string) PumpOption {
	return func(o *pumpConfig) { o.slug = slug }
}

// NewPump assembles the shared-foundation pump for one {domain, stream, index}
// partition: the plugin's specification drives the query, the consumer name is
// derived from the index identity, and the holder labels the instance. The
// returned pump is ready to Run; the store must already have its schema applied
// (MigrateVectorDB or ./migrator vector).
func NewPump[L indexer.Lock](ctx context.Context, sys *v1.System, wire indexer.Wire[L], index Index, plugin Plugin, store Store, opts ...PumpOption) (*Pump[L], error) {
	cfg := pumpConfig{
		ttl: v1.DefaultLockTTL,
	}
	for _, opt := range opts {
		opt(&cfg)
	}

	if err := sys.Transport.EnsureStream(ctx, index.Domain, index.Stream); err != nil {
		return nil, fmt.Errorf("ensure stream: %w", err)
	}
	stream, err := sys.Stream(ctx, index.Domain, index.Stream)
	if err != nil {
		return nil, fmt.Errorf("create stream: %w", err)
	}

	adapter := NewIndexer(index, plugin, store, stream)
	consumer := ConsumerName(index.Domain, index.Stream, index.Name)
	if cfg.slug != "" {
		consumer = cfg.slug + "-" + consumer
	}
	holder := cfg.holder
	if holder == "" {
		holder = generatedHolder()
	}

	inner := indexer.NewPump(wire, adapter, holder,
		indexer.WithConsumer(consumer),
		indexer.WithTTL(cfg.ttl),
	)
	return &Pump[L]{inner: inner, domain: index.Domain, stream: index.Stream}, nil
}

// generatedHolder produces a random instance identity for the holder label
// when the caller has no meaningful identity to provide.
func generatedHolder() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Fall back to a timestamp-derived identity; the holder is a label, so
		// uniqueness is best-effort, never a correctness property.
		return fmt.Sprintf("embedding-%d", time.Now().UnixNano())
	}
	return "embedding-" + hex.EncodeToString(b[:])
}

// Run starts the event processing loop: acquire the consumer lock, resume from
// the stored position, and process events until the context is canceled or a
// non-recoverable error fails the pump. Returns the context error on
// cancellation.
func (p *Pump[L]) Run(ctx context.Context) error {
	return p.inner.RunWithDomainStream(ctx, p.domain, p.stream)
}

// State returns the current pump state.
func (p *Pump[L]) State() indexer.PumpState {
	return p.inner.State()
}

// OnStateChange registers a callback invoked on every state transition.
// Returns an unsubscribe function.
func (p *Pump[L]) OnStateChange(fn func(context.Context, indexer.PumpStateEvent) error) func() {
	return p.inner.OnStateChange(fn)
}

// WaitForState blocks until the pump reaches the target state or the context
// is canceled. Lock loss and recovery surface through these states.
func (p *Pump[L]) WaitForState(ctx context.Context, target indexer.PumpState) error {
	return p.inner.WaitForState(ctx, target)
}
