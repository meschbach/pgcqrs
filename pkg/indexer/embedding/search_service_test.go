package embedding

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	embeddinggrpc "github.com/meschbach/pgcqrs/pkg/indexer/embedding/grpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// searchHarness stands up the search service on an in-process gRPC server
// over the memory store, returning a connected client.
func searchHarness(t *testing.T, plugin Plugin, store Store) (embeddinggrpc.EmbeddingSearchClient, Index) {
	t.Helper()

	index := Index{Domain: "incidents", Stream: "events", Name: "semantic"}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer()
	embeddinggrpc.RegisterEmbeddingSearchServer(server, NewSearchService(plugin, store))
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		// Serve returns nil when stopped via Stop.
		require.NoError(t, <-serveErr)
	})

	conn, err := grpc.NewClient(listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })

	return embeddinggrpc.NewEmbeddingSearchClient(conn), index
}

func TestSearchServiceServesResults(t *testing.T) {
	t.Parallel()

	plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}, embedResult: []float32{1, 0}}
	store := NewMemoryStore()
	require.NoError(t, store.ApplyEvent(t.Context(), Index{Domain: "incidents", Stream: "events", Name: "semantic"}, 250,
		[]EmbedAction{
			AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "critical failure in auth", Metadata: map[string]interface{}{"severity": "critical"}},
		}))
	// Events 251-300 produced no actions: the reported lag still reflects them.
	require.NoError(t, store.ApplyEvent(t.Context(), Index{Domain: "incidents", Stream: "events", Name: "semantic"}, 300, nil))

	client, index := searchHarness(t, plugin, store)

	resp, err := client.Search(t.Context(), &embeddinggrpc.SearchRequest{
		Domain:         index.Domain,
		Stream:         index.Stream,
		Index:          index.Name,
		Encoder:        "bge-small",
		Dimension:      384,
		Query:          "authentication failure",
		TopK:           5,
		PredicatesJson: []byte(`{"severity":"critical"}`),
	})
	require.NoError(t, err)

	// The plugin embedded the query with the requested encoder.
	require.Equal(t, []string{"authentication failure"}, plugin.queries)

	require.Len(t, resp.GetResults(), 1)
	result := resp.GetResults()[0]
	assert.Equal(t, int64(250), result.GetEventId(), "results carry the producing event's ID")
	assert.Equal(t, "incident-42", result.GetIdentity())
	assert.Equal(t, "critical failure in auth", result.GetText())
	assert.JSONEq(t, `{"severity":"critical"}`, string(result.GetMetadataJson()))
	assert.InDelta(t, 1.0, result.GetScore(), 0.001, "cosine similarity: higher is more similar")

	assert.Equal(t, "bge-small", resp.GetEncoder())
	assert.Equal(t, int32(384), resp.GetDimension())
	assert.Equal(t, int64(300), resp.GetLastIndexedEventId(),
		"lag reflects processed events, not only the highest stored embedding's event ID")
}

func TestSearchServiceMinScoreExcludes(t *testing.T) {
	t.Parallel()

	plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}, embedResult: []float32{1, 0}}
	store := NewMemoryStore()
	require.NoError(t, store.ApplyEvent(t.Context(), Index{Domain: "incidents", Stream: "events", Name: "semantic"}, 1,
		[]EmbedAction{
			AppendEmbedding{Encoder: "bge-small", Identity: "near", Vector: []float32{1, 0}},
			AppendEmbedding{Encoder: "bge-small", Identity: "far", Vector: []float32{0, 1}},
		}))

	client, index := searchHarness(t, plugin, store)

	minScore := float32(0.9)
	resp, err := client.Search(t.Context(), &embeddinggrpc.SearchRequest{
		Domain:    index.Domain,
		Stream:    index.Stream,
		Index:     index.Name,
		Encoder:   "bge-small",
		Dimension: 384,
		Query:     "anything",
		TopK:      5,
		MinScore:  &minScore,
	})
	require.NoError(t, err)

	require.Len(t, resp.GetResults(), 1)
	assert.Equal(t, "near", resp.GetResults()[0].GetIdentity())
}

func TestSearchServiceUnknownTargets(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	require.NoError(t, store.ApplyEvent(t.Context(), Index{Domain: "incidents", Stream: "events", Name: "semantic"}, 1,
		[]EmbedAction{AppendEmbedding{Encoder: "bge-small", Identity: "i", Vector: []float32{1}}}))

	// Each subtest owns its plugin so the embed-skip assertions stay
	// race-free: unknown targets fail at the store's gate, before the
	// plugin is ever asked to embed.
	t.Run("never-written index is NotFound", func(t *testing.T) {
		t.Parallel()
		plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}}
		client, _ := searchHarness(t, plugin, store)

		_, err := client.Search(t.Context(), &embeddinggrpc.SearchRequest{
			Domain: "prod", Stream: "events", Index: "never-created",
			Encoder: "bge-small", Dimension: 384, Query: "x",
		})
		require.Error(t, err)
		assert.Equal(t, codes.NotFound, status.Code(err))
		assert.Contains(t, err.Error(), "never-created")
		assert.Empty(t, plugin.queries, "unknown targets fail before the plugin spends encoder work")
	})

	t.Run("unregistered encoder is NotFound", func(t *testing.T) {
		t.Parallel()
		plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}}
		client, index := searchHarness(t, plugin, store)

		_, err := client.Search(t.Context(), &embeddinggrpc.SearchRequest{
			Domain: index.Domain, Stream: index.Stream, Index: index.Name,
			Encoder: "unknown-encoder", Dimension: 384, Query: "x",
		})
		require.Error(t, err)
		assert.Equal(t, codes.NotFound, status.Code(err))
		assert.Contains(t, err.Error(), "unknown-encoder")
		assert.Empty(t, plugin.queries, "unknown targets fail before the plugin spends encoder work")
	})

	t.Run("unsupported dimension is InvalidArgument", func(t *testing.T) {
		t.Parallel()
		plugin := &fakePlugin{spec: Specification{Kinds: []string{"Any"}}}
		client, index := searchHarness(t, plugin, store)

		_, err := client.Search(t.Context(), &embeddinggrpc.SearchRequest{
			Domain: index.Domain, Stream: index.Stream, Index: index.Name,
			Encoder: "bge-small", Dimension: 1536, Query: "x",
		})
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		assert.Empty(t, plugin.queries, "unsupported dimensions fail before the plugin spends encoder work")
	})
}

func TestSearchServicePluginEmbeddingFailure(t *testing.T) {
	t.Parallel()

	plugin := &failingEmbedPlugin{}
	// The target exists so the store's gate passes and the plugin's own
	// embedding failure is what surfaces.
	store := NewMemoryStore()
	require.NoError(t, store.ApplyEvent(t.Context(), Index{Domain: "incidents", Stream: "events", Name: "semantic"}, 1,
		[]EmbedAction{AppendEmbedding{Encoder: "bge-small", Identity: "i", Vector: []float32{1}}}))
	client, index := searchHarness(t, plugin, store)

	_, err := client.Search(t.Context(), &embeddinggrpc.SearchRequest{
		Domain: index.Domain, Stream: index.Stream, Index: index.Name,
		Encoder: "bge-small", Dimension: 384, Query: "x",
	})
	require.Error(t, err)
	assert.Equal(t, codes.Internal, status.Code(err))
}

// failingEmbedPlugin fails query embedding.
type failingEmbedPlugin struct{}

func (f *failingEmbedPlugin) Specification() Specification { return Specification{} }
func (f *failingEmbedPlugin) HandleEvent(context.Context, Event) ([]EmbedAction, error) {
	return nil, nil
}
func (f *failingEmbedPlugin) EmbedQuery(context.Context, string, string) ([]float32, error) {
	return nil, errors.New("embedder offline")
}

var _ Plugin = (*failingEmbedPlugin)(nil)

// compile-time check for the harness time import (used by callers extending it).
var _ = time.Second
