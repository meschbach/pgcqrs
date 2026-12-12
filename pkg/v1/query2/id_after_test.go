package query2

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/go-faker/faker/v4"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOnIDIgnoresAfter verifies the documented OnID/After interplay
// (see the package documentation): After() does not apply to OnID queries —
// an explicit ID lookup is not filtered by position — while kind clauses in
// the same query still honor After. Combining the two clauses is allowed and
// does not error.
func TestOnIDIgnoresAfter(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	transport := v1.NewMemoryTransport()
	system := v1.NewSystem(transport)
	appName := faker.Name()
	streamName := faker.Name()
	stream := system.MustStream(ctx, appName, streamName)

	kind := faker.Word()
	var ids []int64
	for i := 0; i < 3; i++ {
		submitted := stream.MustSubmit(ctx, kind, map[string]int{"i": i})
		ids = append(ids, submitted.ID)
	}

	// The explicit lookup targets an event at or below the After cursor; the
	// documentation says the lookup still fires.
	var idResults []int64
	var kindResults []int64
	q := NewQuery(stream)
	q.After(ids[0])
	q.OnID(ids[0]).On(func(_ context.Context, e v1.Envelope, _ json.RawMessage) error {
		idResults = append(idResults, e.ID)
		return nil
	})
	q.OnKind(kind).Each(func(_ context.Context, e v1.Envelope, _ json.RawMessage) error {
		kindResults = append(kindResults, e.ID)
		return nil
	})

	require.NoError(t, q.StreamBatch(ctx), "combining OnID and After must not error")

	// OnID ignores After: the explicit lookup returned the event despite the
	// cursor.
	assert.Equal(t, []int64{ids[0]}, idResults, "explicit ID lookups are not filtered by After")

	// OnKind honors After: only events after the cursor are dispatched.
	assert.Equal(t, ids[1:], kindResults, "kind clauses still honor After")
}

// TestOnIDWithoutAfterSanity pins the plain explicit-lookup behavior the
// interplay test builds on.
func TestOnIDWithoutAfterSanity(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	transport := v1.NewMemoryTransport()
	system := v1.NewSystem(transport)
	appName := faker.Name()
	streamName := faker.Name()
	stream := system.MustStream(ctx, appName, streamName)

	kind := faker.Word()
	first := stream.MustSubmit(ctx, kind, map[string]string{"which": "first"})
	second := stream.MustSubmit(ctx, kind, map[string]string{"which": "second"})

	var seen []int64
	q := NewQuery(stream)
	q.OnID(second.ID).On(func(_ context.Context, e v1.Envelope, _ json.RawMessage) error {
		seen = append(seen, e.ID)
		return nil
	})
	require.NoError(t, q.StreamBatch(ctx))
	assert.Equal(t, []int64{second.ID}, seen)
	assert.NotEqual(t, first.ID, second.ID)
}
