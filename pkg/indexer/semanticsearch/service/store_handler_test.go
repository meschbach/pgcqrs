package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"
	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

func mustJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func testIndex(name string) semanticsearch.Index {
	return semanticsearch.Index{Domain: "incidents", Stream: "events", Name: name}
}

func testScope(index semanticsearch.Index) *semanticsearchgrpc.IndexScope {
	return &semanticsearchgrpc.IndexScope{Domain: index.Domain, Stream: index.Stream, Index: index.Name}
}

func testEncoding() *semanticsearchgrpc.Encoding {
	return &semanticsearchgrpc.Encoding{Encoder: "byo", Dimension: 2}
}

func testUpsert(key string, vector []float32, metadataJSON string) *semanticsearchgrpc.Upsert {
	return &semanticsearchgrpc.Upsert{
		Key:          key,
		Encoding:     testEncoding(),
		Vector:       vector,
		Text:         key + " text",
		MetadataJson: []byte(metadataJSON),
	}
}

func applyRequest(index semanticsearch.Index, eventID int64, mutations *semanticsearchgrpc.EmbeddingMutations, skip *semanticsearchgrpc.Skip) *semanticsearchgrpc.ApplyMutationsRequest {
	req := &semanticsearchgrpc.ApplyMutationsRequest{Scope: testScope(index), EventId: eventID}
	if skip != nil {
		req.Outcome = &semanticsearchgrpc.ApplyMutationsRequest_Skip{Skip: skip}
	} else {
		req.Outcome = &semanticsearchgrpc.ApplyMutationsRequest_Mutations{Mutations: mutations}
	}
	return req
}

func TestStoreHandlerAppliesMutationsAndNotifies(t *testing.T) {
	t.Parallel()

	store := semanticsearch.NewMemoryStore()
	registry := NewNotifierRegistry()
	handler := NewStoreHandler(store, registry)
	index := testIndex("apply")

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	reached := make(chan bool, 1)
	failures := make(chan error, 1)
	go func() {
		ok, err := registry.WaitForVersion(ctx, index, 7)
		failures <- err
		reached <- ok
	}()

	response, err := handler.ApplyMutations(t.Context(), applyRequest(index, 7, &semanticsearchgrpc.EmbeddingMutations{
		Upserts: []*semanticsearchgrpc.Upsert{
			testUpsert("first", []float32{1, 0}, `{"entity_type":"incident"}`),
			testUpsert("second", []float32{0, 1}, `{"entity_type":"incident"}`),
		},
	}, nil))
	require.NoError(t, err)
	assert.Equal(t, int64(7), response.GetLastIndexedEventId())
	require.NoError(t, <-failures)
	assert.True(t, <-reached, "waiters observe the committed position")

	position, err := store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, int64(7), position)

	results, err := store.Search(t.Context(), index, semanticsearch.Encoding{Encoder: "byo", Dimension: 2}, []float32{1, 0}, 10, 0, nil)
	require.NoError(t, err)
	require.Len(t, results, 2)
	assert.Equal(t, "first", results[0].Key)
	assert.Equal(t, int64(7), results[0].EventID)
	assert.JSONEq(t, `{"entity_type":"incident"}`, mustJSON(results[0].Metadata))
}

func TestStoreHandlerSkipAndEmptyRecordPosition(t *testing.T) {
	t.Parallel()

	store := semanticsearch.NewMemoryStore()
	registry := NewNotifierRegistry()
	handler := NewStoreHandler(store, registry)
	index := testIndex("skip")

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	firstReached := make(chan bool, 1)
	firstFailures := make(chan error, 1)
	go func() {
		ok, err := registry.WaitForVersion(ctx, index, 1)
		firstFailures <- err
		firstReached <- ok
	}()

	skipped, err := handler.ApplyMutations(t.Context(), applyRequest(index, 1, nil, &semanticsearchgrpc.Skip{Reason: "un watched"}))
	require.NoError(t, err)
	assert.Equal(t, int64(1), skipped.GetLastIndexedEventId())
	require.NoError(t, <-firstFailures)
	assert.True(t, <-firstReached, "skip commits notify waiters")

	empty, err := handler.ApplyMutations(t.Context(), applyRequest(index, 2, &semanticsearchgrpc.EmbeddingMutations{}, nil))
	require.NoError(t, err)
	assert.Equal(t, int64(2), empty.GetLastIndexedEventId())

	position, err := store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, int64(2), position, "empty batches advance position")
}

func TestStoreHandlerRejectsInvalidRequests(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		req  func(semanticsearch.Index) *semanticsearchgrpc.ApplyMutationsRequest
	}{
		{
			name: "unknown outcome",
			req: func(index semanticsearch.Index) *semanticsearchgrpc.ApplyMutationsRequest {
				return &semanticsearchgrpc.ApplyMutationsRequest{Scope: testScope(index), EventId: 2}
			},
		},
		{
			name: "invalid metadata",
			req: func(index semanticsearch.Index) *semanticsearchgrpc.ApplyMutationsRequest {
				return applyRequest(index, 2, &semanticsearchgrpc.EmbeddingMutations{
					Upserts: []*semanticsearchgrpc.Upsert{testUpsert("bad", []float32{1, 0}, `{"unterminated"`)},
				}, nil)
			},
		},
		{
			name: "null metadata",
			req: func(index semanticsearch.Index) *semanticsearchgrpc.ApplyMutationsRequest {
				return applyRequest(index, 2, &semanticsearchgrpc.EmbeddingMutations{
					Upserts: []*semanticsearchgrpc.Upsert{testUpsert("bad", []float32{1, 0}, `null`)},
				}, nil)
			},
		},
		{
			name: "missing encoder",
			req: func(index semanticsearch.Index) *semanticsearchgrpc.ApplyMutationsRequest {
				return applyRequest(index, 2, &semanticsearchgrpc.EmbeddingMutations{
					Upserts: []*semanticsearchgrpc.Upsert{{
						Key: "bad", Encoding: &semanticsearchgrpc.Encoding{Dimension: 2}, Vector: []float32{1, 0},
					}},
				}, nil)
			},
		},
		{
			name: "zero dimension",
			req: func(index semanticsearch.Index) *semanticsearchgrpc.ApplyMutationsRequest {
				return applyRequest(index, 2, &semanticsearchgrpc.EmbeddingMutations{
					Upserts: []*semanticsearchgrpc.Upsert{{
						Key: "bad", Encoding: &semanticsearchgrpc.Encoding{Encoder: "byo"}, Vector: []float32{1, 0},
					}},
				}, nil)
			},
		},
		{
			name: "missing scope",
			req: func(_ semanticsearch.Index) *semanticsearchgrpc.ApplyMutationsRequest {
				return &semanticsearchgrpc.ApplyMutationsRequest{
					Outcome: &semanticsearchgrpc.ApplyMutationsRequest_Skip{Skip: &semanticsearchgrpc.Skip{}},
				}
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			index := testIndex(tc.name)
			store := semanticsearch.NewMemoryStore()
			handler := NewStoreHandler(store, NewNotifierRegistry())
			_, err := handler.ApplyMutations(t.Context(), tc.req(index))
			require.Equal(t, codes.InvalidArgument, grpcstatus.Code(err))
		})
	}
}

func TestStoreHandlerDoesNotAdvancePositionOnFailedApply(t *testing.T) {
	t.Parallel()

	store := semanticsearch.NewMemoryStore()
	handler := NewStoreHandler(store, NewNotifierRegistry())
	index := testIndex("failed-apply")
	_, err := handler.ApplyMutations(t.Context(), applyRequest(index, 1, &semanticsearchgrpc.EmbeddingMutations{}, nil))
	require.NoError(t, err)

	_, err = handler.ApplyMutations(t.Context(), applyRequest(index, 2, &semanticsearchgrpc.EmbeddingMutations{
		Upserts: []*semanticsearchgrpc.Upsert{testUpsert("bad", []float32{1, 0}, `[]`)},
	}, nil))
	require.Equal(t, codes.InvalidArgument, grpcstatus.Code(err))

	position, err := store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, int64(1), position)
}
