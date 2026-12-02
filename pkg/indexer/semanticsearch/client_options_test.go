package semanticsearch

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type optionEvent struct {
	Text string `json:"text"`
}

func TestWorkerOptions(t *testing.T) {
	t.Parallel()
	store := vector.NewMemoryStore()
	handler := func(_ context.Context, _ v1.Envelope, _ *optionEvent) (*vector.Mutations, error) {
		return nil, nil
	}
	config := workerConfig{}
	options := []WorkerOption{
		OnKind("second", handler),
		WithHolder("operator-a"),
		WithTTL(2 * time.Second),
		WithMemory(store),
		OnKind("first", handler),
		nil,
	}
	for _, option := range options {
		if option != nil {
			option.applyWorker(&config)
		}
	}

	registrations, err := config.validated()
	require.NoError(t, err)
	assert.Equal(t, []string{"first", "second"}, registrations.kinds)
	assert.Equal(t, "operator-a", config.holder)
	assert.Equal(t, 2*time.Second, config.ttl)
	assert.Same(t, store, config.store)
	require.Len(t, registrations.handlers, 2)
	_, err = registrations.handlers["first"](t.Context(), v1.Envelope{}, json.RawMessage(`{}`))
	require.NoError(t, err)
}

func TestOnKindDecodesTypedEvent(t *testing.T) {
	t.Parallel()
	var received string
	config := workerConfig{}
	OnKind("incident", func(_ context.Context, _ v1.Envelope, event *optionEvent) (*vector.Mutations, error) {
		received = event.Text
		return nil, nil
	}).applyWorker(&config)
	registrations, err := config.validated()
	require.NoError(t, err)

	_, err = registrations.handlers["incident"](t.Context(), v1.Envelope{}, json.RawMessage(`{"text":"hello"}`))
	require.NoError(t, err)
	assert.Equal(t, "hello", received)

	_, err = registrations.handlers["incident"](t.Context(), v1.Envelope{}, json.RawMessage(`{`))
	require.ErrorContains(t, err, `decode "incident" event`)
}

func TestOnRawKindPassesRawJSON(t *testing.T) {
	t.Parallel()
	var received json.RawMessage
	config := workerConfig{}
	OnRawKind("incident", func(_ context.Context, _ v1.Envelope, raw json.RawMessage) (*vector.Mutations, error) {
		received = raw
		return nil, nil
	}).applyWorker(&config)
	registrations, err := config.validated()
	require.NoError(t, err)

	raw := json.RawMessage(`{"text":"hello"}`)
	_, err = registrations.handlers["incident"](t.Context(), v1.Envelope{}, raw)
	require.NoError(t, err)
	assert.Equal(t, raw, received)
}

func TestWorkerHandlerValidation(t *testing.T) {
	t.Parallel()
	handler := func(context.Context, v1.Envelope, *optionEvent) (*vector.Mutations, error) {
		return nil, nil
	}
	cases := []struct {
		name    string
		options []WorkerOption
		message string
	}{
		{name: "missing registrations", message: "at least one OnKind"},
		{name: "empty kind", options: []WorkerOption{OnKind("", handler)}, message: "must not be empty"},
		{name: "nil handler", options: []WorkerOption{OnKind[optionEvent]("kind", nil)}, message: "must not be nil"},
		{
			name:    "duplicate kind",
			options: []WorkerOption{OnKind("kind", handler), OnKind("kind", handler)},
			message: "more than once",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			config := workerConfig{}
			for _, option := range tc.options {
				option.applyWorker(&config)
			}
			_, err := config.validated()
			var validation *vector.ValidationError
			require.ErrorAs(t, err, &validation)
			require.ErrorContains(t, err, tc.message)
		})
	}
}

func TestClientOptionsApplyToBothConfigs(t *testing.T) {
	t.Parallel()
	store := vector.NewMemoryStore()
	clientOptions := []ClientOption{WithMemory(store), WithHolder("shared-holder")}
	worker := workerConfig{}
	query := queryConfig{}
	for _, option := range clientOptions {
		option.applyWorker(&worker)
		option.applyQuery(&query)
	}

	assert.Same(t, store, worker.store)
	assert.Same(t, store, query.store)
	assert.Equal(t, "shared-holder", worker.holder)
	assert.Equal(t, "shared-holder", query.holder)
}

func TestSearchOptions(t *testing.T) {
	t.Parallel()
	config := searchConfig{}
	options := []SearchOption{
		TopK(7),
		MinScore(0.25),
		Predicates(map[string]any{"tenant": "acme"}),
		After(11),
		UntilIndexed(12, 40*time.Millisecond),
		nil,
	}
	for _, option := range options {
		if option != nil {
			option.applySearch(&config)
		}
	}

	require.NoError(t, config.validate())
	assert.Equal(t, 7, config.topK)
	assert.InDelta(t, 0.25, config.minScore, 0.0001)
	assert.Equal(t, map[string]any{"tenant": "acme"}, config.predicates)
	assert.Equal(t, int64(11), config.after)
	assert.Equal(t, int64(12), config.until)
	assert.True(t, config.hasUntil)
	assert.Equal(t, 40*time.Millisecond, config.timeout)

	var validation *vector.ValidationError
	require.ErrorAs(t, searchConfig{topK: -1}.validate(), &validation)
	require.ErrorAs(t, searchConfig{timeout: -time.Second}.validate(), &validation)
}
