package embedding

import (
	"context"
	"encoding/json"
	"testing"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// builtTestEvent is the typed payload the NewPlugin tests decode.
type builtTestEvent struct {
	Summary string `json:"summary"`
}

func TestNewPluginTypedHandlerReceivesDecodedEvent(t *testing.T) {
	t.Parallel()

	var seen builtTestEvent
	var seenID int64
	plugin := NewPlugin(
		OnKind("IncidentCreated", func(_ context.Context, e v1.Envelope, evt *builtTestEvent) ([]EmbedAction, error) {
			seen = *evt
			seenID = e.ID
			return []EmbedAction{AppendEmbedding{Encoder: "enc", Identity: evt.Summary}}, nil
		}),
	)

	actions, err := plugin.HandleEvent(t.Context(), Event{
		Envelope: v1.Envelope{ID: 7, Kind: "IncidentCreated"},
		Body:     json.RawMessage(`{"summary":"auth failure"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, "auth failure", seen.Summary, "the handler should receive the decoded payload")
	assert.Equal(t, int64(7), seenID, "the handler should receive the envelope")
	require.Len(t, actions, 1)
}

func TestNewPluginKindsDeriveFromRegistrations(t *testing.T) {
	t.Parallel()

	plugin := NewPlugin(
		WithDomains("incidents"),
		OnKind("IncidentResolved", func(_ context.Context, _ v1.Envelope, _ *builtTestEvent) ([]EmbedAction, error) {
			return nil, nil
		}),
		OnKind("IncidentCreated", func(_ context.Context, _ v1.Envelope, _ *builtTestEvent) ([]EmbedAction, error) {
			return nil, nil
		}),
	)

	spec := plugin.Specification()
	assert.Equal(t, []string{"incidents"}, spec.Domains)
	assert.Equal(t, []string{"IncidentCreated", "IncidentResolved"}, spec.Kinds, "kinds derive from the registrations, sorted")
}

// oneKindPlugin builds the minimal plugin the dispatch-error tests share:
// one registered kind whose handler does nothing.
func oneKindPlugin() Plugin {
	return NewPlugin(
		OnKind("IncidentCreated", func(_ context.Context, _ v1.Envelope, _ *builtTestEvent) ([]EmbedAction, error) {
			return nil, nil
		}),
	)
}

func TestNewPluginUnknownKindErrors(t *testing.T) {
	t.Parallel()

	_, err := oneKindPlugin().HandleEvent(t.Context(), Event{
		Envelope: v1.Envelope{ID: 1, Kind: "SomethingElse"},
		Body:     json.RawMessage(`{}`),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected kind")
}

func TestNewPluginUndecodableBodyErrors(t *testing.T) {
	t.Parallel()

	_, err := oneKindPlugin().HandleEvent(t.Context(), Event{
		Envelope: v1.Envelope{ID: 1, Kind: "IncidentCreated"},
		Body:     json.RawMessage(`{"summary":42}`),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unmarshal event IncidentCreated")
}

func TestNewPluginEmbedQueryDispatchesByEncoder(t *testing.T) {
	t.Parallel()

	plugin := NewPlugin(
		OnEncoder("summary-encoder", func(_ context.Context, query string) ([]float32, error) {
			return []float32{float32(len(query))}, nil
		}),
	)

	vector, err := plugin.EmbedQuery(t.Context(), "auth failure", "summary-encoder")
	require.NoError(t, err)
	assert.Equal(t, []float32{12}, vector, "the registered encoder embeds the query")
}

func TestNewPluginEmbedQueryUnknownEncoderErrors(t *testing.T) {
	t.Parallel()

	plugin := NewPlugin(
		OnEncoder("summary-encoder", func(_ context.Context, _ string) ([]float32, error) {
			return nil, nil
		}),
	)

	_, err := plugin.EmbedQuery(t.Context(), "auth failure", "detail-encoder")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown encoder")
}
