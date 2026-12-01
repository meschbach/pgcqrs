package semanticsearch

import (
	"context"
	"testing"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestTranslateError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	index := testIndex("errors")
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}

	err := translateError(ctx, status.Error(codes.Canceled, "gone"), index, encoding)
	require.ErrorIs(t, err, context.Canceled)
	err = translateError(ctx, status.Error(codes.DeadlineExceeded, "late"), index, encoding)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	var encodingMissing *vector.EncodingNotFoundError
	err = translateError(ctx, status.Error(codes.NotFound, "encoding not found"), index, encoding)
	require.ErrorAs(t, err, &encodingMissing)
	var indexMissing *vector.IndexNotFoundError
	err = translateError(ctx, status.Error(codes.NotFound, "index not found"), index, encoding)
	require.ErrorAs(t, err, &indexMissing)
	var unsupported *vector.UnsupportedDimensionError
	err = translateError(ctx, status.Error(codes.InvalidArgument, "unsupported dimension"), index, encoding)
	require.ErrorAs(t, err, &unsupported)
	var validation *vector.ValidationError
	err = translateError(ctx, status.Error(codes.InvalidArgument, "bad input"), index, encoding)
	require.ErrorAs(t, err, &validation)

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	err = translateError(canceledCtx, status.Error(codes.NotFound, "encoding not found"), index, encoding)
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "encoding not found")
}

func TestWireStatusAndScalarHelpers(t *testing.T) {
	t.Parallel()
	converted, err := wireStatus(semanticsearchpb.SearchStatus_SEARCH_STATUS_STALE)
	require.NoError(t, err)
	assert.Equal(t, StatusStale, converted)
	_, err = wireStatus(semanticsearchpb.SearchStatus(99))
	require.Error(t, err)

	var validation *vector.ValidationError
	_, err = wireEncoding(vector.Encoding{Encoder: "fnv1a", Dimension: 0})
	require.ErrorAs(t, err, &validation)
	_, err = wireEncoding(vector.Encoding{Encoder: "fnv1a", Dimension: -1})
	require.ErrorAs(t, err, &validation)

	encoded, err := marshalObject(map[string]any{"tenant": "acme"}, "metadata_json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"tenant":"acme"}`, string(encoded))
	_, err = marshalObject(map[string]any{"bad": func() {}}, "metadata_json")
	require.ErrorAs(t, err, &validation)
	decoded, err := unmarshalObject(encoded, "metadata_json")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"tenant": "acme"}, decoded)
}
