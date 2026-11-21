package embedding

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingStore wraps a Store, recording every ApplyEvent call so pump tests
// can assert what the consumer loop wrote.
type recordingStore struct {
	inner Store

	mu     sync.Mutex
	events []appliedEvent
}

type appliedEvent struct {
	index   Index
	eventID int64
	actions int
}

func (r *recordingStore) ApplyEvent(ctx context.Context, index Index, eventID int64, actions []EmbedAction) error {
	r.mu.Lock()
	r.events = append(r.events, appliedEvent{index: index, eventID: eventID, actions: len(actions)})
	r.mu.Unlock()
	return r.inner.ApplyEvent(ctx, index, eventID, actions)
}

func (r *recordingStore) Search(ctx context.Context, index Index, encoder string, dimension int, query []float32, topK int, minScore float32, predicates map[string]interface{}) ([]SearchResult, error) {
	return r.inner.Search(ctx, index, encoder, dimension, query, topK, minScore, predicates)
}

func (r *recordingStore) ResolveScope(ctx context.Context, index Index, encoder string, dimension int) error {
	return r.inner.ResolveScope(ctx, index, encoder, dimension)
}

func (r *recordingStore) Position(ctx context.Context, index Index) (int64, error) {
	return r.inner.Position(ctx, index)
}

func (r *recordingStore) applied() []appliedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]appliedEvent(nil), r.events...)
}

// consumerRecordingWire captures the consumer and holder of every WaitForLock
// call made by the assembled pump.
type consumerRecordingWire[L indexer.Lock] struct {
	delegate indexer.Wire[L]

	mu       sync.Mutex
	consumer []string
	holder   []string
}

func (w *consumerRecordingWire[L]) WaitForLock(ctx context.Context, domain, stream, consumer, holder string, ttl time.Duration) (lock L, position int64, heartbeatInterval time.Duration, err error) {
	w.mu.Lock()
	w.consumer = append(w.consumer, consumer)
	w.holder = append(w.holder, holder)
	w.mu.Unlock()
	return w.delegate.WaitForLock(ctx, domain, stream, consumer, holder, ttl)
}

// embedHarness bundles everything a pump test needs from the wiring helper.
type embedHarness struct {
	transport v1.Transport
	stream    *v1.Stream
	wire      *consumerRecordingWire[*v1.MemoryLock]
	pump      *Pump[*v1.MemoryLock]
	store     *recordingStore
}

func newEmbeddingHarness(t *testing.T, plugin Plugin, store Store, opts ...PumpOption) *embedHarness {
	t.Helper()

	transport := v1.NewMemoryTransport()
	sys := v1.NewSystem(transport)
	stream, err := sys.Stream(t.Context(), "incidents", "events")
	require.NoError(t, err)

	recording := &recordingStore{inner: store}
	wire := &consumerRecordingWire[*v1.MemoryLock]{delegate: v1.NewMemoryWire(transport)}
	pump, err := NewPump(t.Context(), sys, wire, Index{Domain: "incidents", Stream: "events", Name: "semantic"}, plugin, recording, opts...)
	require.NoError(t, err)

	return &embedHarness{
		transport: transport,
		stream:    stream,
		wire:      wire,
		pump:      pump,
		store:     recording,
	}
}

// TestEmbeddingPumpConsumerLoop is the end-to-end consumer loop test on the
// shared pump: submit events, acquire lock, watch via query2, dispatch only
// the declared kinds to the plugin, apply actions to the store, and heartbeat
// the position so the stored consumer position advances.
func TestEmbeddingPumpConsumerLoop(t *testing.T) {
	t.Parallel()

	index := Index{Domain: "incidents", Stream: "events", Name: "semantic"}
	plugin := &fakePlugin{spec: Specification{Kinds: []string{"IncidentCreated"}}}
	store := NewMemoryStore()
	harness := newEmbeddingHarness(t, plugin, store)

	// Only the declared kind should reach the plugin.
	_, err := harness.stream.Submit(t.Context(), "UninterestingKind", map[string]string{"ignore": "me"})
	require.NoError(t, err)
	_, err = harness.stream.Submit(t.Context(), "IncidentCreated", map[string]string{"summary": "auth failure"})
	require.NoError(t, err)
	_, err = harness.stream.Submit(t.Context(), "IncidentCreated", map[string]string{"summary": "db overload"})
	require.NoError(t, err)

	pumpCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- harness.pump.Run(pumpCtx) }()

	require.NoError(t, harness.pump.WaitForState(pumpCtx, indexer.PumpStateWatching))
	require.Eventually(t, func() bool {
		return len(plugin.dispatched()) == 2
	}, 5*time.Second, 50*time.Millisecond, "both declared-kind events should reach the plugin")

	cancel()
	runErr := <-done
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		t.Fatalf("unexpected pump error: %v", runErr)
	}

	// The store applied both events with their event IDs.
	applied := harness.store.applied()
	require.Len(t, applied, 2)
	assert.Equal(t, index, applied[0].index)

	// The consumer position advanced past both events under the derived name.
	pos, found, err := harness.transport.GetPosition(t.Context(), "incidents", "events", ConsumerName("incidents", "events", "semantic"))
	require.NoError(t, err)
	assert.True(t, found)
	assert.Positive(t, pos, "heartbeats piggyback the position after each event")

	// And the store's own per-index position record agrees (store-owned lag
	// reporting).
	storePos, err := store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, pos, storePos)
}

// TestEmbeddingPumpConsumerNameDerivation pins the lock partition: the
// consumer name is the deterministic {domain, stream, index} encoding and the
// holder is the caller-provided label.
func TestEmbeddingPumpConsumerNameDerivation(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "embedding-incidents.events.semantic", ConsumerName("incidents", "events", "semantic"))

	plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}}
	harness := newEmbeddingHarness(t, plugin, NewMemoryStore(), WithHolder("pod-7"))

	pumpCtx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_ = harness.pump.Run(pumpCtx) //nolint:errcheck // deadline expiry is the loop's exit

	require.NotEmpty(t, harness.wire.consumer)
	for _, consumer := range harness.wire.consumer {
		assert.Equal(t, "embedding-incidents.events.semantic", consumer)
	}
	for _, holder := range harness.wire.holder {
		assert.Equal(t, "pod-7", holder)
	}
}

// TestEmbeddingPumpSlugPrefixesConsumerName: the optional slug prefixes the
// derived encoding deterministically.
func TestEmbeddingPumpSlugPrefixesConsumerName(t *testing.T) {
	t.Parallel()

	plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}}
	harness := newEmbeddingHarness(t, plugin, NewMemoryStore(), WithSlug("acme"))

	pumpCtx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_ = harness.pump.Run(pumpCtx) //nolint:errcheck // deadline expiry is the loop's exit

	require.NotEmpty(t, harness.wire.consumer)
	for _, consumer := range harness.wire.consumer {
		assert.Equal(t, "acme-embedding-incidents.events.semantic", consumer)
	}
}

// TestEmbeddingPumpGeneratesHolderIdentity: with no holder provided, the
// framework generates a random instance identity — distinct across pumps,
// while the consumer name is unaffected.
func TestEmbeddingPumpGeneratesHolderIdentity(t *testing.T) {
	t.Parallel()

	plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}}
	harnessA := newEmbeddingHarness(t, plugin, NewMemoryStore())
	harnessB := newEmbeddingHarness(t, plugin, NewMemoryStore())

	runCtx, cancelA := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancelA()
	_ = harnessA.pump.Run(runCtx) //nolint:errcheck // deadline expiry is the loop's exit
	runCtxB, cancelB := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancelB()
	_ = harnessB.pump.Run(runCtxB) //nolint:errcheck // deadline expiry is the loop's exit

	require.NotEmpty(t, harnessA.wire.holder)
	require.NotEmpty(t, harnessB.wire.holder)
	assert.NotEqual(t, harnessA.wire.holder[0], harnessB.wire.holder[0], "generated instance identities must be distinct")
	assert.Equal(t, harnessA.wire.consumer[0], harnessB.wire.consumer[0], "the consumer name is unaffected by the holder")
}

// TestEmbeddingPumpResumesFromStoredPosition: restarts resolve the same
// consumer name and resume from the stored consumer position — the dedup guard
// skips already-processed events.
func TestEmbeddingPumpResumesFromStoredPosition(t *testing.T) {
	t.Parallel()

	index := Index{Domain: "incidents", Stream: "events", Name: "semantic"}
	plugin := &fakePlugin{spec: Specification{Kinds: []string{"IncidentCreated"}}}
	store := NewMemoryStore()
	harness := newEmbeddingHarness(t, plugin, store)

	// A warm-up event consumes ID 0: the memory transport's position-0 means
	// "no position recorded", so the event the test tracks must have a
	// positive ID for the resume assertion to be meaningful.
	_, err := harness.stream.Submit(t.Context(), "Warmup", map[string]string{"ignored": "true"})
	require.NoError(t, err)
	_, err = harness.stream.Submit(t.Context(), "IncidentCreated", map[string]string{"summary": "first"})
	require.NoError(t, err)

	// Run once to process the event, then stop.
	pumpCtx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- harness.pump.Run(pumpCtx) }()
	require.NoError(t, harness.pump.WaitForState(pumpCtx, indexer.PumpStateWatching))
	require.Eventually(t, func() bool {
		return len(plugin.dispatched()) == 1
	}, 5*time.Second, 50*time.Millisecond)

	// Wait for the heartbeat to persist the position before shutting down,
	// otherwise the second pump would legitimately resume from zero.
	require.Eventually(t, func() bool {
		pos, found, err := harness.transport.GetPosition(pumpCtx, "incidents", "events", ConsumerName("incidents", "events", "semantic"))
		return err == nil && found && pos >= 1
	}, 5*time.Second, 50*time.Millisecond, "the heartbeat must persist the consumer position")

	cancel()
	runErr := <-done
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		t.Fatalf("unexpected pump error: %v", runErr)
	}

	// A second instance resolves the same consumer name and resumes from the
	// stored position: the already-processed event is not re-delivered.
	plugin2 := &fakePlugin{spec: Specification{Kinds: []string{"IncidentCreated"}}}
	store2 := NewMemoryStore()
	pump2, err := NewPump(t.Context(), v1.NewSystem(harness.transport), v1.NewMemoryWire(harness.transport), index, plugin2, store2)
	require.NoError(t, err)

	pumpCtx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	done2 := make(chan error, 1)
	go func() { done2 <- pump2.Run(pumpCtx2) }()
	require.NoError(t, pump2.WaitForState(pumpCtx2, indexer.PumpStateWatching))

	assert.Never(t, func() bool {
		return len(plugin2.dispatched()) > 0
	}, 300*time.Millisecond, 50*time.Millisecond, "resumed pump must not re-deliver the already-processed event")

	cancel2()
	runErr2 := <-done2
	if runErr2 != nil && !errors.Is(runErr2, context.Canceled) {
		t.Fatalf("unexpected pump error: %v", runErr2)
	}
}

// TestEmbeddingPumpLockLossSurfacesThroughStateMachine verifies lock-loss
// behavior surfaces through the pump state machine (states, notifications,
// WaitForState): a recoverable plugin error transitions the pump to LockLost,
// notifies subscribers, backs off, re-acquires, and resumes from the stored
// position — the failed event is re-delivered, never skipped.
func TestEmbeddingPumpLockLossSurfacesThroughStateMachine(t *testing.T) {
	t.Parallel()

	plugin := &fakePlugin{
		spec: Specification{Kinds: []string{"IncidentCreated"}},
		script: []scripted{
			{err: &indexer.RecoverableError{Err: errors.New("embedder unavailable")}},
			{actions: []EmbedAction{AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1}, Text: "recovered"}}},
		},
	}
	store := NewMemoryStore()
	harness := newEmbeddingHarness(t, plugin, store)

	_, err := harness.stream.Submit(t.Context(), "IncidentCreated", map[string]string{"summary": "auth failure"})
	require.NoError(t, err)

	var stateMu sync.Mutex
	states := make([]indexer.PumpState, 0, 8)
	unsub := harness.pump.OnStateChange(func(_ context.Context, evt indexer.PumpStateEvent) error {
		stateMu.Lock()
		states = append(states, evt.State)
		stateMu.Unlock()
		return nil
	})
	defer unsub()

	pumpCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- harness.pump.Run(pumpCtx) }()

	// The recoverable error surfaces as a LockLost transition...
	require.NoError(t, harness.pump.WaitForState(pumpCtx, indexer.PumpStateLockLost))

	// ...then the pump re-acquires and re-delivers the failed event.
	require.NoError(t, harness.pump.WaitForState(pumpCtx, indexer.PumpStateWatching))
	require.Eventually(t, func() bool {
		return len(plugin.dispatched()) == 2
	}, 5*time.Second, 50*time.Millisecond, "the failed event must be re-delivered, not skipped")

	stateMu.Lock()
	assert.Contains(t, states, indexer.PumpStateLockLost)
	stateMu.Unlock()

	// The retried event's action landed in the store.
	results, err := store.Search(t.Context(), Index{Domain: "incidents", Stream: "events", Name: "semantic"}, "bge-small", 384, []float32{1}, 10, 0, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "incident-42", results[0].Identity)

	cancel()
	runErr := <-done
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		t.Fatalf("unexpected pump error: %v", runErr)
	}
}

// TestEmbeddingPumpNonRecoverableErrorFailsPump: a plain plugin error stops
// processing and fails the pump — the framework never skips the failed event.
func TestEmbeddingPumpNonRecoverableErrorFailsPump(t *testing.T) {
	t.Parallel()

	plugin := &fakePlugin{
		spec:   Specification{Kinds: []string{"IncidentCreated"}},
		script: []scripted{{err: errors.New("plugin bug")}},
	}
	harness := newEmbeddingHarness(t, plugin, NewMemoryStore())

	_, err := harness.stream.Submit(t.Context(), "IncidentCreated", map[string]string{"summary": "auth failure"})
	require.NoError(t, err)

	runCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runErr := harness.pump.Run(runCtx)

	require.Error(t, runErr)
	require.NotErrorIs(t, runErr, context.Canceled, "the pump fails with the plugin error, not a cancellation")
	assert.Equal(t, indexer.PumpStateFailed, harness.pump.State())
}

// compile-time check for the recording wrapper.
var _ Store = (*recordingStore)(nil)
