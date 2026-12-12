//go:build testcontainers_pg

package service

import (
	"testing"

	"github.com/go-faker/faker/v4"
	"github.com/jackc/pgx/v5/pgxpool"
	storage2 "github.com/meschbach/pgcqrs/internal/service/storage"
	"github.com/meschbach/pgcqrs/pkg/ipc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestAdmin(pool *pgxpool.Pool) *grpcAdmin {
	return &grpcAdmin{core: storage2.RepositoryWithPool(pool)}
}

func TestGrpcAdmin_DeleteDomain_Deleted(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "admin-delete-domain-" + faker.Word()
	streamA := "stream-a-" + faker.Word()
	streamB := "stream-b-" + faker.Word()
	kind := "kind-" + faker.Word()

	for i := 0; i < 2; i++ {
		insertEvent(ctx, t, pool, app, streamA, kind, map[string]int{"i": i})
	}
	insertEvent(ctx, t, pool, app, streamB, kind, map[string]int{"i": 2})

	admin := newTestAdmin(pool)
	resp, err := admin.DeleteDomain(ctx, &ipc.DeleteDomainRequest{Domain: app})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DELETED, resp.Status)
	assert.Equal(t, int64(2), resp.StreamsDeleted)
	assert.Equal(t, int64(3), resp.EventsDeleted)
}

func TestGrpcAdmin_DeleteDomain_DryRun(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "admin-dry-run-domain-" + faker.Word()
	stream := "stream-" + faker.Word()
	kind := "kind-" + faker.Word()

	for i := 0; i < 2; i++ {
		insertEvent(ctx, t, pool, app, stream, kind, map[string]int{"i": i})
	}

	admin := newTestAdmin(pool)
	resp, err := admin.DeleteDomain(ctx, &ipc.DeleteDomainRequest{Domain: app, DryRun: true})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DRY_RUN, resp.Status)
	assert.Equal(t, int64(1), resp.StreamsDeleted)
	assert.Equal(t, int64(2), resp.EventsDeleted)

	var streamCount int
	err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM events_stream WHERE app = $1`, app).Scan(&streamCount)
	require.NoError(t, err)
	assert.Equal(t, 1, streamCount, "dry-run must not delete streams")
}

func TestGrpcAdmin_DeleteDomain_NotFound(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	admin := newTestAdmin(pool)
	resp, err := admin.DeleteDomain(ctx, &ipc.DeleteDomainRequest{Domain: "missing-" + faker.Word()})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_NOT_FOUND, resp.Status)
	assert.Zero(t, resp.StreamsDeleted)
	assert.Zero(t, resp.EventsDeleted)
}

func TestGrpcAdmin_DeleteStream_Deleted(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "admin-delete-stream-" + faker.Word()
	target := "target-" + faker.Word()
	other := "other-" + faker.Word()
	kind := "kind-" + faker.Word()

	for i := 0; i < 2; i++ {
		insertEvent(ctx, t, pool, app, target, kind, map[string]int{"i": i})
	}
	insertEvent(ctx, t, pool, app, other, kind, map[string]int{"i": 2})

	admin := newTestAdmin(pool)
	resp, err := admin.DeleteStream(ctx, &ipc.DeleteStreamRequest{Domain: app, Stream: target})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DELETED, resp.Status)
	assert.Equal(t, int64(2), resp.EventsDeleted)
}

func TestGrpcAdmin_DeleteStream_DryRun(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "admin-dry-run-stream-" + faker.Word()
	stream := "stream-" + faker.Word()
	kind := "kind-" + faker.Word()

	for i := 0; i < 2; i++ {
		insertEvent(ctx, t, pool, app, stream, kind, map[string]int{"i": i})
	}

	admin := newTestAdmin(pool)
	resp, err := admin.DeleteStream(ctx, &ipc.DeleteStreamRequest{
		Domain: app,
		Stream: stream,
		DryRun: true,
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_DRY_RUN, resp.Status)
	assert.Equal(t, int64(2), resp.EventsDeleted)

	var streamCount int
	err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM events_stream WHERE app = $1 AND stream = $2`, app, stream).Scan(&streamCount)
	require.NoError(t, err)
	assert.Equal(t, 1, streamCount, "dry-run must not delete the stream")
}

func TestGrpcAdmin_DeleteStream_NotFound(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	admin := newTestAdmin(pool)
	resp, err := admin.DeleteStream(ctx, &ipc.DeleteStreamRequest{
		Domain: "missing-" + faker.Word(),
		Stream: "missing-" + faker.Word(),
	})
	require.NoError(t, err)
	require.Equal(t, ipc.DeleteStatus_NOT_FOUND, resp.Status)
	assert.Zero(t, resp.EventsDeleted)
}
