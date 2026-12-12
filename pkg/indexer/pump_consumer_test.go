package indexer

import (
	"context"
	"sync"
	"testing"
	"time"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingWire captures the consumer and holder arguments of every
// WaitForLock call so tests can assert how the pump named its lock partition.
type recordingWire struct {
	delegate Wire[*v1.MemoryLock]

	mu    sync.Mutex
	calls []lockCall
}

type lockCall struct {
	domain   string
	stream   string
	consumer string
	holder   string
}

func (w *recordingWire) WaitForLock(ctx context.Context, domain, stream, consumer, holder string, ttl time.Duration) (*v1.MemoryLock, int64, time.Duration, error) {
	w.mu.Lock()
	w.calls = append(w.calls, lockCall{domain: domain, stream: stream, consumer: consumer, holder: holder})
	w.mu.Unlock()
	return w.delegate.WaitForLock(ctx, domain, stream, consumer, holder, ttl)
}

func (w *recordingWire) recorded() []lockCall {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]lockCall(nil), w.calls...)
}

func newRecordingWire(transport v1.Transport) *recordingWire {
	return &recordingWire{delegate: v1.NewMemoryWire(transport)}
}

// TestWithConsumer pins the lock partition to the explicitly named consumer
// while the holder remains a distinct, label-only identity.
func TestWithConsumer(t *testing.T) {
	t.Parallel()

	transport := v1.NewMemoryTransport()
	sys := v1.NewSystem(transport)
	stream, err := sys.Stream(t.Context(), "d", "s")
	require.NoError(t, err)

	wire := newRecordingWire(transport)
	pump := NewPump(wire, &mockIndexer{stream: stream}, "pod-7",
		WithConsumer("embedding-d.s.semantic"),
		WithTTL(10*time.Second),
	)

	runErr := runPump(t, pump, "d", "s", 500*time.Millisecond)
	require.ErrorIs(t, runErr, context.DeadlineExceeded)

	calls := wire.recorded()
	require.NotEmpty(t, calls)
	for _, call := range calls {
		assert.Equal(t, "embedding-d.s.semantic", call.consumer, "consumer must be the pinned name")
		assert.Equal(t, "pod-7", call.holder, "holder must remain the label identity")
	}
}

// TestWithoutConsumerPreservesHolderAsConsumer verifies the additive contract:
// with no WithConsumer option the pump keeps the historical consumer==holder
// behavior so existing callers are unaffected.
func TestWithoutConsumerPreservesHolderAsConsumer(t *testing.T) {
	t.Parallel()

	transport := v1.NewMemoryTransport()
	sys := v1.NewSystem(transport)
	stream, err := sys.Stream(t.Context(), "d", "s")
	require.NoError(t, err)

	wire := newRecordingWire(transport)
	pump := NewPump(wire, &mockIndexer{stream: stream}, "legacy-holder", WithTTL(10*time.Second))

	runErr := runPump(t, pump, "d", "s", 500*time.Millisecond)
	require.ErrorIs(t, runErr, context.DeadlineExceeded)

	calls := wire.recorded()
	require.NotEmpty(t, calls)
	for _, call := range calls {
		assert.Equal(t, "legacy-holder", call.consumer, "unset consumer must fall back to holder")
		assert.Equal(t, "legacy-holder", call.holder)
	}
}

// TestWithConsumerPartitionsIndependently proves the consumer name — not the
// holder — defines the lock partition and position key: a pump pinning a
// consumer resumes from the position stored under that consumer, so its dedup
// guard skips events at or below the stored position even though the holder
// name has no stored position of its own.
func TestWithConsumerPartitionsIndependently(t *testing.T) {
	t.Parallel()

	transport := v1.NewMemoryTransport()
	sys := v1.NewSystem(transport)
	stream, err := sys.Stream(t.Context(), "d", "s")
	require.NoError(t, err)

	// One event in the stream, and a position stored under the pinned consumer
	// name well beyond it.
	_, err = stream.Submit(t.Context(), "TestEvent", map[string]string{"key": "value"})
	require.NoError(t, err)
	_, err = transport.SetPosition(t.Context(), "d", "s", "shared-consumer", 500)
	require.NoError(t, err)

	recording := newRecordingIndexer(stream)
	wire := newRecordingWire(transport)
	pump := NewPump(wire, recording, "pod-a",
		WithConsumer("shared-consumer"),
		WithTTL(10*time.Second),
	)

	runErr := runPump(t, pump, "d", "s", 500*time.Millisecond)
	require.ErrorIs(t, runErr, context.DeadlineExceeded)

	assert.Empty(t, recording.getSeen(),
		"pump must resume from the consumer-keyed position (500), skipping the already-seen event")
}
