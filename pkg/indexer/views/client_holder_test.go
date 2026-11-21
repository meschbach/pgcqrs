package views

import (
	"context"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCustomHolderDoesNotChangeLockPartition is the regression test for the
// holder/consumer orthogonality the views spec requires: a custom holder via
// WithHolder labels who holds the lock, while the lock partition and stored
// consumer position stay pinned to the projection's consumer name. Before the
// fix, WithHolder silently changed the lock partition and reset the position.
func TestCustomHolderDoesNotChangeLockPartition(t *testing.T) {
	t.Parallel()

	transport := v1.NewMemoryTransport()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	sys := v1.NewSystem(transport)
	stream, err := sys.Stream(ctx, "inventory", "items")
	require.NoError(t, err)

	// One event exists in the stream...
	_, err = stream.Submit(ctx, "TestEvent", testEvent{ID: "event-0", Name: "Widget"})
	require.NoError(t, err)

	// ...and the consumer name ("inventory", the domain default) has already
	// processed through position 500.
	_, err = transport.SetPosition(ctx, "inventory", "items", "inventory", 500)
	require.NoError(t, err)

	// The handler records whether the pump re-delivered the pre-position event.
	var dispatched bool
	proj := NewProjection("inventory", "items",
		OnKind("TestEvent", func(_ context.Context, _ v1.Envelope, _ *testEvent, _ *ReduceContext) (*ReduceResult, error) {
			dispatched = true
			return nil, nil
		}),
	)

	client, err := With(ctx, sys, proj, WithHolder("pod-7"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	require.NoError(t, client.WaitForState(ctx, indexer.PumpStateWatching))

	// The lock partition is keyed by the consumer name, labeled by the holder.
	lock, found, err := transport.GetLock(ctx, "inventory", "items", "inventory")
	require.NoError(t, err)
	require.True(t, found, "lock must live under the consumer name, not the holder name")
	require.NotNil(t, lock)
	assert.Equal(t, "pod-7", lock.Holder, "custom holder labels the lock for observability")

	// No lock or position may exist under the holder name.
	_, found, err = transport.GetLock(ctx, "inventory", "items", "pod-7")
	require.NoError(t, err)
	assert.False(t, found, "the holder name must not define a second lock partition")

	pos, found, err := transport.GetPosition(ctx, "inventory", "items", "inventory")
	require.NoError(t, err)
	assert.True(t, found)
	assert.GreaterOrEqual(t, pos, int64(500), "the stored consumer position must be preserved, not reset")

	// Resuming from the consumer-keyed position 500 skips the already-seen
	// event; before the fix the pump resumed from zero and re-processed it.
	assert.False(t, dispatched, "pump must resume from the consumer position, not reprocess from zero")
}

// TestConsumerNameOverridePinsPartition verifies the ConsumerName override
// drives the lock partition: the pump locks and resumes under the overridden
// consumer name even when the holder is separately customized.
func TestConsumerNameOverridePinsPartition(t *testing.T) {
	t.Parallel()

	transport := v1.NewMemoryTransport()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	sys := v1.NewSystem(transport)
	stream, err := sys.Stream(ctx, "inventory", "items")
	require.NoError(t, err)

	_, err = stream.Submit(ctx, "TestEvent", testEvent{ID: "event-0", Name: "Widget"})
	require.NoError(t, err)

	proj := NewProjection("inventory", "items",
		ConsumerName("inventory-v2"),
		OnKind("TestEvent", func(_ context.Context, _ v1.Envelope, _ *testEvent, _ *ReduceContext) (*ReduceResult, error) {
			return &ReduceResult{
				Upserts: []Upsert{{Kind: "items", Key: NewKey("item-1"), Value: "seen"}},
			}, nil
		}),
	)

	client, err := With(ctx, sys, proj, WithHolder("pod-7"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	require.NoError(t, client.WaitForState(ctx, indexer.PumpStateWatching))

	// The lock partition follows the consumer-name override, not the domain
	// default and not the holder.
	lock, found, err := transport.GetLock(ctx, "inventory", "items", "inventory-v2")
	require.NoError(t, err)
	require.True(t, found, "lock must live under the overridden consumer name")
	require.NotNil(t, lock)
	assert.Equal(t, "pod-7", lock.Holder)

	_, found, err = transport.GetLock(ctx, "inventory", "items", "inventory")
	require.NoError(t, err)
	assert.False(t, found, "the domain default must not hold a lock once the consumer name is overridden")
}

// recordingWire captures the consumer and holder arguments of every
// WaitForLock call so tests can assert how the pump named its lock partition.
type recordingWire[L indexer.Lock] struct {
	delegate indexer.Wire[L]

	consumer []string
	holder   []string
}

func (w *recordingWire[L]) WaitForLock(ctx context.Context, domain, stream, consumer, holder string, ttl time.Duration) (lock L, position int64, heartbeatInterval time.Duration, err error) {
	w.consumer = append(w.consumer, consumer)
	w.holder = append(w.holder, holder)
	return w.delegate.WaitForLock(ctx, domain, stream, consumer, holder, ttl)
}

// TestBuildPumpPinsConsumerName verifies the assembled pump passes the
// projection's consumer identity as the consumer argument and the holder only
// as the label, independent of each other.
func TestBuildPumpPinsConsumerName(t *testing.T) {
	t.Parallel()

	transport := v1.NewMemoryTransport()
	sys := v1.NewSystem(transport)
	stream, err := sys.Stream(t.Context(), "d", "s")
	require.NoError(t, err)

	wire := &recordingWire[*v1.MemoryLock]{delegate: v1.NewMemoryWire(transport)}
	idx := NewIndexer(NewProjection("d", "s"), NewMemoryStore(), nil, stream)
	pump := buildPump(wire, idx, "pod-7", "d", 10*time.Second)

	runCtx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_ = pump.RunWithDomainStream(runCtx, "d", "s") //nolint:errcheck // deadline expiry is the loop's exit

	require.NotEmpty(t, wire.consumer)
	for _, consumer := range wire.consumer {
		assert.Equal(t, "d", consumer, "consumer must be pinned to the projection's consumer name")
	}
	for _, holder := range wire.holder {
		assert.Equal(t, "pod-7", holder, "holder must remain the label identity")
	}
}
