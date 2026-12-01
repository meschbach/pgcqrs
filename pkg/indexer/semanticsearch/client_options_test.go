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

func TestWorkerOptions(t *testing.T) {
	t.Parallel()
	store := vector.NewMemoryStore()
	called := false
	handler := func(_ context.Context, _ v1.Envelope, _ json.RawMessage) (*vector.Mutations, error) {
		called = true
		return nil, nil
	}
	config := workerConfig{}
	options := []WorkerOption{
		WithKinds("second", "first"),
		WithHolder("operator-a"),
		WithTTL(2 * time.Second),
		WithMemory(store),
		WithHandler(handler),
		nil,
	}
	for _, option := range options {
		if option != nil {
			option.applyWorker(&config)
		}
	}

	assert.Equal(t, []string{"second", "first"}, config.kinds)
	assert.Equal(t, "operator-a", config.holder)
	assert.Equal(t, 2*time.Second, config.ttl)
	assert.Same(t, store, config.store)
	require.NotNil(t, config.handler)
	_, err := config.handler(t.Context(), v1.Envelope{}, nil)
	require.NoError(t, err)
	assert.True(t, called)
	assert.Equal(t, []string{"first", "second"}, orderedKinds(config.kinds))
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
