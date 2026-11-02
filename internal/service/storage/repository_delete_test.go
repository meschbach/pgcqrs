//go:build testcontainers_pg

package storage

import (
	"context"
	"testing"

	"github.com/go-faker/faker/v4"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedProjectionWithEntries creates a projection for the given stream and
// populates one row in each projection entry table. It returns the projection
// name row id so callers can assert the rows were removed.
func seedProjectionWithEntries(ctx context.Context, t *testing.T, pool *pgxpool.Pool, streamID int64, projectionName string) int64 {
	t.Helper()

	kind := "kind_" + faker.Word()

	var kindID int64
	err := pool.QueryRow(ctx, `
		INSERT INTO view_projection_kinds (kind) VALUES ($1)
		ON CONFLICT (kind) DO UPDATE SET kind = EXCLUDED.kind
		RETURNING id`, kind).Scan(&kindID)
	require.NoError(t, err)

	var projectionID int64
	err = pool.QueryRow(ctx, `
		INSERT INTO view_projection_names (stream_id, name) VALUES ($1, $2)
		RETURNING id`, streamID, projectionName).Scan(&projectionID)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO view_projection_entries_single (projection_id, kind_id, key, value, version)
		VALUES ($1, $2, $3, $4, $5)`,
		projectionID, kindID, "single-key", `{"n": 1}`, 1)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO view_projection_entries_composite (projection_id, kind_id, key1, key2, value, version)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		projectionID, kindID, "key-one", "key-two", `{"n": 2}`, 1)
	require.NoError(t, err)

	return projectionID
}

func countRowsByProjection(ctx context.Context, t *testing.T, pool *pgxpool.Pool, table string, projectionID int64) int {
	t.Helper()

	var count int
	// table is a compile-time constant from the caller, not user input.
	err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM "+table+" WHERE projection_id = $1", projectionID).Scan(&count)
	require.NoError(t, err)
	return count
}

func TestRepositoryDeleteStream_CascadesProjectionEntries(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "delete-cascade-" + faker.Word()
	stream := "stream-" + faker.Word()

	createTestStream(ctx, t, pool, app, stream)

	var streamID int64
	err := pool.QueryRow(ctx,
		`SELECT id FROM events_stream WHERE app = $1 AND stream = $2`, app, stream).Scan(&streamID)
	require.NoError(t, err)

	projectionID := seedProjectionWithEntries(ctx, t, pool, streamID, "proj-"+faker.Word())

	repo := RepositoryWithPool(pool)
	result, err := repo.DeleteStream(ctx, app, stream, DeleteOptions{})
	require.NoError(t, err)
	require.Equal(t, DeleteStatusDeleted, result.Status)

	var streamCount int
	err = pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM events_stream WHERE app = $1 AND stream = $2`, app, stream).Scan(&streamCount)
	require.NoError(t, err)
	assert.Zero(t, streamCount, "stream should be deleted")

	var projectionCount int
	err = pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM view_projection_names WHERE id = $1`, projectionID).Scan(&projectionCount)
	require.NoError(t, err)
	assert.Zero(t, projectionCount, "projection name should be cascade deleted")

	assert.Zero(t, countRowsByProjection(ctx, t, pool, "view_projection_entries_single", projectionID),
		"single-key projection entries should be cascade deleted")
	assert.Zero(t, countRowsByProjection(ctx, t, pool, "view_projection_entries_composite", projectionID),
		"composite-key projection entries should be cascade deleted")
}

func TestRepositoryDeleteDomain_CascadesProjectionEntries(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "delete-cascade-" + faker.Word()
	stream := "stream-" + faker.Word()

	createTestStream(ctx, t, pool, app, stream)

	var streamID int64
	err := pool.QueryRow(ctx,
		`SELECT id FROM events_stream WHERE app = $1 AND stream = $2`, app, stream).Scan(&streamID)
	require.NoError(t, err)

	projectionID := seedProjectionWithEntries(ctx, t, pool, streamID, "proj-"+faker.Word())

	repo := RepositoryWithPool(pool)
	result, err := repo.DeleteDomain(ctx, app, DeleteOptions{})
	require.NoError(t, err)
	require.Equal(t, DeleteStatusDeleted, result.Status)

	var streamCount int
	err = pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM events_stream WHERE app = $1`, app).Scan(&streamCount)
	require.NoError(t, err)
	assert.Zero(t, streamCount, "domain streams should be deleted")

	var projectionCount int
	err = pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM view_projection_names WHERE id = $1`, projectionID).Scan(&projectionCount)
	require.NoError(t, err)
	assert.Zero(t, projectionCount, "projection name should be cascade deleted")

	assert.Zero(t, countRowsByProjection(ctx, t, pool, "view_projection_entries_single", projectionID),
		"single-key projection entries should be cascade deleted")
	assert.Zero(t, countRowsByProjection(ctx, t, pool, "view_projection_entries_composite", projectionID),
		"composite-key projection entries should be cascade deleted")
}

func countEventsInStream(ctx context.Context, t *testing.T, pool *pgxpool.Pool, app, stream string) int {
	t.Helper()

	var count int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM events e
		JOIN events_stream s ON s.id = e.stream_id
		WHERE s.app = $1 AND s.stream = $2`, app, stream).Scan(&count)
	require.NoError(t, err)
	return count
}

func TestRepositoryDeleteDomain_Success(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "delete-domain-" + faker.Word()
	streamA := "stream-a-" + faker.Word()
	streamB := "stream-b-" + faker.Word()
	kind := "kind-" + faker.Word()

	for i := 0; i < 2; i++ {
		insertEvent(ctx, t, pool, app, streamA, kind, map[string]int{"i": i})
	}
	insertEvent(ctx, t, pool, app, streamB, kind, map[string]int{"i": 2})

	repo := RepositoryWithPool(pool)
	result, err := repo.DeleteDomain(ctx, app, DeleteOptions{})
	require.NoError(t, err)
	require.Equal(t, DeleteStatusDeleted, result.Status)
	assert.Equal(t, int64(2), result.StreamsDeleted)
	assert.Equal(t, int64(3), result.EventsDeleted)

	var streamCount int
	err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM events_stream WHERE app = $1`, app).Scan(&streamCount)
	require.NoError(t, err)
	assert.Zero(t, streamCount, "all domain streams should be deleted")
}

func TestRepositoryDeleteDomain_NotFound(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	repo := RepositoryWithPool(pool)
	result, err := repo.DeleteDomain(ctx, "missing-"+faker.Word(), DeleteOptions{})
	require.NoError(t, err)
	require.Equal(t, DeleteStatusNotFound, result.Status)
	assert.Zero(t, result.StreamsDeleted)
	assert.Zero(t, result.EventsDeleted)
}

func TestRepositoryDeleteDomain_DryRun(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "dry-run-domain-" + faker.Word()
	stream := "stream-" + faker.Word()
	kind := "kind-" + faker.Word()

	for i := 0; i < 2; i++ {
		insertEvent(ctx, t, pool, app, stream, kind, map[string]int{"i": i})
	}

	repo := RepositoryWithPool(pool)
	result, err := repo.DeleteDomain(ctx, app, DeleteOptions{DryRun: true})
	require.NoError(t, err)
	require.Equal(t, DeleteStatusDryRun, result.Status)
	assert.Equal(t, int64(1), result.StreamsDeleted)
	assert.Equal(t, int64(2), result.EventsDeleted)

	var streamCount int
	err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM events_stream WHERE app = $1`, app).Scan(&streamCount)
	require.NoError(t, err)
	assert.Equal(t, 1, streamCount, "dry-run must not delete streams")
	assert.Equal(t, 2, countEventsInStream(ctx, t, pool, app, stream), "dry-run must not delete events")
}

func TestRepositoryDeleteStream_Success(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "delete-stream-" + faker.Word()
	target := "target-" + faker.Word()
	other := "other-" + faker.Word()
	kind := "kind-" + faker.Word()

	for i := 0; i < 2; i++ {
		insertEvent(ctx, t, pool, app, target, kind, map[string]int{"i": i})
	}
	insertEvent(ctx, t, pool, app, other, kind, map[string]int{"i": 2})

	repo := RepositoryWithPool(pool)
	result, err := repo.DeleteStream(ctx, app, target, DeleteOptions{})
	require.NoError(t, err)
	require.Equal(t, DeleteStatusDeleted, result.Status)
	assert.Equal(t, int64(1), result.StreamsDeleted)
	assert.Equal(t, int64(2), result.EventsDeleted)
	assert.Zero(t, countEventsInStream(ctx, t, pool, app, target), "target stream events should be deleted")
	assert.Equal(t, 1, countEventsInStream(ctx, t, pool, app, other), "unrelated stream must be untouched")
}

func TestRepositoryDeleteStream_NotFound(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	repo := RepositoryWithPool(pool)
	result, err := repo.DeleteStream(ctx, "missing-"+faker.Word(), "missing-"+faker.Word(), DeleteOptions{})
	require.NoError(t, err)
	require.Equal(t, DeleteStatusNotFound, result.Status)
	assert.Zero(t, result.StreamsDeleted)
	assert.Zero(t, result.EventsDeleted)
}

func TestRepositoryDeleteStream_DryRun(t *testing.T) {
	t.Parallel()
	pool := testPool(t)
	ctx := t.Context()

	app := "dry-run-stream-" + faker.Word()
	stream := "stream-" + faker.Word()
	kind := "kind-" + faker.Word()

	for i := 0; i < 2; i++ {
		insertEvent(ctx, t, pool, app, stream, kind, map[string]int{"i": i})
	}

	repo := RepositoryWithPool(pool)
	result, err := repo.DeleteStream(ctx, app, stream, DeleteOptions{DryRun: true})
	require.NoError(t, err)
	require.Equal(t, DeleteStatusDryRun, result.Status)
	assert.Equal(t, int64(1), result.StreamsDeleted)
	assert.Equal(t, int64(2), result.EventsDeleted)
	assert.Equal(t, 2, countEventsInStream(ctx, t, pool, app, stream), "dry-run must not delete events")
}
