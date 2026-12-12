package service

import (
	"context"
	"testing"
	"time"

	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

type signalStore struct {
	QueryStore
	positionCalled chan struct{}
}

func (s *signalStore) Position(ctx context.Context, index vector.Index) (int64, error) {
	position, err := s.QueryStore.Position(ctx, index)
	select {
	case s.positionCalled <- struct{}{}:
	default:
	}
	return position, err
}

func searchRequest(index vector.Index, adjust func(*semanticsearchgrpc.SearchRequest)) *semanticsearchgrpc.SearchRequest {
	req := &semanticsearchgrpc.SearchRequest{
		Scope:        testScope(index),
		Encoding:     testEncoding(),
		QueryVector:  []float32{1, 0},
		TopK:         5,
		TimeoutMs:    0,
		AfterVersion: 0,
	}
	if adjust != nil {
		adjust(req)
	}
	return req
}

func TestQueryHandlerSearchesAndReportsVersion(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	handler := NewQueryHandler(store, NewNotifierRegistry())
	index := testIndex("search")
	require.NoError(t, store.Apply(t.Context(), index, 5, &vector.Mutations{
		Upserts: []vector.Upsert{{
			Key: "doc-1", Encoding: vector.Encoding{Encoder: "byo", Dimension: 2},
			Vector: []float32{1, 0}, Text: "doc-1 text",
			Metadata: map[string]any{"labels": map[string]any{"team": "search"}},
		}},
	}))

	minScore := float32(0.5)
	resp, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.MinScore = &minScore
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, resp.GetStatus())
	assert.Equal(t, int64(5), resp.GetLastIndexedEventId())
	assert.Equal(t, "byo", resp.GetEncoding().GetEncoder())
	assert.Equal(t, uint32(2), resp.GetEncoding().GetDimension())
	require.Len(t, resp.GetResults(), 1)
	result := resp.GetResults()[0]
	assert.Equal(t, int64(5), result.GetEventId())
	assert.Equal(t, "doc-1", result.GetKey())
	assert.Equal(t, "doc-1 text", result.GetText())
	assert.JSONEq(t, `{"labels":{"team":"search"}}`, string(result.GetMetadataJson()))
	assert.InDelta(t, 1.0, result.GetScore(), 0.001)

	version, err := handler.Version(t.Context(), &semanticsearchgrpc.VersionRequest{Scope: testScope(index)})
	require.NoError(t, err)
	assert.Equal(t, int64(5), version.GetLastIndexedEventId())
}

func TestQueryHandlerPredicatesUseContainment(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	handler := NewQueryHandler(store, NewNotifierRegistry())
	index := testIndex("predicates")
	require.NoError(t, store.Apply(t.Context(), index, 1, &vector.Mutations{
		Upserts: []vector.Upsert{
			{
				Key: "match", Encoding: vector.Encoding{Encoder: "byo", Dimension: 2},
				Vector:   []float32{1, 0},
				Metadata: map[string]any{"labels": map[string]any{"team": "search"}, "tags": []any{"r1", "r2"}},
			},
			{
				Key: "other", Encoding: vector.Encoding{Encoder: "byo", Dimension: 2},
				Vector:   []float32{1, 0},
				Metadata: map[string]any{"labels": map[string]any{"team": "docs"}, "tags": []any{"r1"}},
			},
		},
	}))

	matching, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.PredicatesJson = []byte(`{"labels":{"team":"search"},"tags":["r2"]}`)
	}))
	require.NoError(t, err)
	require.Len(t, matching.GetResults(), 1)
	assert.Equal(t, "match", matching.GetResults()[0].GetKey())

	typeMismatch, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.PredicatesJson = []byte(`{"labels":"search"}`)
	}))
	require.NoError(t, err)
	assert.Empty(t, typeMismatch.GetResults())
}

func TestQueryHandlerRejectsInvalidRequests(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		adjust func(*semanticsearchgrpc.SearchRequest)
	}{
		{name: "negative top_k", adjust: func(req *semanticsearchgrpc.SearchRequest) { req.TopK = -1 }},
		{name: "negative timeout", adjust: func(req *semanticsearchgrpc.SearchRequest) { req.TimeoutMs = -1 }},
		{name: "missing query vector", adjust: func(req *semanticsearchgrpc.SearchRequest) { req.QueryVector = nil }},
		{name: "missing scope", adjust: func(req *semanticsearchgrpc.SearchRequest) { req.Scope = nil }},
		{name: "missing encoding", adjust: func(req *semanticsearchgrpc.SearchRequest) { req.Encoding = nil }},
		{name: "zero dimension", adjust: func(req *semanticsearchgrpc.SearchRequest) { req.Encoding.Dimension = 0 }},
		{name: "invalid JSON", adjust: func(req *semanticsearchgrpc.SearchRequest) { req.PredicatesJson = []byte(`{"broken"`) }},
		{name: "null JSON", adjust: func(req *semanticsearchgrpc.SearchRequest) { req.PredicatesJson = []byte(`null`) }},
		{name: "array JSON", adjust: func(req *semanticsearchgrpc.SearchRequest) { req.PredicatesJson = []byte(`[1]`) }},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &errorStore{position: 1}
			handler := NewQueryHandler(store, NewNotifierRegistry())
			_, err := handler.Search(t.Context(), searchRequest(testIndex("invalid-search"), tc.adjust))
			require.Equal(t, codes.InvalidArgument, grpcstatus.Code(err))
			assert.Zero(t, store.searchCalls, "invalid requests do not reach the store")
		})
	}
}

func TestQueryHandlerStatusWithoutWaiting(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	handler := NewQueryHandler(store, NewNotifierRegistry())
	index := testIndex("stale")
	require.NoError(t, store.Apply(t.Context(), index, 2, &vector.Mutations{
		Upserts: []vector.Upsert{{
			Key: "doc", Encoding: vector.Encoding{Encoder: "byo", Dimension: 2}, Vector: []float32{1, 0},
		}},
	}))

	stale, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.AfterVersion = 3
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_STALE, stale.GetStatus())
	assert.Equal(t, int64(2), stale.GetLastIndexedEventId())

	current, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.AfterVersion = 2
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, current.GetStatus())
}

func TestQueryHandlerUntilVersionZeroTimeout(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	handler := NewQueryHandler(store, NewNotifierRegistry())
	index := testIndex("zero-timeout")
	require.NoError(t, store.Apply(t.Context(), index, 2, &vector.Mutations{
		Upserts: []vector.Upsert{{
			Key: "doc", Encoding: vector.Encoding{Encoder: "byo", Dimension: 2}, Vector: []float32{1, 0},
		}},
	}))

	unsatisfied, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.UntilVersion = 3
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_TIMEOUT, unsatisfied.GetStatus())
	assert.Len(t, unsatisfied.GetResults(), 1)

	satisfied, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.UntilVersion = 2
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, satisfied.GetStatus())
}

func TestQueryHandlerWaitsForUntilVersion(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	registry := NewNotifierRegistry()
	signals := make(chan struct{}, 1)
	query := NewQueryHandler(&signalStore{QueryStore: store, positionCalled: signals}, registry)
	storeHandler := NewStoreHandler(store, registry)
	index := testIndex("wait")
	require.NoError(t, store.Apply(t.Context(), index, 1, &vector.Mutations{
		Upserts: []vector.Upsert{{
			Key: "seed", Encoding: vector.Encoding{Encoder: "byo", Dimension: 2}, Vector: []float32{1, 0},
		}},
	}))

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	responses := make(chan *semanticsearchgrpc.SearchResponse, 1)
	failures := make(chan error, 1)
	go func() {
		resp, err := query.Search(ctx, searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
			req.UntilVersion = 3
			req.TimeoutMs = 1500
		}))
		failures <- err
		responses <- resp
	}()

	select {
	case <-signals:
	case <-ctx.Done():
		t.Fatal("search did not check the index position")
	}
	_, err := storeHandler.ApplyMutations(t.Context(), applyRequest(index, 3, &semanticsearchgrpc.EmbeddingMutations{
		Upserts: []*semanticsearchgrpc.Upsert{testUpsert("woken", []float32{1, 0}, `{}`)},
	}, nil))
	require.NoError(t, err)
	require.NoError(t, <-failures)
	resp := <-responses
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, resp.GetStatus())
	assert.Equal(t, int64(3), resp.GetLastIndexedEventId())
	require.Len(t, resp.GetResults(), 2)
	keys := []string{resp.GetResults()[0].GetKey(), resp.GetResults()[1].GetKey()}
	assert.Contains(t, keys, "woken")
}

func TestQueryHandlerMissingIndexWaitsForFirstWrite(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	registry := NewNotifierRegistry()
	signals := make(chan struct{}, 1)
	query := NewQueryHandler(&signalStore{QueryStore: store, positionCalled: signals}, registry)
	storeHandler := NewStoreHandler(store, registry)
	index := testIndex("missing-index-wait")

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	responses := make(chan *semanticsearchgrpc.SearchResponse, 1)
	failures := make(chan error, 1)
	go func() {
		resp, err := query.Search(ctx, searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
			req.UntilVersion = 3
			req.TimeoutMs = 1500
		}))
		failures <- err
		responses <- resp
	}()

	select {
	case <-signals:
	case <-ctx.Done():
		t.Fatal("search did not check the missing index position")
	}
	_, err := storeHandler.ApplyMutations(t.Context(), applyRequest(index, 3, &semanticsearchgrpc.EmbeddingMutations{
		Upserts: []*semanticsearchgrpc.Upsert{testUpsert("first", []float32{1, 0}, `{}`)},
	}, nil))
	require.NoError(t, err)
	require.NoError(t, <-failures)
	resp := <-responses
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, resp.GetStatus())
	assert.Equal(t, int64(3), resp.GetLastIndexedEventId())
	require.Len(t, resp.GetResults(), 1)
	assert.Equal(t, "first", resp.GetResults()[0].GetKey())
}

func TestQueryHandlerWaitExpires(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	handler := NewQueryHandler(store, NewNotifierRegistry())
	index := testIndex("expired")
	require.NoError(t, store.Apply(t.Context(), index, 1, &vector.Mutations{
		Upserts: []vector.Upsert{{
			Key: "doc", Encoding: vector.Encoding{Encoder: "byo", Dimension: 2}, Vector: []float32{1, 0},
		}},
	}))

	resp, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.UntilVersion = 2
		req.TimeoutMs = 10
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_TIMEOUT, resp.GetStatus())
}

func TestQueryHandlerUntilVersionTakesPrecedence(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	handler := NewQueryHandler(store, NewNotifierRegistry())
	index := testIndex("precedence")
	require.NoError(t, store.Apply(t.Context(), index, 2, &vector.Mutations{
		Upserts: []vector.Upsert{{
			Key: "doc", Encoding: vector.Encoding{Encoder: "byo", Dimension: 2}, Vector: []float32{1, 0},
		}},
	}))

	timeout, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.UntilVersion = 3
		req.AfterVersion = 1
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_TIMEOUT, timeout.GetStatus())

	ok, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.UntilVersion = 2
		req.AfterVersion = 100
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, ok.GetStatus())
}

func TestQueryHandlerMissingIndexReportsVersionConstraints(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	handler := NewQueryHandler(store, NewNotifierRegistry())
	index := testIndex("missing-index")

	version, err := handler.Version(t.Context(), &semanticsearchgrpc.VersionRequest{Scope: testScope(index)})
	require.NoError(t, err)
	assert.Zero(t, version.GetLastIndexedEventId())

	stale, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.AfterVersion = 7
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_STALE, stale.GetStatus())
	assert.Empty(t, stale.GetResults())

	timeout, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.UntilVersion = 7
	}))
	require.NoError(t, err)
	assert.Equal(t, semanticsearchgrpc.SearchStatus_SEARCH_STATUS_TIMEOUT, timeout.GetStatus())
	assert.Empty(t, timeout.GetResults())

	_, err = handler.Search(t.Context(), searchRequest(index, nil))
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, grpcstatus.Code(err))
}

func TestMinScorePresenceAndZero(t *testing.T) {
	t.Parallel()

	store := vector.NewMemoryStore()
	handler := NewQueryHandler(store, NewNotifierRegistry())
	index := testIndex("min-score-presence")
	encoding := vector.Encoding{Encoder: "byo", Dimension: 2}
	require.NoError(t, store.Apply(t.Context(), index, 1, &vector.Mutations{
		Upserts: []vector.Upsert{
			{Key: "pos", Encoding: encoding, Vector: []float32{1, 0}},
			{Key: "zero", Encoding: encoding, Vector: []float32{0, 1}},
			{Key: "neg", Encoding: encoding, Vector: []float32{-1, 0}},
		},
	}))

	// unset min_score applies no threshold
	unset, err := handler.Search(t.Context(), searchRequest(index, nil))
	require.NoError(t, err)
	assert.Len(t, unset.GetResults(), 3)

	// explicit min_score=0 excludes negative-cosine results (req.MinScore != nil)
	zero := float32(0)
	withZero, err := handler.Search(t.Context(), searchRequest(index, func(req *semanticsearchgrpc.SearchRequest) {
		req.MinScore = &zero
	}))
	require.NoError(t, err)
	require.Len(t, withZero.GetResults(), 2)
	for _, result := range withZero.GetResults() {
		assert.NotEqual(t, "neg", result.GetKey())
		assert.GreaterOrEqual(t, result.GetScore(), float32(0))
	}
}
