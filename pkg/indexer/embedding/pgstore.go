package embedding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// supportedDimensions lists the per-dimension table pairs the schema provides.
// The physical schema constrains which encoders can be stored: a vector whose
// length is not in this list fails the write with UnsupportedDimensionError.
var supportedDimensions = [5]int{384, 768, 1024, 2560, 4096}

// PostgresStore implements Store against PostgreSQL with the VectorChord
// extension. Multiple indexer instances may share one database; rows are
// partitioned by the {index, encoder, identity} grain.
type PostgresStore struct {
	db *pgxpool.Pool
}

// NewPostgresStore creates a PostgresStore over the given pool. The pool
// targets the vector database — separate from the pgcqrs primary — and must
// have its schema applied (MigrateVectorDB or ./migrator vector) first.
func NewPostgresStore(db *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{db: db}
}

// tableForDimension resolves the dimension-table suffix for a vector length.
// An unsupported length is a schema constraint surfacing, not a framework
// validation.
func tableForDimension(dimension int) (string, error) {
	for _, d := range supportedDimensions {
		if d == dimension {
			return fmt.Sprintf("%d", d), nil
		}
	}
	return "", &UnsupportedDimensionError{Dimension: dimension}
}

// ApplyEvent applies the plugin's actions for one event in a single
// transaction, together with the per-index position upsert. The transaction
// first ensures the indexes row exists — positions.index_id references
// indexes(id) even when the event produced no actions — then applies each
// action, then advances the position under a monotonic guard (only advances,
// never regresses). An empty action list still commits the position, mirroring
// the views framework's per-event persist.
func (s *PostgresStore) ApplyEvent(ctx context.Context, index Index, eventID int64, actions []EmbedAction) (problem error) {
	ctx, span := tracer.Start(ctx, "embedding.pgstore.applyEvent")
	defer span.End()

	err := s.execInTx(ctx, func(tx pgx.Tx) error {
		indexID, err := ensureIndex(ctx, tx, index)
		if err != nil {
			return err
		}
		for _, action := range actions {
			if err := applyAction(ctx, tx, indexID, eventID, action); err != nil {
				return err
			}
		}
		return writePosition(ctx, tx, indexID, eventID)
	})
	if err != nil {
		embedMetricsSet().recordStoreWriteFailure(ctx, index)
		span.RecordError(err)
		return fmt.Errorf("apply event %d to index %s/%s/%s: %w", eventID, index.Domain, index.Stream, index.Name, err)
	}
	return nil
}

// ensureIndex upserts the indexes row for the identity and returns its ID.
func ensureIndex(ctx context.Context, tx pgx.Tx, index Index) (int64, error) {
	var indexID int64
	err := tx.QueryRow(ctx, `
		INSERT INTO indexes (domain, stream, name) VALUES ($1, $2, $3)
		ON CONFLICT (domain, stream, name) DO UPDATE SET name = EXCLUDED.name
		RETURNING id`, index.Domain, index.Stream, index.Name).Scan(&indexID)
	if err != nil {
		return 0, fmt.Errorf("ensure index: %w", err)
	}
	return indexID, nil
}

// ensureIndexEncoder upserts the encoder and the index/encoder join, returning
// the join row's ID. Auto-registration happens on first action-bearing use;
// no pre-defined encoder list exists.
func ensureIndexEncoder(ctx context.Context, tx pgx.Tx, indexID int64, encoder string) (int64, error) {
	var encoderID int64
	err := tx.QueryRow(ctx, `
		INSERT INTO encoders (name) VALUES ($1)
		ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
		RETURNING id`, encoder).Scan(&encoderID)
	if err != nil {
		return 0, fmt.Errorf("ensure encoder %q: %w", encoder, err)
	}

	var indexEncoderID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO index_encoders (index_id, encoder_id) VALUES ($1, $2)
		ON CONFLICT (index_id, encoder_id) DO NOTHING
		RETURNING id`, indexID, encoderID).Scan(&indexEncoderID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `
			SELECT id FROM index_encoders WHERE index_id = $1 AND encoder_id = $2`,
			indexID, encoderID).Scan(&indexEncoderID)
	}
	if err != nil {
		return 0, fmt.Errorf("ensure index/encoder join for %q: %w", encoder, err)
	}
	return indexEncoderID, nil
}

// applyAction applies one plugin action under the transaction. Append and
// Replace converge on the same upsert under the single-current-embedding
// model; Delete removes immediately across the dimension tables.
func applyAction(ctx context.Context, tx pgx.Tx, indexID, eventID int64, action EmbedAction) error {
	switch a := action.(type) {
	case AppendEmbedding:
		return upsertEmbedding(ctx, tx, indexID, eventID, a.Encoder, a.Identity, a.Vector, a.Text, a.Metadata)
	case ReplaceEmbeddings:
		return upsertEmbedding(ctx, tx, indexID, eventID, a.Encoder, a.Identity, a.Vector, a.Text, a.Metadata)
	case DeleteEmbeddings:
		return deleteEmbedding(ctx, tx, indexID, a.Encoder, a.Identity)
	default:
		return fmt.Errorf("unknown embed action type %T", action)
	}
}

// upsertEmbedding stores the embedding as the identity's current one under the
// (index, encoder) scope, atomically overwriting any existing embedding:
// latest write wins, and the stored event ID advances to the producing event.
// The vector row is replaced within the same transaction so exactly one
// current vector exists per document.
func upsertEmbedding(ctx context.Context, tx pgx.Tx, indexID, eventID int64, encoder, identity string, vector []float32, text string, metadata map[string]interface{}) error {
	indexEncoderID, err := ensureIndexEncoder(ctx, tx, indexID, encoder)
	if err != nil {
		return err
	}

	tbl, err := tableForDimension(len(vector))
	if err != nil {
		return err
	}

	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("marshal metadata: %w", err)
	}
	vectorJSON, err := json.Marshal(vector)
	if err != nil {
		return fmt.Errorf("marshal vector: %w", err)
	}

	var docID int64
	err = tx.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO embedded_documents_%s (index_encoder_id, identity, event_id, text, metadata)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (index_encoder_id, identity) DO UPDATE
		SET event_id = EXCLUDED.event_id,
		    text = EXCLUDED.text,
		    metadata = EXCLUDED.metadata
		RETURNING id`, tbl),
		indexEncoderID, identity, eventID, text, metadataJSON).Scan(&docID)
	if err != nil {
		return fmt.Errorf("upsert document in embedded_documents_%s: %w", tbl, err)
	}

	// Replace any vector row for the document so exactly one current vector
	// exists per identity (the vectors tables carry no document uniqueness
	// constraint; the upsert keeps the invariant procedurally, in-transaction).
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM embedded_vectors_%s WHERE document_id = $1`, tbl), docID); err != nil {
		return fmt.Errorf("clear vector in embedded_vectors_%s: %w", tbl, err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		INSERT INTO embedded_vectors_%s (index_encoder_id, document_id, vector)
		VALUES ($1, $2, $3)`, tbl),
		indexEncoderID, docID, string(vectorJSON)); err != nil {
		return fmt.Errorf("insert vector into embedded_vectors_%s: %w", tbl, err)
	}
	return nil
}

// deleteEmbedding removes the identity's current embedding under the (index,
// encoder) scope immediately — no tombstone. Vector rows cascade from the
// document delete. The identity's embeddings under other encoders are
// untouched; identity-wide removal composes from one delete per encoder.
func deleteEmbedding(ctx context.Context, tx pgx.Tx, indexID int64, encoder, identity string) error {
	indexEncoderID, err := ensureIndexEncoder(ctx, tx, indexID, encoder)
	if err != nil {
		return err
	}

	for _, dim := range supportedDimensions {
		tbl := fmt.Sprintf("%d", dim)
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			DELETE FROM embedded_documents_%s WHERE index_encoder_id = $1 AND identity = $2`, tbl),
			indexEncoderID, identity); err != nil {
			return fmt.Errorf("delete from embedded_documents_%s: %w", tbl, err)
		}
	}
	return nil
}

// writePosition upserts the per-index consumer position with the views
// framework's monotonic guard: the position only advances, never regresses.
func writePosition(ctx context.Context, tx pgx.Tx, indexID, eventID int64) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO positions (index_id, position, updated_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (index_id) DO UPDATE
		SET position = EXCLUDED.position,
		    updated_at = EXCLUDED.updated_at
		WHERE positions.position <= EXCLUDED.position`,
		indexID, eventID)
	if err != nil {
		return fmt.Errorf("update position: %w", err)
	}
	return nil
}

// Search performs the cosine-similarity search: the join of index and encoder
// is a pure lookup (never an auto-registration), results are ranked
// most-similar-first with score = 1 - cosine distance, a positive minScore
// excludes weaker matches, and predicates subset-match the stored metadata.
func (s *PostgresStore) Search(ctx context.Context, index Index, encoder string, dimension int, query []float32, topK int, minScore float32, predicates map[string]interface{}) (results []SearchResult, problem error) {
	ctx, span := tracer.Start(ctx, "embedding.pgstore.search")
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		}
		span.End()
	}()

	succeeded := false
	defer func() { embedMetricsSet().recordSearch(ctx, index, succeeded) }()

	tbl, indexEncoderID, err := s.resolveSearchScope(ctx, index, encoder, dimension)
	if err != nil {
		return nil, err
	}

	vectorJSON, err := json.Marshal(query)
	if err != nil {
		return nil, fmt.Errorf("marshal query vector: %w", err)
	}

	limit := 10
	if topK > 0 {
		limit = topK
	}

	// score = 1 - cosine distance: a similarity where higher is more similar.
	// min_score is a minimum-similarity threshold; a non-positive value applies
	// no threshold. Predicates are JSONB containment (subset match).
	queryStr, args, err := buildSearchQuery(tbl, indexEncoderID, vectorJSON, minScore, predicates, limit)
	if err != nil {
		return nil, err
	}

	rows, err := s.db.Query(ctx, queryStr, args...)
	if err != nil {
		return nil, fmt.Errorf("search embedded_vectors_%s: %w", tbl, err)
	}
	defer rows.Close()

	results, err = scanSearchResults(rows)
	if err != nil {
		return nil, err
	}
	succeeded = true
	return results, nil
}

// ResolveScope validates a search target as the fail-fast gate before the
// search handler spends the plugin's encoder: the index must have been
// written, the encoder registered for it, and the dimension supported — a
// pure lookup, never an implicit registration. Search re-resolves the scope
// and remains authoritative; a failed gate counts the search request as
// served-and-failed, keeping the search metric exact.
func (s *PostgresStore) ResolveScope(ctx context.Context, index Index, encoder string, dimension int) error {
	ctx, span := tracer.Start(ctx, "embedding.pgstore.resolveScope")
	defer span.End()

	if _, _, err := s.resolveSearchScope(ctx, index, encoder, dimension); err != nil {
		embedMetricsSet().recordSearch(ctx, index, false)
		span.RecordError(err)
		return err
	}
	return nil
}

// buildSearchQuery assembles the similarity search statement with
// positionally numbered parameters: a positive minScore adds a
// minimum-similarity filter, non-empty predicates add a JSONB containment
// filter, and the results are ranked most-similar-first capped at limit.
func buildSearchQuery(tbl string, indexEncoderID int64, vectorJSON []byte, minScore float32, predicates map[string]interface{}, limit int) (query string, args []interface{}, err error) {
	query = fmt.Sprintf(`
		SELECT ed.event_id, ed.identity, ed.text, ed.metadata, 1 - (ev.vector <=> $2::vector) AS score
		FROM embedded_vectors_%[1]s ev
		JOIN embedded_documents_%[1]s ed ON ev.document_id = ed.id
		WHERE ev.index_encoder_id = $1`, tbl)
	args = []interface{}{indexEncoderID, string(vectorJSON)}
	nextArg := 3

	if minScore > 0 {
		query += fmt.Sprintf(" AND 1 - (ev.vector <=> $2::vector) >= $%d", nextArg)
		args = append(args, minScore)
		nextArg++
	}
	if len(predicates) > 0 {
		predicatesJSON, marshalErr := json.Marshal(predicates)
		if marshalErr != nil {
			return "", nil, fmt.Errorf("marshal predicates: %w", marshalErr)
		}
		query += fmt.Sprintf(" AND ed.metadata @> $%d::jsonb", nextArg)
		args = append(args, string(predicatesJSON))
		nextArg++
	}
	query += fmt.Sprintf(`
		ORDER BY ev.vector <=> $2::vector
		LIMIT $%d`, nextArg)
	args = append(args, limit)
	return query, args, nil
}

// resolveSearchScope validates the requested dimension and resolves the
// index/encoder join as a pure lookup — unknown targets are errors, never
// implicit registrations.
func (s *PostgresStore) resolveSearchScope(ctx context.Context, index Index, encoder string, dimension int) (tbl string, indexEncoderID int64, err error) {
	tbl, err = tableForDimension(dimension)
	if err != nil {
		return "", 0, err
	}
	indexID, err := lookupIndex(ctx, s.db, index)
	if err != nil {
		return "", 0, err
	}
	indexEncoderID, err = lookupIndexEncoder(ctx, s.db, indexID, encoder)
	if err != nil {
		return "", 0, err
	}
	return tbl, indexEncoderID, nil
}

// lookupIndex resolves the indexes row for the identity. A missing row means
// the index was never written — search fails rather than auto-registering.
func lookupIndex(ctx context.Context, db *pgxpool.Pool, index Index) (int64, error) {
	var indexID int64
	err := db.QueryRow(ctx, `
		SELECT id FROM indexes WHERE domain = $1 AND stream = $2 AND name = $3`,
		index.Domain, index.Stream, index.Name).Scan(&indexID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, &IndexNotFoundError{Index: index}
	}
	if err != nil {
		return 0, fmt.Errorf("resolve index: %w", err)
	}
	return indexID, nil
}

// lookupIndexEncoder resolves the index/encoder join. A missing join means the
// encoder is not registered for the index.
func lookupIndexEncoder(ctx context.Context, db *pgxpool.Pool, indexID int64, encoder string) (int64, error) {
	var indexEncoderID int64
	err := db.QueryRow(ctx, `
		SELECT ie.id FROM index_encoders ie
		JOIN encoders e ON e.id = ie.encoder_id
		WHERE ie.index_id = $1 AND e.name = $2`,
		indexID, encoder).Scan(&indexEncoderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, &EncoderNotRegisteredError{Encoder: encoder}
	}
	if err != nil {
		return 0, fmt.Errorf("resolve index/encoder join: %w", err)
	}
	return indexEncoderID, nil
}

func scanSearchResults(rows pgx.Rows) ([]SearchResult, error) {
	var results []SearchResult
	for rows.Next() {
		var res SearchResult
		var metadataJSON []byte
		if err := rows.Scan(&res.EventID, &res.Identity, &res.Text, &metadataJSON, &res.Score); err != nil {
			return nil, fmt.Errorf("scan search result: %w", err)
		}
		if len(metadataJSON) > 0 {
			if err := json.Unmarshal(metadataJSON, &res.Metadata); err != nil {
				return nil, fmt.Errorf("unmarshal metadata: %w", err)
			}
		}
		results = append(results, res)
	}
	return results, rows.Err()
}

// Position reports the index's last processed event ID from the per-index
// positions record — the store-owned lag reporting read by the search service.
func (s *PostgresStore) Position(ctx context.Context, index Index) (int64, error) {
	ctx, span := tracer.Start(ctx, "embedding.pgstore.position")
	defer span.End()

	var position int64
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE(p.position, 0)
		FROM indexes i
		LEFT JOIN positions p ON p.index_id = i.id
		WHERE i.domain = $1 AND i.stream = $2 AND i.name = $3`,
		index.Domain, index.Stream, index.Name).Scan(&position)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, &IndexNotFoundError{Index: index}
	}
	if err != nil {
		return 0, fmt.Errorf("resolve position: %w", err)
	}
	return position, nil
}

// execInTx runs fn in one transaction. A failure rolls back (joining the
// rollback error per the repo convention); only a fully successful fn
// commits.
func (s *PostgresStore) execInTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return errors.Join(err, tx.Rollback(ctx))
	}
	return tx.Commit(ctx)
}
