package semanticsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type handledEvent struct {
	envelope v1.Envelope
	raw      []byte
}

type failingStore struct {
	VectorStore
	mu       sync.Mutex
	failNext int
	calls    atomic.Int64
}

func (f *failingStore) Apply(ctx context.Context, index vector.Index, eventID int64, mutations *vector.Mutations) error {
	f.mu.Lock()
	shouldFail := f.failNext > 0
	if shouldFail {
		f.failNext--
	}
	f.calls.Add(1)
	f.mu.Unlock()
	if shouldFail {
		return &indexer.RecoverableError{Err: errors.New("store unavailable")}
	}
	return f.VectorStore.Apply(ctx, index, eventID, mutations)
}

type grpcSemanticMemoryLockTransport struct {
	v1.Transport
	conn *grpc.ClientConn
}

func (g *grpcSemanticMemoryLockTransport) SemanticSearchConnectivity() v1.SemanticSearchConnectivity {
	return v1.SemanticSearchConnectivity{GRPC: g.conn}
}

func (g *grpcSemanticMemoryLockTransport) LockConnectivity() v1.LockConnectivity {
	return v1.LockConnectivity{Memory: true}
}

func (g *grpcSemanticMemoryLockTransport) WaitForLock(
	ctx context.Context, domain, stream, consumer, holder string, ttl time.Duration,
) (v1.LockLease, int64, time.Duration, error) {
	waiter, ok := g.Transport.(interface {
		WaitForLock(context.Context, string, string, string, string, time.Duration) (v1.LockLease, int64, time.Duration, error)
	})
	if !ok {
		return nil, 0, 0, errors.New("transport does not support WaitForLock")
	}
	return waiter.WaitForLock(ctx, domain, stream, consumer, holder, ttl)
}

func awaitStorePosition(t *testing.T, store VectorStore, index vector.Index, target int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		position, err := store.Position(ctx, index)
		var missing *vector.IndexNotFoundError
		if err != nil && !errors.As(err, &missing) {
			require.NoError(t, err)
		}
		if position >= target {
			return
		}
		select {
		case <-ctx.Done():
			require.NoError(t, ctx.Err())
			t.Fatal("timed out waiting for semantic-search position")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func awaitCounter(t *testing.T, counter *atomic.Int64, target int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		if counter.Load() >= target {
			return
		}
		select {
		case <-ctx.Done():
			require.NoError(t, ctx.Err())
			t.Fatal("timed out waiting for handler calls")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func awaitWorkerState(t *testing.T, worker WorkerClient, target indexer.PumpState) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	require.NoError(t, worker.WaitForState(ctx, target))
}

func workerUpserts(eventID int64) *vector.Mutations {
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}
	return &vector.Mutations{Upserts: []vector.Upsert{{
		Key:      fmt.Sprintf("doc-%d", eventID),
		Encoding: encoding,
		Vector:   []float32{1, 0, 0},
		Text:     fmt.Sprintf("event %d", eventID),
		Metadata: map[string]any{"event_id": eventID},
	}}}
}

func TestWithWorkerMemoryDeclaredKinds(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	ctx := t.Context()
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("worker-declared")
	stream, err := sys.Stream(ctx, index.Domain, index.Stream)
	require.NoError(t, err)
	_, err = stream.Submit(ctx, "ignored", map[string]string{"text": "skip me"})
	require.NoError(t, err)
	watched, err := stream.Submit(ctx, "watched", map[string]string{"text": "first"})
	require.NoError(t, err)
	_, err = stream.Submit(ctx, "ignored", map[string]string{"text": "skip me too"})
	require.NoError(t, err)
	last, err := stream.Submit(ctx, "watched", map[string]string{"text": "second"})
	require.NoError(t, err)

	handled := make(chan handledEvent, 8)
	store := vector.NewMemoryStore()
	handler := func(_ context.Context, envelope v1.Envelope, raw json.RawMessage) (*vector.Mutations, error) {
		handled <- handledEvent{envelope: envelope, raw: append([]byte(nil), raw...)}
		return workerUpserts(envelope.ID), nil
	}
	worker, err := WithWorker(ctx, sys, index, OnRawKind("watched", handler), WithMemory(store))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })
	awaitWorkerState(t, worker, indexer.PumpStateWatching)
	awaitStorePosition(t, store, index, last.ID)

	require.Len(t, handled, 2)
	first := <-handled
	second := <-handled
	assert.Equal(t, watched.ID, first.envelope.ID)
	assert.Equal(t, "watched", first.envelope.Kind)
	assert.JSONEq(t, `{"text":"first"}`, string(first.raw))
	assert.Equal(t, last.ID, second.envelope.ID)
	assert.JSONEq(t, `{"text":"second"}`, string(second.raw))

	position, found, err := sys.Transport.GetPosition(ctx, index.Domain, index.Stream, vector.ConsumerNameParts(index))
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, last.ID, position)
}

func TestWithWorkerRoutesKindsToTheirHandlers(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	ctx := t.Context()
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("worker-routing")
	stream, err := sys.Stream(ctx, index.Domain, index.Stream)
	require.NoError(t, err)
	created, err := stream.Submit(ctx, "created", map[string]string{"text": "created"})
	require.NoError(t, err)
	updated, err := stream.Submit(ctx, "updated", map[string]string{"text": "updated"})
	require.NoError(t, err)

	type routedEvent struct {
		Text string `json:"text"`
	}
	type routedCall struct {
		envelope v1.Envelope
		text     string
	}
	createdCalls := make(chan routedCall, 4)
	updatedCalls := make(chan routedCall, 4)
	store := vector.NewMemoryStore()
	worker, err := WithWorker(ctx, sys, index,
		OnKind("created", func(_ context.Context, envelope v1.Envelope, event *routedEvent) (*vector.Mutations, error) {
			createdCalls <- routedCall{envelope: envelope, text: event.Text}
			return workerUpserts(envelope.ID), nil
		}),
		OnKind("updated", func(_ context.Context, envelope v1.Envelope, event *routedEvent) (*vector.Mutations, error) {
			updatedCalls <- routedCall{envelope: envelope, text: event.Text}
			return workerUpserts(envelope.ID), nil
		}),
		WithMemory(store))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })
	awaitStorePosition(t, store, index, updated.ID)

	require.Len(t, createdCalls, 1)
	require.Len(t, updatedCalls, 1)
	createdCall := <-createdCalls
	updatedCall := <-updatedCalls
	assert.Equal(t, created.ID, createdCall.envelope.ID)
	assert.Equal(t, "created", createdCall.text)
	assert.Equal(t, updated.ID, updatedCall.envelope.ID)
	assert.Equal(t, "updated", updatedCall.text)
}

func TestWithWorkerSkipEmptyMutations(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	cases := []struct {
		name    string
		handler EventHandler
	}{
		{name: "nil mutations", handler: func(context.Context, v1.Envelope, json.RawMessage) (*vector.Mutations, error) {
			return nil, nil
		}},
		{name: "empty mutations", handler: func(context.Context, v1.Envelope, json.RawMessage) (*vector.Mutations, error) {
			return &vector.Mutations{}, nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sys := v1.NewSystem(v1.NewMemoryTransport())
			t.Cleanup(func() { require.NoError(t, sys.Close()) })
			index := testIndex("worker-skip-" + tc.name)
			stream, err := sys.Stream(t.Context(), index.Domain, index.Stream)
			require.NoError(t, err)
			submitted, err := stream.Submit(t.Context(), "watched", map[string]string{"text": "skip"})
			require.NoError(t, err)

			store := vector.NewMemoryStore()
			worker, err := WithWorker(t.Context(), sys, index, OnRawKind("watched", tc.handler), WithMemory(store))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, worker.Close()) })
			awaitStorePosition(t, store, index, submitted.ID)

			_, err = store.Search(t.Context(), index, vector.Encoding{Encoder: "fnv1a", Dimension: 3}, []float32{1, 0, 0}, 0, 0, nil)
			var missing *vector.EncodingNotFoundError
			require.ErrorAs(t, err, &missing)
		})
	}
}

func TestWithWorkerRecoverableStoreFailureRedelivers(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	ctx := t.Context()
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("worker-replay")
	stream, err := sys.Stream(ctx, index.Domain, index.Stream)
	require.NoError(t, err)
	submitted, err := stream.Submit(ctx, "watched", map[string]string{"text": "replayable"})
	require.NoError(t, err)

	base := vector.NewMemoryStore()
	store := &failingStore{VectorStore: base, failNext: 1}
	var handlerCalls atomic.Int64
	handler := func(_ context.Context, envelope v1.Envelope, _ json.RawMessage) (*vector.Mutations, error) {
		handlerCalls.Add(1)
		return workerUpserts(envelope.ID), nil
	}
	worker, err := WithWorker(ctx, sys, index, OnRawKind("watched", handler), WithMemory(store))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })

	awaitCounter(t, &handlerCalls, 2)
	awaitStorePosition(t, store, index, submitted.ID)
	assert.Equal(t, int64(2), store.calls.Load())
	results, err := store.Search(ctx, index, vector.Encoding{Encoder: "fnv1a", Dimension: 3}, []float32{1, 0, 0}, 0, 0, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, submitted.ID, results[0].EventID)
}

func TestWithWorkerStandbyContendsAndHolderIsLabelOnly(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	ctx := t.Context()
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("worker-standby")
	stream, err := sys.Stream(ctx, index.Domain, index.Stream)
	require.NoError(t, err)
	store := vector.NewMemoryStore()

	activeEvents := make(chan handledEvent, 4)
	activeHandler := func(_ context.Context, envelope v1.Envelope, raw json.RawMessage) (*vector.Mutations, error) {
		activeEvents <- handledEvent{envelope: envelope, raw: append([]byte(nil), raw...)}
		return workerUpserts(envelope.ID), nil
	}
	active, err := WithWorker(ctx, sys, index,
		OnRawKind("watched", activeHandler),
		WithMemory(store),
		WithHolder("active-holder"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, active.Close()) })
	awaitWorkerState(t, active, indexer.PumpStateWatching)

	lock, found, err := sys.Transport.GetLock(ctx, index.Domain, index.Stream, vector.ConsumerNameParts(index))
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "active-holder", lock.Holder)
	_, found, err = sys.Transport.GetLock(ctx, index.Domain, index.Stream, "active-holder")
	require.NoError(t, err)
	assert.False(t, found)

	first, err := stream.Submit(ctx, "watched", map[string]string{"text": "first"})
	require.NoError(t, err)
	awaitStorePosition(t, store, index, first.ID)
	require.Len(t, activeEvents, 1)
	assert.Equal(t, first.ID, (<-activeEvents).envelope.ID)

	standbyEvents := make(chan handledEvent, 4)
	standbyHandler := func(_ context.Context, envelope v1.Envelope, raw json.RawMessage) (*vector.Mutations, error) {
		standbyEvents <- handledEvent{envelope: envelope, raw: append([]byte(nil), raw...)}
		return workerUpserts(envelope.ID), nil
	}
	standby, err := WithWorker(ctx, sys, index,
		OnRawKind("watched", standbyHandler),
		WithMemory(store),
		WithHolder("standby-holder"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, standby.Close()) })
	select {
	case event := <-standbyEvents:
		t.Fatalf("standby handled event %d while active held the lock", event.envelope.ID)
	case <-time.After(100 * time.Millisecond):
	}

	require.NoError(t, active.Close())
	awaitWorkerState(t, standby, indexer.PumpStateWatching)
	second, err := stream.Submit(ctx, "watched", map[string]string{"text": "second"})
	require.NoError(t, err)
	awaitStorePosition(t, store, index, second.ID)
	require.Len(t, standbyEvents, 1)
	assert.Equal(t, second.ID, (<-standbyEvents).envelope.ID)
}

func TestWithWorkerTerminalErrorAndCancellation(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	ctx := t.Context()
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("worker-failure")
	stream, err := sys.Stream(ctx, index.Domain, index.Stream)
	require.NoError(t, err)
	_, err = stream.Submit(ctx, "watched", map[string]string{"text": "boom"})
	require.NoError(t, err)

	failedHandler := func(context.Context, v1.Envelope, json.RawMessage) (*vector.Mutations, error) {
		return nil, errors.New("projection failed")
	}
	failed, err := WithWorker(ctx, sys, testIndex("worker-failure"),
		OnRawKind("watched", failedHandler),
		WithMemory(vector.NewMemoryStore()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, failed.Close()) })
	awaitWorkerState(t, failed, indexer.PumpStateFailed)
	select {
	case err := <-failed.Errors():
		require.ErrorContains(t, err, "projection failed")
	case <-time.After(3 * time.Second):
		t.Fatal("terminal pump error was not published")
	}
	require.ErrorContains(t, failed.LastError(), "projection failed")

	clean := testIndex("worker-cancel")
	cleanHandler := func(context.Context, v1.Envelope, json.RawMessage) (*vector.Mutations, error) {
		return nil, nil
	}
	worker, err := WithWorker(ctx, sys, clean,
		OnRawKind("watched", cleanHandler),
		WithMemory(vector.NewMemoryStore()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })
	awaitWorkerState(t, worker, indexer.PumpStateWatching)
	require.NoError(t, worker.Close())
	awaitWorkerState(t, worker, indexer.PumpStateClosed)
	select {
	case err, open := <-worker.Errors():
		assert.False(t, open)
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("error channel did not close after cancellation")
	}
	assert.NoError(t, worker.LastError())
}

func TestWithWorkerGRPCApplyOneToMany(t *testing.T) {
	t.Parallel()
	service := &fakeSemanticServer{}
	conn := newFakeSemanticGRPC(t, service)
	transport := &grpcSemanticMemoryLockTransport{Transport: v1.NewMemoryTransport(), conn: conn}
	lockClientConstruction(t)
	ctx := t.Context()
	sys := v1.NewSystem(transport)
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("worker-grpc")
	stream, err := sys.Stream(ctx, index.Domain, index.Stream)
	require.NoError(t, err)

	handler := func(_ context.Context, _ v1.Envelope, _ json.RawMessage) (*vector.Mutations, error) {
		encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}
		return &vector.Mutations{
			Upserts: []vector.Upsert{
				{Key: "primary", Encoding: encoding, Vector: []float32{1, 0, 0}, Text: "primary", Metadata: map[string]any{"tenant": "acme"}},
				{Key: "secondary", Encoding: encoding, Vector: []float32{0, 1, 0}, Text: "secondary"},
			},
			Deletes: []vector.Delete{{Key: "removed", Encoding: encoding}},
		}, nil
	}
	worker, err := WithWorker(ctx, sys, index, OnRawKind("watched", handler))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })
	awaitWorkerState(t, worker, indexer.PumpStateWatching)
	submitted, err := stream.Submit(ctx, "watched", map[string]string{"text": "hello"})
	require.NoError(t, err)
	awaitRemotePosition(t, service, submitted.ID)

	requests := service.ApplyRequests()
	require.Len(t, requests, 1)
	request := requests[0]
	assert.Equal(t, submitted.ID, request.GetEventId())
	assert.Equal(t, index.Domain, request.GetScope().GetDomain())
	assert.Equal(t, index.Stream, request.GetScope().GetStream())
	assert.Equal(t, index.Name, request.GetScope().GetIndex())
	mutations := request.GetMutations()
	require.NotNil(t, mutations)
	require.Len(t, mutations.GetUpserts(), 2)
	require.Len(t, mutations.GetDeletes(), 1)
	assert.Equal(t, "primary", mutations.GetUpserts()[0].GetKey())
	assert.JSONEq(t, `{"tenant":"acme"}`, string(mutations.GetUpserts()[0].GetMetadataJson()))
	assert.Equal(t, uint32(3), mutations.GetUpserts()[0].GetEncoding().GetDimension())
	assert.Equal(t, "removed", mutations.GetDeletes()[0].GetKey())
}

func TestApplyRequestShaping(t *testing.T) {
	t.Parallel()
	index := testIndex("request-shaping")
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}

	skip, err := applyRequest(index, 4, applyOutcome{skip: true, reason: "no text"})
	require.NoError(t, err)
	assert.Equal(t, "no text", skip.GetSkip().GetReason())
	assert.Nil(t, skip.GetMutations())

	request, err := applyRequest(index, 5, applyOutcome{mutations: &vector.Mutations{
		Upserts: []vector.Upsert{{Key: "doc", Encoding: encoding, Vector: []float32{1, 0, 0}, Metadata: map[string]any{"tenant": "acme"}}},
		Deletes: []vector.Delete{{Key: "old", Encoding: encoding}},
	}})
	require.NoError(t, err)
	mutations := request.GetMutations()
	require.NotNil(t, mutations)
	require.Len(t, mutations.GetUpserts(), 1)
	require.Len(t, mutations.GetDeletes(), 1)
	assert.Equal(t, int64(5), request.GetEventId())
	assert.JSONEq(t, `{"tenant":"acme"}`, string(mutations.GetUpserts()[0].GetMetadataJson()))

	_, err = applyRequest(index, 6, applyOutcome{mutations: &vector.Mutations{
		Upserts: []vector.Upsert{{Key: "bad", Encoding: vector.Encoding{Encoder: "fnv1a"}, Vector: []float32{1, 0, 0}}},
	}})
	var validation *vector.ValidationError
	require.ErrorAs(t, err, &validation)
}

func TestApplyOutcomeRejectsSkipWithMutations(t *testing.T) {
	t.Parallel()
	index := testIndex("skip-conflict")
	outcome := applyOutcome{
		mutations: &vector.Mutations{Upserts: []vector.Upsert{{Key: "unexpected"}}},
		skip:      true,
		reason:    "no text",
	}

	var validation *vector.ValidationError
	require.ErrorAs(t, outcome.validate(), &validation)

	_, err := applyRequest(index, 1, outcome)
	require.ErrorAs(t, err, &validation)

	backend := &memoryBackend{store: vector.NewMemoryStore()}
	err = backend.Apply(t.Context(), index, 2, outcome)
	require.ErrorAs(t, err, &validation)
}

func TestWithWorkerValidationAndHTTPOverride(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	ctx := t.Context()
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("worker-validation")
	noop := func(context.Context, v1.Envelope, json.RawMessage) (*vector.Mutations, error) { return nil, nil }

	_, err := WithWorker(ctx, sys, index, WithMemory(vector.NewMemoryStore()))
	var validation *vector.ValidationError
	require.ErrorAs(t, err, &validation)
	worker, err := WithWorker(ctx, sys, index, OnRawKind("watched", noop))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })

	noFeature := &v1.System{Transport: noFeatureTransport{}}
	_, err = WithWorker(ctx, noFeature, index, OnRawKind("watched", noop), WithMemory(vector.NewMemoryStore()))
	require.ErrorContains(t, err, "consumer locks require memory or gRPC")
}

func TestWithWorkerOverrideRejectsHTTPLocks(t *testing.T) {
	t.Parallel()
	cfg := &v1.Config{
		TransportType:            v1.TransportTypeHTTP,
		ServiceURL:               "http://127.0.0.1:1",
		SemanticSearchServiceURL: "127.0.0.1:1",
	}
	sys, err := cfg.SystemFromConfig()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	noop := func(context.Context, v1.Envelope, json.RawMessage) (*vector.Mutations, error) { return nil, nil }
	_, err = WithWorker(t.Context(), sys, testIndex("worker-http"), OnRawKind("watched", noop))
	require.ErrorContains(t, err, "consumer locks require memory or gRPC")
}
