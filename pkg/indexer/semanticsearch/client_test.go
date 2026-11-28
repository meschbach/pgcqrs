package semanticsearch

import (
	"context"
	"os"
	"sync"
	"testing"

	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

const serviceURLEnv = "PGCQRS_SEMANTIC_SEARCH_SERVICE_URL"

var clientTestLock sync.Mutex

func lockClientConstruction(t *testing.T) {
	t.Helper()
	clientTestLock.Lock()
	t.Cleanup(func() { clientTestLock.Unlock() })
}

func setServiceURL(t *testing.T, value string) {
	t.Helper()
	lockClientConstruction(t)
	envLock.Lock()
	previous, present := os.LookupEnv(serviceURLEnv)
	require.NoError(t, os.Setenv(serviceURLEnv, value))
	envLock.Unlock()
	t.Cleanup(func() {
		envLock.Lock()
		defer envLock.Unlock()
		if present {
			require.NoError(t, os.Setenv(serviceURLEnv, previous))
			return
		}
		require.NoError(t, os.Unsetenv(serviceURLEnv))
	})
}

type noFeatureTransport struct {
	v1.Transport
}

type featureTransport struct {
	v1.Transport
	conn   *grpc.ClientConn
	memory bool
}

func (f *featureTransport) SemanticSearchConnectivity() v1.SemanticSearchConnectivity {
	return v1.SemanticSearchConnectivity{GRPC: f.conn, Memory: f.memory}
}

func (f *featureTransport) LockConnectivity() v1.LockConnectivity {
	return v1.LockConnectivity{GRPC: f.conn, Memory: f.memory}
}

func TestWithQueryWithoutFeatureUsesOverride(t *testing.T) {
	t.Parallel()
	setServiceURL(t, "127.0.0.1:1")
	sys := &v1.System{Transport: noFeatureTransport{}}

	client, err := WithQuery(t.Context(), sys, testIndex("override"))
	require.NoError(t, err)
	query, ok := client.(*queryClient)
	require.True(t, ok)
	require.NotNil(t, query.owned)
	require.NoError(t, client.Close())
}

func TestWithQueryDefaultGRPCIsNotOwned(t *testing.T) {
	t.Parallel()
	conn, err := grpc.NewClient("127.0.0.1:1", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	transport := &featureTransport{Transport: v1.NewMemoryTransport(), conn: conn}
	lockClientConstruction(t)

	client, err := WithQuery(t.Context(), v1.NewSystem(transport), testIndex("feature-grpc"))
	require.NoError(t, err)
	query, ok := client.(*queryClient)
	require.True(t, ok)
	require.Equal(t, backendGRPC, query.backend)
	require.Nil(t, query.owned)
	require.NoError(t, client.Close())
}

func TestWithQueryMemoryRequiresExplicitStore(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("memory-explicit")

	_, err := WithQuery(t.Context(), sys, index)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WithMemory(store)")

	client, err := WithQuery(t.Context(), sys, index, WithMemory(NewMemoryStore()))
	require.NoError(t, err)
	query, ok := client.(*queryClient)
	require.True(t, ok)
	require.Equal(t, backendMemory, query.backend)
	require.NoError(t, client.Close())
}

func TestWithQueryExplicitMemoryIgnoresMissingTransportFeature(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	sys := &v1.System{Transport: noFeatureTransport{}}

	client, err := WithQuery(t.Context(), sys, testIndex("explicit-memory"), WithMemory(NewMemoryStore()))
	require.NoError(t, err)
	query, ok := client.(*queryClient)
	require.True(t, ok)
	assert.Equal(t, backendMemory, query.backend)
	require.NoError(t, client.Close())
}

func TestWithQueryUnsupportedTransport(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	sys := &v1.System{Transport: noFeatureTransport{}}

	client, err := WithQuery(t.Context(), sys, testIndex("unsupported"))
	require.Error(t, err)
	require.Nil(t, client)
	assert.Contains(t, err.Error(), "no semantic-search connectivity")
}

func TestTranslateError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	index := testIndex("errors")
	encoding := Encoding{Encoder: "fnv1a", Dimension: 3}

	err := translateError(ctx, status.Error(codes.Canceled, "gone"), index, encoding)
	require.ErrorIs(t, err, context.Canceled)
	err = translateError(ctx, status.Error(codes.DeadlineExceeded, "late"), index, encoding)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	var encodingMissing *EncodingNotFoundError
	err = translateError(ctx, status.Error(codes.NotFound, "encoding not found"), index, encoding)
	require.ErrorAs(t, err, &encodingMissing)
	var indexMissing *IndexNotFoundError
	err = translateError(ctx, status.Error(codes.NotFound, "index not found"), index, encoding)
	require.ErrorAs(t, err, &indexMissing)
	var unsupported *UnsupportedDimensionError
	err = translateError(ctx, status.Error(codes.InvalidArgument, "unsupported dimension"), index, encoding)
	require.ErrorAs(t, err, &unsupported)
	var validation *ValidationError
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

	var validation *ValidationError
	_, err = wireEncoding(Encoding{Encoder: "fnv1a", Dimension: 0})
	require.ErrorAs(t, err, &validation)
	_, err = wireEncoding(Encoding{Encoder: "fnv1a", Dimension: -1})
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
