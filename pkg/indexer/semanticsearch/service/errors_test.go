package service

import (
	"context"
	"errors"
	"testing"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"
	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

type errorStore struct {
	applyErr    error
	searchErr   error
	positionErr error
	position    int64
	searchCalls int
}

func (s *errorStore) Apply(context.Context, semanticsearch.Index, int64, *semanticsearch.Mutations) error {
	return s.applyErr
}

func (s *errorStore) Search(context.Context, semanticsearch.Index, semanticsearch.Encoding, []float32, int, float32, map[string]any) ([]semanticsearch.SearchResult, error) {
	s.searchCalls++
	return nil, s.searchErr
}

func (s *errorStore) Position(context.Context, semanticsearch.Index) (int64, error) {
	return s.position, s.positionErr
}

func TestErrorStatusMapsKnownErrors(t *testing.T) {
	t.Parallel()

	index := testIndex("errors")
	cases := []struct {
		name string
		err  error
		code codes.Code
	}{
		{name: "validation", err: &semanticsearch.ValidationError{Message: "bad vector"}, code: codes.InvalidArgument},
		{name: "unsupported dimension", err: &semanticsearch.UnsupportedDimensionError{Dimension: 5000}, code: codes.InvalidArgument},
		{name: "request validation", err: validationFailure("bad request"), code: codes.InvalidArgument},
		{name: "missing index", err: &semanticsearch.IndexNotFoundError{Index: index}, code: codes.NotFound},
		{name: "missing encoding", err: &semanticsearch.EncodingNotFoundError{Index: index, Encoding: semanticsearch.Encoding{Encoder: "byo", Dimension: 2}}, code: codes.NotFound},
		{name: "unknown", err: errors.New("store offline"), code: codes.Internal},
		{name: "canceled", err: context.Canceled, code: codes.Canceled},
		{name: "deadline", err: context.DeadlineExceeded, code: codes.DeadlineExceeded},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.code, grpcstatus.Code(ErrorStatus(tc.err)))
		})
	}
}

func TestHandlersMapStoreErrors(t *testing.T) {
	t.Parallel()

	t.Run("apply validation", func(t *testing.T) {
		t.Parallel()
		store := &errorStore{applyErr: &semanticsearch.ValidationError{Message: "bad vector"}}
		handler := NewStoreHandler(store, NewNotifierRegistry())
		_, err := handler.ApplyMutations(t.Context(), applyRequest(testIndex("apply-error"), 1, &semanticsearchgrpc.EmbeddingMutations{}, nil))
		require.Equal(t, codes.InvalidArgument, grpcstatus.Code(err))
	})

	t.Run("apply unknown encoding", func(t *testing.T) {
		t.Parallel()
		index := testIndex("apply-not-found")
		store := &errorStore{applyErr: &semanticsearch.EncodingNotFoundError{Index: index, Encoding: semanticsearch.Encoding{Encoder: "byo", Dimension: 2}}}
		handler := NewStoreHandler(store, NewNotifierRegistry())
		_, err := handler.ApplyMutations(t.Context(), applyRequest(index, 1, &semanticsearchgrpc.EmbeddingMutations{}, nil))
		require.Equal(t, codes.NotFound, grpcstatus.Code(err))
	})

	t.Run("apply internal", func(t *testing.T) {
		t.Parallel()
		store := &errorStore{applyErr: errors.New("connection lost")}
		handler := NewStoreHandler(store, NewNotifierRegistry())
		_, err := handler.ApplyMutations(t.Context(), applyRequest(testIndex("apply-internal"), 1, &semanticsearchgrpc.EmbeddingMutations{}, nil))
		require.Equal(t, codes.Internal, grpcstatus.Code(err))
	})

	t.Run("search validation", func(t *testing.T) {
		t.Parallel()
		store := &errorStore{searchErr: &semanticsearch.ValidationError{Message: "dimension mismatch"}, position: 3}
		handler := NewQueryHandler(store, NewNotifierRegistry())
		_, err := handler.Search(t.Context(), &semanticsearchgrpc.SearchRequest{
			Scope: testScope(testIndex("search-invalid")), Encoding: testEncoding(), QueryVector: []float32{1, 0},
		})
		require.Equal(t, codes.InvalidArgument, grpcstatus.Code(err))
	})

	t.Run("search missing index", func(t *testing.T) {
		t.Parallel()
		index := testIndex("search-not-found")
		store := &errorStore{searchErr: &semanticsearch.IndexNotFoundError{Index: index}, position: 3}
		handler := NewQueryHandler(store, NewNotifierRegistry())
		_, err := handler.Search(t.Context(), &semanticsearchgrpc.SearchRequest{
			Scope: testScope(index), Encoding: testEncoding(), QueryVector: []float32{1, 0},
		})
		require.Equal(t, codes.NotFound, grpcstatus.Code(err))
	})

	t.Run("version internal", func(t *testing.T) {
		t.Parallel()
		store := &errorStore{positionErr: errors.New("connection lost")}
		handler := NewQueryHandler(store, NewNotifierRegistry())
		_, err := handler.Version(t.Context(), &semanticsearchgrpc.VersionRequest{Scope: testScope(testIndex("version-internal"))})
		require.Equal(t, codes.Internal, grpcstatus.Code(err))
	})
}
