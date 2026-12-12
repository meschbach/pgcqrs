package systest

import (
	"testing"
	"time"

	"github.com/go-faker/faker/v4"
	"github.com/meschbach/pgcqrs/pkg/ipc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// hasStream checks if a stream exists in the list of domain/stream pairs.
func hasStream(streams []v1.DomainStreamPair, domain, stream string) bool {
	for _, s := range streams {
		if s.Domain == domain && s.Stream == stream {
			return true
		}
	}
	return false
}

// TestGRPCAdminDeleteDomain tests domain deletion via gRPC
func TestGRPCAdminDeleteDomain(t *testing.T) {
	t.Parallel()
	skipUnlessGRPC(t)

	harness := setupHarnessT(t)
	ctx := harness.ctx

	// Create a separate domain/stream for deletion testing
	mem, ok := harness.transport.(*v1.GrpcAdapter)
	require.True(t, ok)

	// Submit some events to the stream first
	for i := 0; i < 3; i++ {
		_, err := mem.Submit(ctx, harness.appName, harness.streamName, "test-kind", map[string]string{"v": faker.Word()}, nil)
		require.NoError(t, err)
	}

	// Create admin client
	conn, err := grpc.NewClient(harness.serviceURL, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })

	adminClient := ipc.NewAdminClient(conn)

	// Test dry-run
	resp, err := adminClient.DeleteDomain(ctx, &ipc.DeleteDomainRequest{
		Domain: harness.appName,
		DryRun: true,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DRY_RUN, resp.Status)
	require.Positive(t, resp.StreamsDeleted)
	require.Positive(t, resp.EventsDeleted)

	// Verify data still exists after dry-run
	streams, err := harness.system.ListStreams(ctx)
	require.NoError(t, err)
	assert.True(t, hasStream(streams, harness.appName, harness.streamName))

	// Test actual deletion
	resp, err = adminClient.DeleteDomain(ctx, &ipc.DeleteDomainRequest{
		Domain: harness.appName,
		DryRun: false,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DELETED, resp.Status)
	require.Positive(t, resp.StreamsDeleted)
	require.Positive(t, resp.EventsDeleted)

	// Verify domain is deleted
	streams, err = harness.system.ListStreams(ctx)
	require.NoError(t, err)
	assert.False(t, hasStream(streams, harness.appName, harness.streamName))

	// Test deletion of non-existent domain
	resp, err = adminClient.DeleteDomain(ctx, &ipc.DeleteDomainRequest{
		Domain: "non-existent-domain-" + faker.Word(),
		DryRun: false,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_NOT_FOUND, resp.Status)
	require.Equal(t, int64(0), resp.StreamsDeleted)
	require.Equal(t, int64(0), resp.EventsDeleted)
}

// TestGRPCAdminDeleteStream tests stream deletion via gRPC
func TestGRPCAdminDeleteStream(t *testing.T) {
	t.Parallel()
	skipUnlessGRPC(t)

	harness := setupHarnessT(t)
	ctx := harness.ctx

	mem, ok := harness.transport.(*v1.GrpcAdapter)
	require.True(t, ok)

	// Submit some events to the stream first
	for i := 0; i < 3; i++ {
		_, err := mem.Submit(ctx, harness.appName, harness.streamName, "test-kind", map[string]string{"v": faker.Word()}, nil)
		require.NoError(t, err)
	}

	// Create admin client
	conn, err := grpc.NewClient(harness.serviceURL, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })

	adminClient := ipc.NewAdminClient(conn)

	// Test dry-run
	resp, err := adminClient.DeleteStream(ctx, &ipc.DeleteStreamRequest{
		Domain: harness.appName,
		Stream: harness.streamName,
		DryRun: true,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DRY_RUN, resp.Status)
	require.Positive(t, resp.EventsDeleted)

	// Verify stream still exists after dry-run
	streams, err := harness.system.ListStreams(ctx)
	require.NoError(t, err)
	assert.True(t, hasStream(streams, harness.appName, harness.streamName))

	// Test actual deletion
	resp, err = adminClient.DeleteStream(ctx, &ipc.DeleteStreamRequest{
		Domain: harness.appName,
		Stream: harness.streamName,
		DryRun: false,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DELETED, resp.Status)
	require.Positive(t, resp.EventsDeleted)

	// Verify stream is deleted
	streams, err = harness.system.ListStreams(ctx)
	require.NoError(t, err)
	assert.False(t, hasStream(streams, harness.appName, harness.streamName))

	// Test deletion of non-existent stream
	resp, err = adminClient.DeleteStream(ctx, &ipc.DeleteStreamRequest{
		Domain: harness.appName,
		Stream: "non-existent-stream-" + faker.Word(),
		DryRun: false,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_NOT_FOUND, resp.Status)
	require.Equal(t, int64(0), resp.EventsDeleted)
}

// TestGRPCAdminDeleteStreamWithConsumerLocks tests that stream deletion cleans up consumer locks
func TestGRPCAdminDeleteStreamWithConsumerLocks(t *testing.T) {
	t.Parallel()
	skipUnlessGRPC(t)

	harness := setupHarnessT(t)
	ctx := harness.ctx

	mem, ok := harness.transport.(*v1.GrpcAdapter)
	require.True(t, ok)

	locks := harness.requireLocks(t)

	// Acquire a lock
	consumer := faker.Word()
	holder := faker.Word()
	_, err := locks.TryAcquire(ctx, harness.appName, harness.streamName, consumer, holder, 30*time.Second)
	require.NoError(t, err)

	// Submit some events
	for i := 0; i < 2; i++ {
		_, err := mem.Submit(ctx, harness.appName, harness.streamName, "test-kind", map[string]string{"v": faker.Word()}, nil)
		require.NoError(t, err)
	}

	// Create admin client
	conn, err := grpc.NewClient(harness.serviceURL, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })

	adminClient := ipc.NewAdminClient(conn)

	// Delete the stream (should cascade delete consumer locks)
	resp, err := adminClient.DeleteStream(ctx, &ipc.DeleteStreamRequest{
		Domain: harness.appName,
		Stream: harness.streamName,
		DryRun: false,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DELETED, resp.Status)

	// Verify consumer lock is deleted
	lockList, err := locks.ListLocks(ctx, harness.appName, harness.streamName)
	require.NoError(t, err)
	assert.Empty(t, lockList)
}

// TestGRPCAdminDeleteDomainWithMultipleStreams tests domain deletion with multiple streams
func TestGRPCAdminDeleteDomainWithMultipleStreams(t *testing.T) {
	t.Parallel()
	skipUnlessGRPC(t)

	harness := setupHarnessT(t)
	ctx := harness.ctx

	mem, ok := harness.transport.(*v1.GrpcAdapter)
	require.True(t, ok)

	// Create additional streams
	stream2 := "stream-2-" + faker.Word()
	stream3 := "stream-3-" + faker.Word()

	err := mem.EnsureStream(ctx, harness.appName, stream2)
	require.NoError(t, err)
	err = mem.EnsureStream(ctx, harness.appName, stream3)
	require.NoError(t, err)

	for i := 0; i < 2; i++ {
		_, err := mem.Submit(ctx, harness.appName, stream2, "test-kind", map[string]string{"v": faker.Word()}, nil)
		require.NoError(t, err)
	}
	for i := 0; i < 1; i++ {
		_, err := mem.Submit(ctx, harness.appName, stream3, "test-kind", map[string]string{"v": faker.Word()}, nil)
		require.NoError(t, err)
	}

	// Create admin client
	conn, err := grpc.NewClient(harness.serviceURL, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })

	adminClient := ipc.NewAdminClient(conn)

	// Test dry-run
	resp, err := adminClient.DeleteDomain(ctx, &ipc.DeleteDomainRequest{
		Domain: harness.appName,
		DryRun: true,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DRY_RUN, resp.Status)
	require.Equal(t, int64(3), resp.StreamsDeleted) // harness.streamName, stream2, stream3
	require.Positive(t, resp.EventsDeleted)

	// Test actual deletion
	resp, err = adminClient.DeleteDomain(ctx, &ipc.DeleteDomainRequest{
		Domain: harness.appName,
		DryRun: false,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DELETED, resp.Status)
	require.Equal(t, int64(3), resp.StreamsDeleted)
	require.Positive(t, resp.EventsDeleted)

	// Verify domain is deleted
	streams, err := harness.system.ListStreams(ctx)
	require.NoError(t, err)
	// Check that no streams from this domain exist
	for _, s := range streams {
		assert.NotEqual(t, harness.appName, s.Domain, "domain %s should be deleted", harness.appName)
	}
}
