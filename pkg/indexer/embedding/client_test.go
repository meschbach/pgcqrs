package embedding

import (
	"context"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWithRunsPumpOnMemoryTransport covers the one-call wiring end to end on
// the memory backend: the transport's declared lock connectivity resolves the
// in-process wire, the pump reaches watching, dispatched events reach the
// typed handlers, and Close stops the pump as the clean shutdown path.
func TestWithRunsPumpOnMemoryTransport(t *testing.T) {
	t.Parallel()

	index := Index{Domain: "incidents", Stream: "events", Name: "semantic"}
	sys := v1.NewSystem(v1.NewMemoryTransport())

	type incidentCreated struct {
		Summary string `json:"summary"`
	}
	dispatched := make(chan string, 8)
	plugin := NewPlugin(
		WithDomains("incidents"),
		OnKind("IncidentCreated", func(_ context.Context, _ v1.Envelope, evt *incidentCreated) ([]EmbedAction, error) {
			dispatched <- evt.Summary
			return nil, nil
		}),
	)
	store := NewMemoryStore()

	client, err := With(t.Context(), sys, index, plugin, store)
	require.NoError(t, err)

	require.NoError(t, client.WaitForState(t.Context(), indexer.PumpStateWatching), "the memory backend wires in-process")

	stream, err := sys.Stream(t.Context(), index.Domain, index.Stream)
	require.NoError(t, err)
	_, err = stream.Submit(t.Context(), "IncidentCreated", incidentCreated{Summary: "auth failure"})
	require.NoError(t, err)

	select {
	case summary := <-dispatched:
		assert.Equal(t, "auth failure", summary)
	case <-time.After(5 * time.Second):
		t.Fatal("the submitted event never reached the typed handler")
	}

	require.NoError(t, client.Close())
	assert.NoError(t, client.LastError(), "cancellation is the clean shutdown path, not a failure")
	require.Eventually(t, func() bool {
		select {
		case pumpErr, open := <-client.Errors():
			return !open && pumpErr == nil
		default:
			return false
		}
	}, 5*time.Second, 50*time.Millisecond, "the errors channel closes when the pump exits")
}

// TestWithFailsLoudlyWithoutLockConnectivity covers the loud failure: a
// transport declaring no lock connectivity is an error, never a silent
// default.
func TestWithFailsLoudlyWithoutLockConnectivity(t *testing.T) {
	t.Parallel()

	sys := v1.NewSystem(v1.NewHTTPTransport("http://localhost:1"))

	_, err := With(t.Context(), sys, Index{Domain: "d", Stream: "s", Name: "i"}, NewPlugin(), NewMemoryStore())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "lock connectivity")
}
