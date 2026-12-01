package semanticsearch

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

type fakeSemanticServer struct {
	semanticsearchpb.UnimplementedSemanticSearchStoreServer
	semanticsearchpb.UnimplementedSemanticSearchQueryServer

	mu             sync.Mutex
	position       int64
	applies        []*semanticsearchpb.ApplyMutationsRequest
	searches       []*semanticsearchpb.SearchRequest
	versions       []*semanticsearchpb.VersionRequest
	searchResponse *semanticsearchpb.SearchResponse
	searchErr      error
	versionErr     error
	applyErr       error
}

func (f *fakeSemanticServer) ApplyMutations(_ context.Context, request *semanticsearchpb.ApplyMutationsRequest) (*semanticsearchpb.ApplyMutationsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applies = append(f.applies, request)
	if f.applyErr != nil {
		return nil, f.applyErr
	}
	if request.GetEventId() > f.position {
		f.position = request.GetEventId()
	}
	return &semanticsearchpb.ApplyMutationsResponse{LastIndexedEventId: f.position}, nil
}

func (f *fakeSemanticServer) Search(_ context.Context, request *semanticsearchpb.SearchRequest) (*semanticsearchpb.SearchResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searches = append(f.searches, request)
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	return f.searchResponse, nil
}

func (f *fakeSemanticServer) Version(_ context.Context, request *semanticsearchpb.VersionRequest) (*semanticsearchpb.VersionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versions = append(f.versions, request)
	if f.versionErr != nil {
		return nil, f.versionErr
	}
	return &semanticsearchpb.VersionResponse{LastIndexedEventId: f.position}, nil
}

func (f *fakeSemanticServer) Position() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.position
}

func (f *fakeSemanticServer) ApplyRequests() []*semanticsearchpb.ApplyMutationsRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*semanticsearchpb.ApplyMutationsRequest(nil), f.applies...)
}

func (f *fakeSemanticServer) SearchRequests() []*semanticsearchpb.SearchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*semanticsearchpb.SearchRequest(nil), f.searches...)
}

func newFakeSemanticGRPC(t *testing.T, service *fakeSemanticServer) *grpc.ClientConn {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer()
	semanticsearchpb.RegisterSemanticSearchStoreServer(server, service)
	semanticsearchpb.RegisterSemanticSearchQueryServer(server, service)
	go func() {
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, grpc.ErrServerStopped) {
			assert.NoError(t, serveErr)
		}
	}()
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, conn.Close())
		server.Stop()
	})
	return conn
}

func awaitRemotePosition(t *testing.T, service *fakeSemanticServer, target int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		if service.Position() >= target {
			return
		}
		select {
		case <-ctx.Done():
			require.NoError(t, ctx.Err())
			t.Fatal("timed out waiting for remote semantic-search position")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestWithQueryGRPCSearchOptionsAndResponse(t *testing.T) {
	t.Parallel()
	service := &fakeSemanticServer{searchResponse: &semanticsearchpb.SearchResponse{
		Results: []*semanticsearchpb.SearchResult{{
			EventId:      7,
			Key:          "doc-7",
			Text:         "hello",
			MetadataJson: []byte(`{"tenant":"acme"}`),
			Score:        0.92,
		}},
		Encoding:           &semanticsearchpb.Encoding{Encoder: "fnv1a", Dimension: 3},
		LastIndexedEventId: 9,
		Status:             semanticsearchpb.SearchStatus_SEARCH_STATUS_STALE,
	}}
	conn := newFakeSemanticGRPC(t, service)
	transport := &featureTransport{Transport: v1.NewMemoryTransport(), conn: conn}
	lockClientConstruction(t)
	client, err := WithQuery(t.Context(), v1.NewSystem(transport), testIndex("grpc-query"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	results, err := client.Search(t.Context(), vector.Encoding{Encoder: "fnv1a", Dimension: 3}, []float32{1, 0, 0},
		TopK(2), MinScore(0.25), Predicates(map[string]any{"tenant": "acme"}), After(8), UntilIndexed(9, 30*time.Millisecond))
	require.NoError(t, err)
	require.Len(t, results.Results, 1)
	assert.Equal(t, int64(7), results.Results[0].EventID)
	assert.Equal(t, "doc-7", results.Results[0].Key)
	assert.Equal(t, map[string]any{"tenant": "acme"}, results.Results[0].Metadata)
	assert.InDelta(t, 0.92, results.Results[0].Score, 0.0001)
	assert.Equal(t, StatusStale, results.Status)
	assert.Equal(t, int64(9), results.LastIndexedEventID)
	assert.Equal(t, vector.Encoding{Encoder: "fnv1a", Dimension: 3}, results.Encoding)

	requests := service.SearchRequests()
	require.Len(t, requests, 1)
	request := requests[0]
	assert.Equal(t, int32(2), request.GetTopK())
	require.NotNil(t, request.MinScore)
	assert.InDelta(t, 0.25, request.GetMinScore(), 0.0001)
	assert.JSONEq(t, `{"tenant":"acme"}`, string(request.GetPredicatesJson()))
	assert.Equal(t, int64(9), request.GetUntilVersion())
	assert.Equal(t, int64(30), request.GetTimeoutMs())
	assert.Zero(t, request.GetAfterVersion())
	assert.Equal(t, "semanticsearch-shop.orders.grpc-query", vector.ConsumerNameParts(vector.Index{
		Domain: request.GetScope().GetDomain(), Stream: request.GetScope().GetStream(), Name: request.GetScope().GetIndex(),
	}))

	version, err := client.Version(t.Context())
	require.NoError(t, err)
	assert.Zero(t, version)
}

func TestWithQueryGRPCErrorTranslation(t *testing.T) {
	t.Parallel()
	service := &fakeSemanticServer{searchErr: status.Error(codes.NotFound, "encoding missing")}
	conn := newFakeSemanticGRPC(t, service)
	transport := &featureTransport{Transport: v1.NewMemoryTransport(), conn: conn}
	lockClientConstruction(t)
	client, err := WithQuery(t.Context(), v1.NewSystem(transport), testIndex("grpc-errors"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	_, err = client.Search(t.Context(), vector.Encoding{Encoder: "fnv1a", Dimension: 3}, []float32{1, 0, 0})
	var missing *vector.EncodingNotFoundError
	require.ErrorAs(t, err, &missing)
}

func TestWithQueryMemorySearchStatusOptions(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("memory-query")
	store := vector.NewMemoryStore()
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}
	require.NoError(t, store.Apply(t.Context(), index, 1, &vector.Mutations{Upserts: []vector.Upsert{
		{Key: "match", Encoding: encoding, Vector: []float32{1, 0, 0}, Metadata: map[string]any{"tenant": "acme"}},
		{Key: "other", Encoding: encoding, Vector: []float32{0, 1, 0}, Metadata: map[string]any{"tenant": "other"}},
	}}))

	client, err := WithQuery(t.Context(), sys, index, WithMemory(store))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	results, err := client.Search(t.Context(), encoding, []float32{1, 0, 0}, TopK(1), MinScore(0.5),
		Predicates(map[string]any{"tenant": "acme"}), After(2))
	require.NoError(t, err)
	require.Len(t, results.Results, 1)
	assert.Equal(t, "match", results.Results[0].Key)
	assert.Equal(t, StatusStale, results.Status)
	assert.Equal(t, int64(1), results.LastIndexedEventID)

	results, err = client.Search(t.Context(), encoding, []float32{1, 0, 0}, UntilIndexed(1, 0))
	require.NoError(t, err)
	assert.Equal(t, StatusOK, results.Status)

	results, err = client.Search(t.Context(), encoding, []float32{1, 0, 0}, UntilIndexed(2, 10*time.Millisecond))
	require.NoError(t, err)
	assert.Equal(t, StatusTimeout, results.Status)

	version, err := client.Version(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(1), version)
}

func TestWithQueryMemoryWaitsForFirstWrite(t *testing.T) {
	t.Parallel()
	lockClientConstruction(t)
	sys := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, sys.Close()) })
	index := testIndex("memory-first-write")
	store := vector.NewMemoryStore()
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}
	client, err := WithQuery(t.Context(), sys, index, WithMemory(store))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	ctx, done := context.WithTimeout(t.Context(), 3*time.Second)
	defer done()
	written := make(chan error, 1)
	go func() {
		select {
		case <-time.After(20 * time.Millisecond):
			written <- store.Apply(ctx, index, 7, &vector.Mutations{Upserts: []vector.Upsert{
				{Key: "first", Encoding: encoding, Vector: []float32{1, 0, 0}},
			}})
		case <-ctx.Done():
			written <- ctx.Err()
		}
	}()

	results, err := client.Search(ctx, encoding, []float32{1, 0, 0}, UntilIndexed(7, 2*time.Second))
	require.NoError(t, err)
	assert.Equal(t, StatusOK, results.Status)
	assert.Equal(t, int64(7), results.LastIndexedEventID)
	require.Len(t, results.Results, 1)
	require.NoError(t, <-written)
}

func TestWithQuerySearchValidation(t *testing.T) {
	t.Parallel()
	client := &queryClient{index: testIndex("validation"), backend: &memoryBackend{store: vector.NewMemoryStore()}}
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}

	var validation *vector.ValidationError
	_, err := client.Search(t.Context(), encoding, []float32{1, 0, 0}, TopK(-1))
	require.ErrorAs(t, err, &validation)
	_, err = client.Search(t.Context(), encoding, []float32{1, 0, 0}, UntilIndexed(1, -time.Second))
	require.ErrorAs(t, err, &validation)
}
