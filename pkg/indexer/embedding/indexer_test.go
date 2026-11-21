package embedding

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePlugin is a scriptable Plugin double: it records every dispatched event
// and replays a queue of scripted responses (actions or errors).
type fakePlugin struct {
	mu           sync.Mutex
	spec         Specification
	seen         []Event
	script       []scripted
	queries      []string
	embedResult  []float32
	embedFailure error
}

type scripted struct {
	actions []EmbedAction
	err     error
}

func (p *fakePlugin) Specification() Specification { return p.spec }

func (p *fakePlugin) HandleEvent(_ context.Context, event Event) ([]EmbedAction, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, event)
	if len(p.script) == 0 {
		return nil, nil
	}
	next := p.script[0]
	p.script = p.script[1:]
	return next.actions, next.err
}

func (p *fakePlugin) EmbedQuery(_ context.Context, query, _ string) ([]float32, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queries = append(p.queries, query)
	if p.embedFailure != nil {
		return nil, p.embedFailure
	}
	if p.embedResult != nil {
		return p.embedResult, nil
	}
	return []float32{1, 0, 0}, nil
}

func (p *fakePlugin) dispatched() []Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Event(nil), p.seen...)
}

func TestIndexerQueryRegistersDeclaredKinds(t *testing.T) {
	t.Parallel()

	// Kind selection is asserted behaviorally (through a real watch) in the
	// pump tests: only declared kinds reach the plugin. Here we pin the
	// construction contract: the adapter captures the specification at
	// construction and the query is buildable without panic on a nil stream
	// (the pump supplies the real stream transport).
	plugin := &fakePlugin{spec: Specification{Kinds: []string{"IncidentCreated", "IncidentUpdated"}}}
	adapter := NewIndexer(Index{Domain: "d", Stream: "s", Name: "i"}, plugin, NewMemoryStore(), nil)

	assert.NotPanics(t, func() {
		_ = adapter.Query()
	})
	assert.Equal(t, Specification{Kinds: []string{"IncidentCreated", "IncidentUpdated"}}, adapter.spec)
}

func TestIndexerDispatchesEventsToPlugin(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	plugin := &fakePlugin{
		spec:   Specification{Kinds: []string{"IncidentCreated"}},
		script: []scripted{{actions: []EmbedAction{AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "critical failure in auth"}}}},
	}
	adapter := NewIndexer(Index{Domain: "incidents", Stream: "events", Name: "semantic"}, plugin, store, nil)

	err := adapter.dispatch(t.Context(), v1.Envelope{ID: 100}, json.RawMessage(`{"severity":"high"}`))
	require.NoError(t, err)

	seen := plugin.dispatched()
	require.Len(t, seen, 1)
	assert.Equal(t, int64(100), seen[0].Envelope.ID)
	assert.JSONEq(t, `{"severity":"high"}`, string(seen[0].Body))

	// The action landed in the store tagged with the producing event's ID.
	results, err := store.Search(t.Context(), Index{Domain: "incidents", Stream: "events", Name: "semantic"}, "bge-small", 384, []float32{1, 0}, 10, 0, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, int64(100), results[0].EventID)
	assert.Equal(t, "incident-42", results[0].Identity)
}

func TestIndexerDeliversEventsInOrder(t *testing.T) {
	t.Parallel()

	plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}}
	adapter := NewIndexer(Index{Domain: "d", Stream: "s", Name: "i"}, plugin, NewMemoryStore(), nil)

	for _, id := range []int64{100, 101, 102} {
		require.NoError(t, adapter.dispatch(t.Context(), v1.Envelope{ID: id}, json.RawMessage(`{}`)))
	}

	seen := plugin.dispatched()
	require.Len(t, seen, 3)
	assert.Equal(t, int64(100), seen[0].Envelope.ID)
	assert.Equal(t, int64(101), seen[1].Envelope.ID)
	assert.Equal(t, int64(102), seen[2].Envelope.ID)
}

func TestIndexerDomainGuardSkipsUndeclaredDomains(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	plugin := &fakePlugin{spec: Specification{Domains: []string{"incidents"}, Kinds: []string{"Any"}}}
	// The adapter is constructed per partition: this one serves "billing".
	adapter := NewIndexer(Index{Domain: "billing", Stream: "events", Name: "semantic"}, plugin, store, nil)

	err := adapter.dispatch(t.Context(), v1.Envelope{ID: 5}, json.RawMessage(`{}`))
	require.NoError(t, err)

	// The guard skips dispatch entirely: the plugin is not invoked and nothing
	// is written to the store — no actions and no position record.
	assert.Empty(t, plugin.dispatched())
	_, perr := store.Position(t.Context(), Index{Domain: "billing", Stream: "events", Name: "semantic"})
	var notFound *IndexNotFoundError
	require.ErrorAs(t, perr, &notFound, "guard-skipped events must not record a position or an index")

	// A miswired pump leaves no index trace: searches against that index fail
	// as not-found rather than returning results.
	_, err = store.Search(t.Context(), Index{Domain: "billing", Stream: "events", Name: "semantic"}, "bge-small", 384, []float32{1}, 1, 0, nil)
	var searchNotFound *IndexNotFoundError
	require.ErrorAs(t, err, &searchNotFound)
}

func TestIndexerEmptyDomainListMatchesEveryDomain(t *testing.T) {
	t.Parallel()

	plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}}
	adapter := NewIndexer(Index{Domain: "billing", Stream: "events", Name: "semantic"}, plugin, NewMemoryStore(), nil)

	require.NoError(t, adapter.dispatch(t.Context(), v1.Envelope{ID: 5}, json.RawMessage(`{}`)))
	assert.Len(t, plugin.dispatched(), 1, "empty domain list matches every domain the pump serves")
}

func TestIndexerPluginErrorPreservesHandlerErrorSemantics(t *testing.T) {
	t.Parallel()

	t.Run("recoverable error propagates as recoverable", func(t *testing.T) {
		t.Parallel()
		plugin := &fakePlugin{
			spec:   Specification{Kinds: []string{"Any"}},
			script: []scripted{{err: &indexer.RecoverableError{Err: errors.New("embedder rate limited")}}},
		}
		adapter := NewIndexer(Index{Domain: "d", Stream: "s", Name: "i"}, plugin, NewMemoryStore(), nil)

		err := adapter.dispatch(t.Context(), v1.Envelope{ID: 100}, json.RawMessage(`{}`))
		require.Error(t, err)
		assert.True(t, indexer.IsRecoverable(err), "wrapped plugin errors must keep HandlerError semantics")
	})

	t.Run("plain error propagates as non-recoverable", func(t *testing.T) {
		t.Parallel()
		plugin := &fakePlugin{
			spec:   Specification{Kinds: []string{"Any"}},
			script: []scripted{{err: errors.New("boom")}},
		}
		adapter := NewIndexer(Index{Domain: "d", Stream: "s", Name: "i"}, plugin, NewMemoryStore(), nil)

		err := adapter.dispatch(t.Context(), v1.Envelope{ID: 100}, json.RawMessage(`{}`))
		require.Error(t, err)
		assert.False(t, indexer.IsRecoverable(err))
	})

	t.Run("store failure propagates as non-recoverable", func(t *testing.T) {
		t.Parallel()
		plugin := &fakePlugin{
			spec:   Specification{Kinds: []string{"Any"}},
			script: []scripted{{actions: []EmbedAction{AppendEmbedding{Encoder: "e", Identity: "i", Vector: []float32{1}}}}},
		}
		adapter := NewIndexer(Index{Domain: "d", Stream: "s", Name: "i"}, plugin, &failingStore{}, nil)

		err := adapter.dispatch(t.Context(), v1.Envelope{ID: 100}, json.RawMessage(`{}`))
		require.Error(t, err)
		assert.False(t, indexer.IsRecoverable(err))
	})
}

// failingStore fails every write, to verify store-error propagation.
type failingStore struct{}

func (f *failingStore) ApplyEvent(context.Context, Index, int64, []EmbedAction) error {
	return errors.New("store unavailable")
}
func (f *failingStore) Search(context.Context, Index, string, int, []float32, int, float32, map[string]interface{}) ([]SearchResult, error) {
	return nil, errors.New("store unavailable")
}
func (f *failingStore) ResolveScope(context.Context, Index, string, int) error {
	return errors.New("store unavailable")
}
func (f *failingStore) Position(context.Context, Index) (int64, error) {
	return 0, errors.New("store unavailable")
}

// compile-time interface checks for test doubles.
var (
	_ Plugin          = (*fakePlugin)(nil)
	_ Store           = (*failingStore)(nil)
	_ indexer.Indexer = (*Indexer)(nil)
)
