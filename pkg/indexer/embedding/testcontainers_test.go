//go:build testcontainers_pg

package embedding

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/meschbach/pgcqrs/internal/migrator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

// vchordImage is the pinned VectorChord PostgreSQL image: migration 000001
// creates the vchord extension, which stock postgres images lack, so both the
// local-dev stack and these tests run the same image (decided 2026-11-21).
const vchordImage = "tensorchord/vchord-postgres:pg18-v1.1.1"

var sharedStorePool *pgxpool.Pool

// TestMain starts one VectorChord PostgreSQL, applies the vector migrations
// through the public MigrateVectorDB — verifying the golang-migrate pgx driver
// works against VectorChord PostgreSQL — and hands a pool to the behavior
// tests. The migration lifecycle test manages its own container.
func TestMain(m *testing.M) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second) //nolint:forbidigo // TestMain has no parent context
	pool, cleanup, err := startVectorPostgres(ctx)
	if err != nil {
		cancel()
		fmt.Fprintf(os.Stderr, "failed to start testcontainers VectorChord postgres: %s\n", err)
		os.Exit(1)
	}
	sharedStorePool = pool

	code := m.Run()
	cancel()
	cleanup()
	os.Exit(code)
}

// startVectorPostgres starts the pinned vchord image and applies the vector
// schema via MigrateVectorDB.
func startVectorPostgres(ctx context.Context) (*pgxpool.Pool, func(), error) {
	pool, container, err := startVchordContainer(ctx)
	if err != nil {
		return nil, nil, err
	}

	// 3.11: the golang-migrate pgx driver against VectorChord PostgreSQL —
	// migration 000001 requires the image's extensions.
	if err := MigrateVectorDB(ctx, container.dbURL); err != nil {
		pool.Close()
		_ = container.terminate()
		return nil, nil, fmt.Errorf("applying vector migrations: %w", err)
	}

	cleanup := func() {
		pool.Close()
		_ = container.terminate()
	}
	return pool, cleanup, nil
}

type vchordContainer struct {
	// dbURL is the bare-DSN form (no scheme) the shared migration runner
	// expects: it prepends the pgx:// scheme itself, matching the primary
	// migrator's env/flag URL convention.
	dbURL string
	// poolURL is the scheme-qualified URL form pgxpool parses natively.
	poolURL string

	terminate func() error
}

func startVchordContainer(ctx context.Context) (*pgxpool.Pool, *vchordContainer, error) {
	pg, err := postgres.Run(ctx,
		vchordImage,
		postgres.WithDatabase("testdb"),
		postgres.WithUsername("testuser"),
		postgres.WithPassword("testpass"),
		// The image's default command preloads the vchord and vector
		// libraries — required by migration 000001 — and the postgres module
		// overrides that default, so it is restored here.
		testcontainers.WithCmd("postgres", "-c", "shared_preload_libraries=vchord,vector"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("starting vchord container: %w", err)
	}

	poolURL, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		_ = pg.Terminate(ctx)
		return nil, nil, fmt.Errorf("connection string: %w", err)
	}

	pool, err := pgxpool.New(ctx, poolURL)
	if err != nil {
		_ = pg.Terminate(ctx)
		return nil, nil, fmt.Errorf("connecting to pool: %w", err)
	}

	container := &vchordContainer{
		dbURL:   strings.TrimPrefix(poolURL, "postgres://"),
		poolURL: poolURL,
		terminate: func() error {
			terminateCtx, terminateCancel := context.WithTimeout(context.Background(), 10*time.Second) //nolint:forbidigo // terminate has no parent context
			defer terminateCancel()
			return pg.Terminate(terminateCtx)
		},
	}
	return pool, container, nil
}

// storePool returns the shared pool or skips when unavailable.
func storePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if sharedStorePool == nil {
		t.Skip("testcontainers VectorChord postgres not available")
	}
	return sharedStorePool
}

// uniqueIndex gives each test its own {domain, stream, index} partition so
// parallel tests never share rows in the normalized schema.
func uniqueIndex(t *testing.T) Index {
	t.Helper()
	return Index{
		Domain: "tc-" + t.Name(),
		Stream: "s",
		Name:   "i",
	}
}

func TestPostgresStoreAutoRegistration(t *testing.T) {
	t.Parallel()
	pool := storePool(t)
	ctx := t.Context()
	index := uniqueIndex(t)
	store := NewPostgresStore(pool)

	// First action-bearing write registers the index, the encoder, and the join.
	require.NoError(t, store.ApplyEvent(ctx, index, 10, []EmbedAction{
		AppendEmbedding{Encoder: "bge-small", Identity: "a", Vector: make384(1), Text: "first"},
	}))

	var indexID, encoderID int64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT id FROM indexes WHERE domain = $1 AND stream = $2 AND name = $3`,
		index.Domain, index.Stream, index.Name).Scan(&indexID))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT id FROM encoders WHERE name = $1`, "bge-small").Scan(&encoderID))

	var joinCount int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM index_encoders WHERE index_id = $1 AND encoder_id = $2`,
		indexID, encoderID).Scan(&joinCount))
	assert.Equal(t, 1, joinCount, "first use creates the join row")

	// Subsequent events do not re-register: the same ids resolve and no
	// duplicate rows appear.
	require.NoError(t, store.ApplyEvent(ctx, index, 11, []EmbedAction{
		AppendEmbedding{Encoder: "bge-small", Identity: "b", Vector: make384(1), Text: "second"},
	}))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM index_encoders WHERE index_id = $1`, indexID).Scan(&joinCount))
	assert.Equal(t, 1, joinCount, "subsequent use does not re-register")

	// A second encoder adds exactly one new join row.
	require.NoError(t, store.ApplyEvent(ctx, index, 12, []EmbedAction{
		AppendEmbedding{Encoder: "minilm", Identity: "a", Vector: make384(1), Text: "third"},
	}))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM index_encoders WHERE index_id = $1`, indexID).Scan(&joinCount))
	assert.Equal(t, 2, joinCount, "a second encoder registers one new join row")

	// And the encoders table carries both names.
	var encoders int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM encoders WHERE name IN ('bge-small', 'minilm')`).Scan(&encoders))
	assert.Equal(t, 2, encoders)
}

// indexEncoderIDFor resolves the index/encoder join id for direct SQL
// assertions, scoped to the test's partition.
func indexEncoderIDFor(t *testing.T, pool *pgxpool.Pool, index Index, encoder string) int64 {
	t.Helper()
	var id int64
	require.NoError(t, pool.QueryRow(t.Context(),
		`SELECT ie.id FROM index_encoders ie
		 JOIN indexes i ON i.id = ie.index_id
		 JOIN encoders e ON e.id = ie.encoder_id
		 WHERE i.domain = $1 AND i.stream = $2 AND i.name = $3 AND e.name = $4`,
		index.Domain, index.Stream, index.Name, encoder).Scan(&id))
	return id
}

func TestPostgresStoreSingleCurrentEmbedding(t *testing.T) {
	t.Parallel()
	pool := storePool(t)
	ctx := t.Context()
	index := uniqueIndex(t)
	store := NewPostgresStore(pool)

	// Latest write wins: a second append for the same (encoder, identity)
	// overwrites atomically, leaving one document whose event_id advanced.
	require.NoError(t, store.ApplyEvent(ctx, index, 100, []EmbedAction{
		AppendEmbedding{Encoder: "bge-small", Identity: "inc-42", Vector: make384(1), Text: "first"},
	}))
	require.NoError(t, store.ApplyEvent(ctx, index, 200, []EmbedAction{
		AppendEmbedding{Encoder: "bge-small", Identity: "inc-42", Vector: make384(0.5), Text: "second"},
	}))

	var docs, vectors, eventID int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*), max(event_id) FROM embedded_documents_384
		 WHERE index_encoder_id = (SELECT ie.id FROM index_encoders ie JOIN indexes i ON i.id = ie.index_id
		                           JOIN encoders e ON e.id = ie.encoder_id
		                           WHERE i.domain = $1 AND i.stream = $2 AND i.name = $3 AND e.name = 'bge-small')`,
		index.Domain, index.Stream, index.Name).Scan(&docs, &eventID))
	assert.Equal(t, 1, docs, "exactly one current embedding per (index, encoder, identity)")
	assert.Equal(t, 200, eventID, "the stored mutation version is the producing event")

	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM embedded_vectors_384 ev
		 JOIN embedded_documents_384 ed ON ed.id = ev.document_id
		 WHERE ed.index_encoder_id = $1 AND ed.identity = 'inc-42'`,
		indexEncoderIDFor(t, pool, index, "bge-small")).Scan(&vectors))
	assert.Equal(t, 1, vectors, "the vector row is replaced, not duplicated")

	// Replace converges with append under the single-current-embedding model.
	require.NoError(t, store.ApplyEvent(ctx, index, 300, []EmbedAction{
		ReplaceEmbeddings{Encoder: "bge-small", Identity: "inc-42", Vector: make384(0.25), Text: "third"},
	}))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*), max(event_id) FROM embedded_documents_384
		WHERE index_encoder_id = $1 AND identity = 'inc-42'`, indexEncoderIDFor(t, pool, index, "bge-small")).Scan(&docs, &eventID))
	assert.Equal(t, 1, docs)
	assert.Equal(t, 300, eventID)

	// Per-encoder scoping: a second encoder's embedding for the same identity
	// is a distinct row, and deleting under one encoder leaves the other.
	require.NoError(t, store.ApplyEvent(ctx, index, 301, []EmbedAction{
		AppendEmbedding{Encoder: "minilm", Identity: "inc-42", Vector: make384(1), Text: "via minilm"},
	}))
	require.NoError(t, store.ApplyEvent(ctx, index, 302, []EmbedAction{
		DeleteEmbeddings{Encoder: "bge-small", Identity: "inc-42"},
	}))

	results, err := store.Search(ctx, index, "bge-small", 384, make384(1), 10, 0, nil)
	require.NoError(t, err)
	assert.Empty(t, results, "delete removes the embedding immediately")

	results, err = store.Search(ctx, index, "minilm", 384, make384(1), 10, 0, nil)
	require.NoError(t, err)
	require.Len(t, results, 1, "delete under one encoder leaves the other searchable")
	assert.Equal(t, int64(301), results[0].EventID)
}

func TestPostgresStorePositionPerEvent(t *testing.T) {
	t.Parallel()
	pool := storePool(t)
	ctx := t.Context()
	index := uniqueIndex(t)
	store := NewPostgresStore(pool)

	// A zero-action event still records the position — the indexes row is
	// ensured in the same transaction.
	require.NoError(t, store.ApplyEvent(ctx, index, 300, nil))
	position, err := store.Position(ctx, index)
	require.NoError(t, err)
	assert.Equal(t, int64(300), position, "events without actions still advance the position")

	// The monotonic guard: a stale re-delivery never regresses the position.
	require.NoError(t, store.ApplyEvent(ctx, index, 100, nil))
	position, err = store.Position(ctx, index)
	require.NoError(t, err)
	assert.Equal(t, int64(300), position, "the position only advances, never regresses")

	// An action-bearing event advances it too, atomically with its actions.
	require.NoError(t, store.ApplyEvent(ctx, index, 400, []EmbedAction{
		AppendEmbedding{Encoder: "e", Identity: "x", Vector: make384(1), Text: "t"},
	}))
	position, err = store.Position(ctx, index)
	require.NoError(t, err)
	assert.Equal(t, int64(400), position)
}

func TestPostgresStoreSearch(t *testing.T) {
	t.Parallel()
	pool := storePool(t)
	ctx := t.Context()
	index := uniqueIndex(t)
	store := NewPostgresStore(pool)

	// Documents with known cosine similarities to the query e1 (first basis
	// vector): a ~1.0, c ~0.7071, b ~ -1.
	require.NoError(t, store.ApplyEvent(ctx, index, 1, []EmbedAction{
		AppendEmbedding{Encoder: "e", Identity: "a", Vector: make384Basis(1), Text: "aligned",
			Metadata: map[string]interface{}{"severity": "critical"}},
		AppendEmbedding{Encoder: "e", Identity: "b", Vector: make384Basis(-1), Text: "opposed",
			Metadata: map[string]interface{}{"severity": "low"}},
		AppendEmbedding{Encoder: "e", Identity: "c", Vector: make384Slope(0.70710678), Text: "diagonal",
			Metadata: map[string]interface{}{"severity": "low"}},
	}))

	results, err := store.Search(ctx, index, "e", 384, make384Basis(1), 3, 0, nil)
	require.NoError(t, err)
	require.Len(t, results, 3)

	// Ranked most-similar-first with score = 1 - cosine distance.
	assert.Equal(t, "a", results[0].Identity)
	assert.InDelta(t, 1.0, results[0].Score, 0.001)
	assert.Equal(t, "c", results[1].Identity)
	assert.InDelta(t, 0.7071, results[1].Score, 0.001)
	assert.Equal(t, "b", results[2].Identity)
	assert.InDelta(t, -1.0, results[2].Score, 0.001)

	// Results carry the producing event's ID.
	assert.Equal(t, int64(1), results[0].EventID)

	// min_score excludes weak matches.
	results, err = store.Search(ctx, index, "e", 384, make384Basis(1), 3, 0.5, nil)
	require.NoError(t, err)
	require.Len(t, results, 2)
	assert.Equal(t, "a", results[0].Identity)
	assert.Equal(t, "c", results[1].Identity)

	// Metadata predicates subset-match via JSONB containment.
	results, err = store.Search(ctx, index, "e", 384, make384Basis(1), 3, 0, map[string]interface{}{"severity": "critical"})
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "a", results[0].Identity)

	// top_k caps the response.
	results, err = store.Search(ctx, index, "e", 384, make384Basis(1), 1, 0, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)

	// Unknown targets are errors — search never auto-registers.
	_, err = store.Search(ctx, Index{Domain: "missing", Stream: "missing", Name: "missing"}, "e", 384, make384(1), 1, 0, nil)
	var indexMissing *IndexNotFoundError
	require.ErrorAs(t, err, &indexMissing)

	_, err = store.Search(ctx, index, "unknown-encoder", 384, make384(1), 1, 0, nil)
	var encoderMissing *EncoderNotRegisteredError
	require.ErrorAs(t, err, &encoderMissing)

	// Unsupported dimensions fail with the clear schema constraint.
	_, err = store.Search(ctx, index, "e", 1536, make384(1), 1, 0, nil)
	var unsupported *UnsupportedDimensionError
	require.ErrorAs(t, err, &unsupported)

	// Unsupported vector length fails the write with the same clear error.
	err = store.ApplyEvent(ctx, index, 2, []EmbedAction{
		AppendEmbedding{Encoder: "e", Identity: "bad", Vector: []float32{1, 2, 3}, Text: "bad dim"},
	})
	require.ErrorAs(t, err, &unsupported)
}

// TestVectorMigrationsLifecycle covers the migrator ritual against its own
// container: apply up (idempotent), unwind everything via the down path, and
// re-apply.
func TestVectorMigrationsLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	pool, container, err := startVchordContainer(ctx)
	require.NoError(t, err)
	defer func() { _ = container.terminate() }()
	defer pool.Close()

	// Up: extensions, tables, and VectorChord indexes exist.
	require.NoError(t, MigrateVectorDB(ctx, container.dbURL))

	var extensions int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_extension WHERE extname IN ('vector', 'vchord')`).Scan(&extensions))
	assert.Equal(t, 2, extensions)

	var tables int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_tables WHERE tablename IN
		 ('indexes', 'encoders', 'index_encoders', 'positions',
		  'embedded_documents_384', 'embedded_vectors_384',
		  'embedded_documents_768', 'embedded_vectors_768',
		  'embedded_documents_1024', 'embedded_vectors_1024',
		  'embedded_documents_2560', 'embedded_vectors_2560',
		  'embedded_documents_4096', 'embedded_vectors_4096')`).Scan(&tables))
	assert.Equal(t, 14, tables)

	// The dimension indexes use the cosine operator class.
	var vchordIndexes int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_indexes
		WHERE indexname LIKE 'embedded_vectors_%_vchordrq'`).Scan(&vchordIndexes))
	assert.Equal(t, 5, vchordIndexes)

	// Idempotent: a second run at the latest version reports no change and
	// succeeds.
	require.NoError(t, MigrateVectorDB(ctx, container.dbURL))

	// Down: six rollback steps unwind everything — tables, then extensions.
	for i := 0; i < 6; i++ {
		require.NoError(t, migrator.MigrateVectorDown(ctx, container.dbURL), "rollback step %d", i+1)
	}

	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_extension WHERE extname IN ('vector', 'vchord')`).Scan(&extensions))
	assert.Equal(t, 0, extensions, "down migrations drop the extensions")

	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_tables WHERE tablename IN
		 ('indexes', 'encoders', 'index_encoders', 'positions')`).Scan(&tables))
	assert.Equal(t, 0, tables, "down migrations drop every table")

	// And the schema re-applies cleanly after a full unwind.
	require.NoError(t, MigrateVectorDB(ctx, container.dbURL))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_extension WHERE extname IN ('vector', 'vchord')`).Scan(&extensions))
	assert.Equal(t, 2, extensions)
}

// TestVectorMigrationsVersionReporting covers the shared runner's version op
// across database states — most importantly the unversioned branch
// (migrate.ErrNilVersion): the pre-refactor code reused the Up path's "no
// change" comparison, so asking an empty database for its version surfaced as
// an error instead of reporting version 0.
func TestVectorMigrationsVersionReporting(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	pool, container, err := startVchordContainer(ctx)
	require.NoError(t, err)
	defer func() { _ = container.terminate() }()
	defer pool.Close()

	// A fresh, unmigrated database reports its version without error — the
	// previously-buggy ErrNilVersion branch.
	require.NoError(t, migrator.MigrateVectorVersion(ctx, container.dbURL))

	// So does a fully migrated one.
	require.NoError(t, MigrateVectorDB(ctx, container.dbURL))
	require.NoError(t, migrator.MigrateVectorVersion(ctx, container.dbURL))

	// And one rolled back a step.
	require.NoError(t, migrator.MigrateVectorDown(ctx, container.dbURL))
	require.NoError(t, migrator.MigrateVectorVersion(ctx, container.dbURL))

	// The rollback actually moved the schema — six ups, one down.
	var version int
	require.NoError(t, pool.QueryRow(ctx, `SELECT version FROM schema_migrations`).Scan(&version))
	assert.Equal(t, 5, version)
}

// make384 builds a 384-dimensional vector with every component set to the
// given value, then normalized.
func make384(value float32) []float32 {
	v := make([]float32, 384)
	for i := range v {
		v[i] = value
	}
	return v
}

// make384Basis builds a 384-dimensional vector with only the first component
// set (positive or negative first basis vector).
func make384Basis(first float32) []float32 {
	v := make([]float32, 384)
	v[0] = first
	return v
}

// make384Slope builds a unit 384-dimensional vector whose first component is
// the given value — giving a known cosine similarity to the first basis
// vector of exactly that value.
func make384Slope(first float64) []float32 {
	v := make([]float32, 384)
	v[0] = float32(first)
	rest := sqrt((1 - first*first) / float64(len(v)-1))
	for i := 1; i < len(v); i++ {
		v[i] = float32(rest)
	}
	return v
}

func sqrt(x float64) float64 {
	if x <= 0 {
		return 0
	}
	r := x
	for i := 0; i < 60; i++ {
		r = (r + x/r) / 2
	}
	return r
}
