package semanticsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/meschbach/pgcqrs/pkg/v1/query2"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
)

// EventHandler is the BYO projection callback. It receives one declared-kind
// event at a time and returns the mutations to apply; nil or empty mutations
// mean Skip. Errors implementing indexer.HandlerError keep pump recovery
// semantics, so a recoverable error re-delivers the event after lock reacquisition.
type EventHandler func(ctx context.Context, envelope v1.Envelope, rawJSON json.RawMessage) (*Mutations, error)

type applyOutcome struct {
	mutations *Mutations
	skip      bool
	reason    string
}

type pumpHandle interface {
	RunWithDomainStream(ctx context.Context, domain, stream string) error
	State() indexer.PumpState
	WaitForState(ctx context.Context, target indexer.PumpState) error
}

type workerClient struct {
	index    Index
	applyFn  func(context.Context, int64, applyOutcome) error
	handler  EventHandler
	pump     pumpHandle
	cancel   context.CancelFunc
	owned    *grpc.ClientConn
	closeOne sync.Once
	closeErr error
	lastErr  atomic.Value
	errChan  chan error
}

// WithWorker creates a BYO worker for one index. It declares event kinds,
// resolves semantic-search store connectivity, and starts the pump against the
// pgcqrs consumer lock. Holder labels are observability-only; the consumer is
// always ConsumerNameParts(index).
func WithWorker(ctx context.Context, sys *v1.System, index Index, opts ...WorkerOption) (WorkerClient, error) {
	cfg := workerConfig{holder: ConsumerNameParts(index), ttl: v1.DefaultLockTTL}
	for _, opt := range opts {
		if opt != nil {
			opt.applyWorker(&cfg)
		}
	}
	if len(cfg.kinds) == 0 {
		return nil, &ValidationError{Message: "worker requires at least one declared kind"}
	}

	backend, err := resolveBackend(sys, cfg.store)
	if err != nil {
		return nil, err
	}
	applyFn, err := buildApply(backend, index)
	if err != nil {
		return nil, errors.Join(err, backend.close())
	}
	factory, err := buildPumpFactory(sys.Transport, cfg.holder, ConsumerNameParts(index), cfg.ttl)
	if err != nil {
		return nil, errors.Join(err, backend.close())
	}
	stream, err := sys.Stream(ctx, index.Domain, index.Stream)
	if err != nil {
		return nil, errors.Join(err, backend.close())
	}

	client := &workerClient{
		index:   index,
		applyFn: applyFn,
		handler: cfg.handler,
		owned:   backend.ownedConn,
		errChan: make(chan error, 1),
	}
	workerIndex := &workerIndexer{stream: stream, kinds: orderedKinds(cfg.kinds), handle: client.handle}
	pumpCtx, cancel := context.WithCancel(ctx)
	client.cancel = cancel
	client.pump = factory(workerIndex)
	go client.run(pumpCtx)
	return client, nil
}

func orderedKinds(kinds []string) []string {
	ordered := append([]string(nil), kinds...)
	sort.Strings(ordered)
	return ordered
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

func buildApply(backend resolvedBackend, index Index) (func(context.Context, int64, applyOutcome) error, error) {
	switch backend.kind {
	case backendGRPC:
		store := semanticsearchpb.NewSemanticSearchStoreClient(backend.conn)
		return func(ctx context.Context, eventID int64, outcome applyOutcome) error {
			request, err := applyRequest(index, eventID, outcome)
			if err != nil {
				return err
			}
			_, err = store.ApplyMutations(ctx, request)
			return err
		}, nil
	case backendMemory:
		return func(ctx context.Context, eventID int64, outcome applyOutcome) error {
			mutations := outcome.mutations
			if outcome.skip || mutations == nil {
				mutations = &Mutations{}
			}
			return backend.store.Apply(ctx, index, eventID, mutations)
		}, nil
	default:
		return nil, fmt.Errorf("unknown semantic-search backend %d", int(backend.kind))
	}
}

func applyRequest(index Index, eventID int64, outcome applyOutcome) (*semanticsearchpb.ApplyMutationsRequest, error) {
	request := &semanticsearchpb.ApplyMutationsRequest{Scope: wireScope(index), EventId: eventID}
	if outcome.skip {
		request.Outcome = &semanticsearchpb.ApplyMutationsRequest_Skip{Skip: &semanticsearchpb.Skip{Reason: outcome.reason}}
		return request, nil
	}
	mutations, err := wireMutations(outcome.mutations)
	if err != nil {
		return nil, err
	}
	request.Outcome = &semanticsearchpb.ApplyMutationsRequest_Mutations{Mutations: mutations}
	return request, nil
}

func wireMutations(mutations *Mutations) (*semanticsearchpb.EmbeddingMutations, error) {
	out := &semanticsearchpb.EmbeddingMutations{}
	if mutations == nil {
		return out, nil
	}
	for _, upsert := range mutations.Upserts {
		encoding, err := wireEncoding(upsert.Encoding)
		if err != nil {
			return nil, err
		}
		metadata, err := marshalObject(upsert.Metadata, "metadata_json")
		if err != nil {
			return nil, err
		}
		out.Upserts = append(out.Upserts, &semanticsearchpb.Upsert{
			Key:          upsert.Key,
			Encoding:     encoding,
			Vector:       upsert.Vector,
			Text:         upsert.Text,
			MetadataJson: metadata,
		})
	}
	for _, deletion := range mutations.Deletes {
		encoding, err := wireEncoding(deletion.Encoding)
		if err != nil {
			return nil, err
		}
		out.Deletes = append(out.Deletes, &semanticsearchpb.Delete{Key: deletion.Key, Encoding: encoding})
	}
	return out, nil
}

func isEmpty(mutations *Mutations) bool {
	return mutations == nil || (len(mutations.Upserts) == 0 && len(mutations.Deletes) == 0)
}

func buildPumpFactory(transport v1.Transport, holder, consumer string, ttl time.Duration) (func(indexer.Indexer) pumpHandle, error) {
	feature, ok := transport.(v1.LockWireFeature)
	if !ok {
		return nil, fmt.Errorf("transport %T cannot back a semantic-search worker: consumer locks require memory or gRPC", transport)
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
	if c.handler == nil {
		return c.finishCallback(ctx, span, c.Skip(ctx, envelope.ID, "no handler configured"))
	}
	mutations, err := c.handler(ctx, envelope, rawJSON)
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
func (c *workerClient) Apply(ctx context.Context, eventID int64, mutations *Mutations) error {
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
	err = c.applyFn(ctx, eventID, outcome)
	if err != nil {
		err = translateError(ctx, err, c.index, Encoding{})
	}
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

// Close stops the pump and closes an endpoint-override connection this client
// owns. A pgcqrs transport connection is never closed here.
func (c *workerClient) Close() error {
	if c.cancel != nil {
		c.cancel()
	}
	c.closeOne.Do(func() {
		if c.owned != nil {
			c.closeErr = c.owned.Close()
		}
	})
	return c.closeErr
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
