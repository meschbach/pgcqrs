package semanticsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/meschbach/pgcqrs/pkg/v1/query2"
	"go.opentelemetry.io/otel/trace"
)

// worker.go does the BYO worker: kind registration, pump construction, callback dispatch, and
// client lifecycle. It must not implement vector storage or wire encoding.

// EventHandler is the raw BYO projection callback used by OnRawKind. Prefer OnKind, which decodes
// the payload into a typed event before calling the handler. EventHandler receives one
// declared-kind event at a time and returns the mutations to apply; nil or empty mutations mean
// Skip. Errors implementing indexer.HandlerError keep pump recovery semantics, so a recoverable
// error re-delivers the event after lock reacquisition.
type EventHandler func(ctx context.Context, envelope v1.Envelope, rawJSON json.RawMessage) (*vector.Mutations, error)

type applyOutcome struct {
	mutations *vector.Mutations
	skip      bool
	reason    string
}

func (o applyOutcome) validate() error {
	if !o.skip || o.mutations == nil {
		return nil
	}
	if len(o.mutations.Upserts) == 0 && len(o.mutations.Deletes) == 0 {
		return nil
	}
	return &vector.ValidationError{Message: "skip outcome cannot carry mutations"}
}

type pumpHandle interface {
	RunWithDomainStream(ctx context.Context, domain, stream string) error
	State() indexer.PumpState
	WaitForState(ctx context.Context, target indexer.PumpState) error
}

type workerClient struct {
	index    vector.Index
	backend  backend
	handlers map[string]EventHandler
	pump     pumpHandle
	cancel   context.CancelFunc
	lastErr  atomic.Value
	errChan  chan error
}

// WithWorker creates a BYO worker for one index. Each OnKind or OnRawKind registration declares an
// event kind and its callback. It resolves semantic-search store connectivity and starts the pump
// against the pgcqrs consumer lock. Holder labels are observability-only; the consumer is always
// vector.ConsumerNameParts(index).
func WithWorker(ctx context.Context, sys *v1.System, index vector.Index, opts ...WorkerOption) (WorkerClient, error) {
	cfg := workerConfig{holder: vector.ConsumerNameParts(index), ttl: v1.DefaultLockTTL}
	for _, opt := range opts {
		if opt != nil {
			opt.applyWorker(&cfg)
		}
	}
	registrations, err := cfg.validated()
	if err != nil {
		return nil, err
	}

	factory, err := buildPumpFactory(sys.Transport, cfg.holder, vector.ConsumerNameParts(index), cfg.ttl)
	if err != nil {
		return nil, err
	}
	backend, err := resolveBackend(sys, cfg.store)
	if err != nil {
		return nil, err
	}
	stream, err := sys.Stream(ctx, index.Domain, index.Stream)
	if err != nil {
		return nil, err
	}

	client := &workerClient{
		index:    index,
		backend:  backend,
		handlers: registrations.handlers,
		errChan:  make(chan error, 1),
	}
	workerIndex := &workerIndexer{stream: stream, kinds: registrations.kinds, handle: client.handle}
	pumpCtx, cancel := context.WithCancel(ctx)
	client.cancel = cancel
	client.pump = factory(workerIndex)
	go client.run(pumpCtx)
	return client, nil
}

// workerIndexer registers one query2.OnKind handler per declared kind. It has
// no wildcard registration, so unwatched events never reach the pump.
type workerIndexer struct {
	stream v1.StreamTransport
	kinds  []string
	handle v1.OnStreamQueryResult
}

// Query builds the declared-interest query consumed by the pump.
func (w *workerIndexer) Query() *query2.Query {
	query := query2.NewQuery(w.stream)
	for _, kind := range w.kinds {
		query.OnKind(kind).Each(w.handle)
	}
	return query
}

func isEmpty(mutations *vector.Mutations) bool {
	return mutations == nil || (len(mutations.Upserts) == 0 && len(mutations.Deletes) == 0)
}

func buildPumpFactory(
	transport v1.Transport,
	holder, consumer string,
	ttl time.Duration,
) (func(indexer.Indexer) pumpHandle, error) {
	feature, ok := transport.(v1.LockWireFeature)
	if !ok {
		return nil, fmt.Errorf(
			"transport %T cannot back a semantic-search worker: consumer locks require memory or gRPC",
			transport,
		)
	}
	connectivity := feature.LockConnectivity()
	options := []indexer.Option{indexer.WithConsumer(consumer), indexer.WithTTL(ttl)}
	switch {
	case connectivity.GRPC != nil:
		conn := connectivity.GRPC
		return func(idx indexer.Indexer) pumpHandle {
			return indexer.NewPump(v1.NewGrpcWire(conn), idx, holder, options...)
		}, nil
	case connectivity.Memory:
		return func(idx indexer.Indexer) pumpHandle {
			return indexer.NewPump(v1.NewMemoryWire(transport), idx, holder, options...)
		}, nil
	default:
		return nil, fmt.Errorf("transport %T exposes no consumer-lock backend (memory or gRPC required)", transport)
	}
}

func (c *workerClient) handle(ctx context.Context, envelope v1.Envelope, rawJSON json.RawMessage) error {
	ctx, span := startClientSpan(ctx, "callback", c.index, nil)
	defer span.End()
	handler := c.handlers[envelope.Kind]
	if handler == nil {
		return c.finishCallback(ctx, span, c.Skip(ctx, envelope.ID, "no handler for kind"))
	}
	mutations, err := handler(ctx, envelope, rawJSON)
	if err != nil {
		return c.finishCallback(ctx, span, err)
	}
	if isEmpty(mutations) {
		return c.finishCallback(ctx, span, c.Skip(ctx, envelope.ID, "no mutations"))
	}
	return c.finishCallback(ctx, span, c.Apply(ctx, envelope.ID, mutations))
}

func (c *workerClient) finishCallback(ctx context.Context, span trace.Span, err error) error {
	finishClientSpan(span, err)
	recordClientOperation(ctx, "callback", c.index, nil, err)
	return err
}

// Apply applies one event's mutations through the semantic-search store. An
// empty mutation set is recorded as a Skip so position still advances.
func (c *workerClient) Apply(ctx context.Context, eventID int64, mutations *vector.Mutations) error {
	if isEmpty(mutations) {
		return c.Skip(ctx, eventID, "no mutations")
	}
	return c.apply(ctx, eventID, applyOutcome{mutations: mutations})
}

// Skip records a declared-kind event as intentionally producing no vectors.
func (c *workerClient) Skip(ctx context.Context, eventID int64, reason string) error {
	return c.apply(ctx, eventID, applyOutcome{skip: true, reason: reason})
}

func (c *workerClient) apply(ctx context.Context, eventID int64, outcome applyOutcome) (err error) {
	ctx, span := startClientSpan(ctx, "apply", c.index, nil)
	defer func() {
		finishClientSpan(span, err)
		recordClientOperation(ctx, "apply", c.index, nil, err)
		span.End()
	}()
	err = c.backend.Apply(ctx, c.index, eventID, outcome)
	return err
}

func (c *workerClient) run(ctx context.Context) {
	defer close(c.errChan)
	err := c.pump.RunWithDomainStream(ctx, c.index.Domain, c.index.Stream)
	c.cancel()
	if err != nil && !errors.Is(err, context.Canceled) {
		c.lastErr.Store(err)
		select {
		case c.errChan <- err:
		default:
		}
	}
}

// WaitForState blocks until the pump reaches the requested state.
func (c *workerClient) WaitForState(ctx context.Context, target indexer.PumpState) error {
	return c.pump.WaitForState(ctx, target)
}

// State reports the pump's current lifecycle state.
func (c *workerClient) State() indexer.PumpState {
	return c.pump.State()
}

// Close cancels the pump without waiting for it to exit.
func (c *workerClient) Close() error {
	if c.cancel != nil {
		c.cancel()
	}
	return nil
}

// LastError returns the pump's terminal error, if any.
func (c *workerClient) LastError() error {
	if value := c.lastErr.Load(); value != nil {
		if err, ok := value.(error); ok {
			return err
		}
	}
	return nil
}

// Errors returns pump failures; the channel closes when the pump exits.
func (c *workerClient) Errors() <-chan error {
	return c.errChan
}

var _ WorkerClient = (*workerClient)(nil)
