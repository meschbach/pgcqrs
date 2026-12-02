package semanticsearch

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

var clientTestLock sync.Mutex

func lockClientConstruction(t *testing.T) {
	t.Helper()
	clientTestLock.Lock()
	t.Cleanup(func() { clientTestLock.Unlock() })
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
	cfg := &v1.Config{
		TransportType:            v1.TransportTypeHTTP,
		ServiceURL:               "http://127.0.0.1:1",
		SemanticSearchServiceURL: "127.0.0.1:1",
	}
	sys, err := cfg.SystemFromConfig()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sys.Close()) })

	client, err := WithQuery(t.Context(), sys, testIndex("override"))
	require.NoError(t, err)
	query, ok := client.(*queryClient)
	require.True(t, ok)
	require.IsType(t, &grpcBackend{}, query.backend)
	require.NoError(t, client.Close())
}

func TestWithQueryDefaultGRPCIsNotOwned(t *testing.T) {
	t.Parallel()
	conn, err := grpc.NewClient("127.0.0.1:1", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	transport := &featureTransport{Transport: v1.NewMemoryTransport(), conn: conn}
	lockClientConstruction(t)

	sys := v1.NewSystem(transport)
	client, err := WithQuery(t.Context(), sys, testIndex("feature-grpc"))
	require.NoError(t, err)
	query, ok := client.(*queryClient)
	require.True(t, ok)
	require.IsType(t, &grpcBackend{}, query.backend)
	require.NoError(t, client.Close())
}

func TestWithQueryMemoryAutoConfiguresStore(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("memory-auto")

	client, err := WithQuery(t.Context(), sys, index)
	require.NoError(t, err)
	query, ok := client.(*queryClient)
	require.True(t, ok)
	require.IsType(t, &memoryBackend{}, query.backend)
	require.NoError(t, client.Close())
}

func TestWithQueryMemoryClientsShareSystemStore(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("memory-shared")

	vec := make([]float32, 384)
	vec[0] = 1
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 384}

	worker, err := WithWorker(t.Context(), sys, index, OnRawKind("watched",
		func(context.Context, v1.Envelope, json.RawMessage) (*vector.Mutations, error) { return nil, nil }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })
	require.NoError(t, worker.Apply(t.Context(), 1, &vector.Mutations{
		Upserts: []vector.Upsert{{Key: "a", Encoding: encoding, Vector: vec}},
	}))

	query, err := WithQuery(t.Context(), sys, index)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, query.Close()) })
	results, err := query.Search(t.Context(), encoding, vec)
	require.NoError(t, err)
	require.Len(t, results.Results, 1)
}

func TestWithQueryExplicitMemoryIgnoresMissingTransportFeature(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	sys := &v1.System{Transport: noFeatureTransport{}}

	client, err := WithQuery(t.Context(), sys, testIndex("explicit-memory"), WithMemory(vector.NewMemoryStore()))
	require.NoError(t, err)
	query, ok := client.(*queryClient)
	require.True(t, ok)
	assert.IsType(t, &memoryBackend{}, query.backend)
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
