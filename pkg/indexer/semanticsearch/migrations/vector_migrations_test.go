//go:build testcontainers_pg

package migrations_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/meschbach/pgcqrs/internal/migrator"
)

// TestVectorMigrationsRoundTrip guards the vector schema contract that a single
// rollback followed by an apply is reversible. Version 6 is a no-op marker and
// must not drop objects owned by version 5.
func TestVectorMigrationsRoundTrip(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	pg, err := postgres.Run(ctx,
		"tensorchord/vchord-postgres:pg18-v1.1.1",
		postgres.WithDatabase("vector_migrations"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword("postgres"),
		// The image preloads vchord/vector by default; the postgres module
		// overrides CMD, so restate the preload that migration 000001 needs.
		testcontainers.WithCmd("postgres", "-c", "shared_preload_libraries=vchord,vector"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	require.NoError(t, err, "start VectorChord container")
	t.Cleanup(func() {
		terminateCtx, terminateCancel := context.WithTimeout(context.Background(), 15*time.Second) //nolint:forbidigo // cleanup has no parent context
		defer terminateCancel()
		require.NoError(t, pg.Terminate(terminateCtx))
	})

	connStr, err := pg.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	pool, err := pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	// The migrator prepends its own scheme, matching the operator DSNs.
	dsn := strings.TrimPrefix(connStr, "postgres://")

	require.NoError(t, migrator.MigrateVector(ctx, dsn))
	assertVersion(ctx, t, pool, 6)
	assertPositions(ctx, t, pool, true)

	// Regression: rolling back version 6 must not drop positions owned by 5.
	require.NoError(t, migrator.MigrateVectorDown(ctx, dsn))
	assertVersion(ctx, t, pool, 5)
	assertPositions(ctx, t, pool, true)

	// Re-applying returns to 6 with positions intact.
	require.NoError(t, migrator.MigrateVector(ctx, dsn))
	assertVersion(ctx, t, pool, 6)
	assertPositions(ctx, t, pool, true)

	// The documented full unwind still removes the schema, and up recreates it.
	for version := 6; version >= 1; version-- {
		require.NoError(t, migrator.MigrateVectorDown(ctx, dsn))
		assertVersion(ctx, t, pool, version-1)
	}
	assertPositions(ctx, t, pool, false)

	require.NoError(t, migrator.MigrateVector(ctx, dsn))
	assertVersion(ctx, t, pool, 6)
	assertPositions(ctx, t, pool, true)
}

func assertVersion(ctx context.Context, t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	var got int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT coalesce(max(version), 0) FROM schema_migrations`).Scan(&got))
	assert.Equal(t, want, got)
}

func assertPositions(ctx context.Context, t *testing.T, pool *pgxpool.Pool, want bool) {
	t.Helper()
	var exists bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT to_regclass('public.positions') IS NOT NULL`).Scan(&exists))
	assert.Equal(t, want, exists)
}
