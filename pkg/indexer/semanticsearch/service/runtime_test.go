package service_test

import (
	"context"
	"net"
	"testing"
	"time"

	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const (
	storeService = "semanticsearch.v1.SemanticSearchStore"
	queryService = "semanticsearch.v1.SemanticSearchQuery"
)

func TestNewRuntimeRequiresStoreURL(t *testing.T) {
	t.Parallel()

	r, err := service.NewRuntime(t.Context(), service.RuntimeConfig{})
	require.Error(t, err)
	assert.Nil(t, r)
}

func TestMemoryRuntimeWithoutURLRegistersBothServices(t *testing.T) {
	t.Parallel()

	r, err := service.NewRuntime(t.Context(), service.RuntimeConfig{Memory: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Close()) })
	require.NotNil(t, r.Store())
	require.NotNil(t, r.Notifiers())

	server := grpc.NewServer()
	r.Register(server)
	services := server.GetServiceInfo()
	assert.Contains(t, services, storeService)
	assert.Contains(t, services, queryService)
}

func TestServeStartsAndStopsWithContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	r, err := service.NewRuntime(ctx, service.RuntimeConfig{Memory: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Close()) })

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	served := make(chan error, 1)
	go func() { served <- r.Serve(listener) }()

	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })

	requestCtx, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	response, err := semanticsearchgrpc.NewSemanticSearchQueryClient(conn).Version(requestCtx, &semanticsearchgrpc.VersionRequest{
		Scope: &semanticsearchgrpc.IndexScope{Domain: "domain", Stream: "stream", Index: "index"},
	})
	require.NoError(t, err)
	assert.Zero(t, response.GetLastIndexedEventId())

	cancel()
	select {
	case err := <-served:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("runtime did not stop after context cancellation")
	}
}
