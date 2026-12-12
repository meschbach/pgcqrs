package systest

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	"github.com/meschbach/pgcqrs/pkg/indexer/views"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// handoffItem is the event payload the handoff projection upserts.
type handoffItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// waitForProjectionVersion polls the client's reported version until it
// reaches target, tolerating the brief consumer-position flush lag on remote
// readers (the pump heartbeats the position after the KV write).
func waitForProjectionVersion(ctx context.Context, t *testing.T, client views.ProjectionClient, target int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		version, err := client.Version(ctx)
		require.NoError(t, err)
		if version >= target {
			return
		}
		if time.Now().After(deadline) {
			require.FailNowf(t, "projection never caught up", "version %d, waiting for %d", version, target)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// TestViewsProjectionHandoffAcrossTransports guards the views pump's restart
// story over the transport under test — the counterpart of the semantic-search
// suite's handoff leg, and the regression gate for the shared-pump
// shutdown-release fixes over the views path: a closed client releases its
// consumer lock, a second client takes over the same projection immediately
// (not after a TTL), resumes from the stored position without reprocessing
// events, and reads the same server-side state.
func TestViewsProjectionHandoffAcrossTransports(t *testing.T) {
	t.Parallel()
	skipHTTP(t)
	h := setupHarnessT(t)
	ctx := h.ctx

	var dispatched atomic.Int32
	proj := views.NewProjection(h.appName, h.streamName,
		views.OnKind("HandoffItemCreated", func(_ context.Context, _ v1.Envelope, evt *handoffItem, _ *views.ReduceContext) (*views.ReduceResult, error) {
			dispatched.Add(1)
			return &views.ReduceResult{
				Upserts: []views.Upsert{
					{Kind: "handoff-items", Key: views.NewKey(evt.ID), Value: evt},
				},
			}, nil
		}),
	)

	client, err := views.With(ctx, h.system, proj)
	require.NoError(t, err)
	waitForState(t, client, indexer.PumpStateWatching)

	var firstID, lastID int64
	for i := 0; i < 3; i++ {
		sub, err := h.stream.Submit(ctx, "HandoffItemCreated", handoffItem{ID: fmt.Sprintf("item-%d", i), Name: "widget"})
		require.NoError(t, err)
		if i == 0 {
			firstID = sub.ID
		}
		lastID = sub.ID
	}
	waitForProjectionVersion(ctx, t, client, lastID)
	require.Equal(t, int32(3), dispatched.Load(), "the first client processed each event exactly once")

	// Hand off: shutdown releases the lock rather than leaving it to expire
	// after the TTL.
	closeClient(t, client)

	resumeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	second, err := views.With(resumeCtx, h.system, proj)
	require.NoError(t, err)
	t.Cleanup(func() { closeClient(t, second) })
	require.NoError(t, second.WaitForState(resumeCtx, indexer.PumpStateWatching), "the lock handoff should let a second client take over immediately")

	// Resume from the stored consumer position: no event is reprocessed.
	require.Equal(t, int32(3), dispatched.Load(), "the resumed pump replays nothing: it resumes at the stored consumer position")

	// State continuity is a server-side-store claim. The views memory backend
	// builds a fresh in-process store per client (client_memory.go): position
	// resume without replay means a memory-backend restart starts from an
	// empty projection — the dev-only trade-off for an in-process backend
	// whose transport, store, and process die together in a real restart.
	// Over gRPC the projection state lives in the service's store and must
	// survive the handoff intact.
	t.Run("ServerSideStateSurvivesHandoff", func(t *testing.T) {
		t.Parallel()
		skipUnlessGRPC(t)

		// The subtest's own context: a parallel subtest runs after the parent
		// function has returned, so parent-scoped contexts and their defers
		// have unwound by now.
		entity, result, err := second.Get(t.Context(), "handoff-items", views.NewKey("item-0"))
		require.NoError(t, err)
		require.Equal(t, views.StatusOK, result.Status)
		require.NotNil(t, entity)
		assert.Equal(t, firstID, entity.Version, "the entity's version is the event that last wrote it")
	})
}
