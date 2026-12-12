package vectorpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	"go.opentelemetry.io/otel"
)

// pgstore.go implements PostgreSQL/VectorChord vector storage. It does not own schema migrations
// or pump resume state.

var tracer = otel.Tracer("github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vectorpg")

// stagedPostgresUpsert is a validated, padded write prepared before the
// transaction starts.
type stagedPostgresUpsert struct {
	key      string
	encoding vector.Encoding
	eventID  int64
	text     string
	vector   string
	metadata []byte
	table    string
}

// stagedPostgresDelete is a validated delete prepared before the transaction.
type stagedPostgresDelete struct {
	key      string
	encoding vector.Encoding
}

type stagedPostgresMutations struct {
	upserts []stagedPostgresUpsert
	deletes []stagedPostgresDelete
}

// PostgresStore implements vector storage against PostgreSQL with the VectorChord
// extension. Multiple workers may share one vector database; rows are
// partitioned by the deterministic consumer name and encoding scope.
type PostgresStore struct {
	db *pgxpool.Pool
}

// NewPostgresStore creates a store over a pool targeting the vector database.
// The schema must be applied with `./migrator vector up` before use.
func NewPostgresStore(db *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{db: db}
}

// Apply commits one event's mutations and position in a single transaction.
// Validation happens before the transaction, so an invalid batch changes
// neither vectors nor position. Empty batches still record the position.
func (s *PostgresStore) Apply(
	ctx context.Context,
	index vector.Index,
	eventID int64,
	mutations *vector.Mutations,
) (problem error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.postgresStore.apply")
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		}
		span.End()
		vector.MetricsSet().RecordOperation(ctx, "apply", index, nil, problem)
	}()

	consumer := vector.ConsumerNameParts(index)
	staged, err := stagePostgresMutations(eventID, mutations)
	if err != nil {
		return err
	}
	err = s.execInTx(ctx, func(tx pgx.Tx) error {
		return applyStagedMutations(ctx, tx, index, consumer, eventID, staged)
	})
	if err != nil {
		return fmt.Errorf("apply event %d to consumer %s: %w", eventID, consumer, err)
	}
	recordStagedMutations(ctx, index, staged)
	return nil
}

// applyStagedMutations commits every mutation and the position in one transaction.
func applyStagedMutations(
	ctx context.Context,
	tx pgx.Tx,
	index vector.Index,
	consumer string,
	eventID int64,
	staged stagedPostgresMutations,
) error {
	indexID, err := ensureIndex(ctx, tx, index, consumer)
	if err != nil {
		return err
	}
	for i := range staged.upserts {
		if err := applyPostgresUpsert(ctx, tx, indexID, &staged.upserts[i]); err != nil {
			return err
		}
	}
	for i := range staged.deletes {
		if err := applyPostgresDelete(ctx, tx, indexID, &staged.deletes[i]); err != nil {
			return err
		}
	}
	return writePosition(ctx, tx, consumer, eventID)
}

// recordStagedMutations reports committed mutations with their encoding scopes.
func recordStagedMutations(ctx context.Context, index vector.Index, staged stagedPostgresMutations) {
	for i := range staged.upserts {
		vector.MetricsSet().RecordMutation(ctx, index, staged.upserts[i].encoding, "upsert")
	}
	for i := range staged.deletes {
		vector.MetricsSet().RecordMutation(ctx, index, staged.deletes[i].encoding, "delete")
	}
}

// stagePostgresMutations validates, pads, and serializes all mutations up front.
func stagePostgresMutations(eventID int64, mutations *vector.Mutations) (stagedPostgresMutations, error) {
	var staged stagedPostgresMutations
	if mutations == nil {
		return staged, nil
	}
	for i := range mutations.Upserts {
		upsert, err := stagePostgresUpsert(eventID, &mutations.Upserts[i])
		if err != nil {
			return stagedPostgresMutations{}, fmt.Errorf("upsert %q: %w", mutations.Upserts[i].Key, err)
		}
		staged.upserts = append(staged.upserts, upsert)
	}
	for i := range mutations.Deletes {
		deletion, err := stagePostgresDelete(mutations.Deletes[i])
		if err != nil {
			return stagedPostgresMutations{}, fmt.Errorf("delete %q: %w", mutations.Deletes[i].Key, err)
		}
		staged.deletes = append(staged.deletes, deletion)
	}
	return staged, nil
}

// stagePostgresUpsert validates and serializes one upsert.
func stagePostgresUpsert(eventID int64, upsert *vector.Upsert) (stagedPostgresUpsert, error) {
	padded, err := vector.ValidateVector(upsert.Encoding, upsert.Vector)
	if err != nil {
		return stagedPostgresUpsert{}, err
	}
	encodedVector, err := vector.MarshalVector(padded)
	if err != nil {
		return stagedPostgresUpsert{}, err
	}
	metadata, err := vector.NormalizeMetadata(upsert.Metadata)
	if err != nil {
		return stagedPostgresUpsert{}, err
	}
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return stagedPostgresUpsert{}, fmt.Errorf("marshal metadata: %w", err)
	}
	table, err := vector.PhysicalTable(upsert.Encoding.Dimension)
	if err != nil {
		return stagedPostgresUpsert{}, err
	}
	return stagedPostgresUpsert{
		key:      upsert.Key,
		encoding: upsert.Encoding,
		eventID:  eventID,
		text:     upsert.Text,
		vector:   encodedVector,
		metadata: metadataJSON,
		table:    table,
	}, nil
}

// stagePostgresDelete validates one delete without a vector.
func stagePostgresDelete(deletion vector.Delete) (stagedPostgresDelete, error) {
	if err := vector.ValidateDeleteEncoding(deletion.Encoding); err != nil {
		return stagedPostgresDelete{}, err
	}
	return stagedPostgresDelete{key: deletion.Key, encoding: deletion.Encoding}, nil
}

// ensureIndex upserts the consumer's index row and returns its ID.
func ensureIndex(ctx context.Context, tx pgx.Tx, index vector.Index, consumer string) (int64, error) {
	var indexID int64
	err := tx.QueryRow(ctx, `
		INSERT INTO indexes (consumer, domain, stream, name) VALUES ($1, $2, $3, $4)
		ON CONFLICT (consumer) DO UPDATE SET domain = EXCLUDED.domain,
			stream = EXCLUDED.stream, name = EXCLUDED.name
		RETURNING id`, consumer, index.Domain, index.Stream, index.Name).Scan(&indexID)
	if err != nil {
		return 0, fmt.Errorf("ensure consumer %s: %w", consumer, err)
	}
	return indexID, nil
}

// ensureEncoding creates the (encoder, logical dimension) scope on first use.
// A scope already recorded for the encoder must keep its original dimension.
func ensureEncoding(ctx context.Context, tx pgx.Tx, indexID int64, encoding vector.Encoding) (int64, error) {
	var encodingID int64
	var dimension int
	err := tx.QueryRow(ctx, `
		INSERT INTO encodings (index_id, encoder, dimension) VALUES ($1, $2, $3)
		ON CONFLICT (index_id, encoder) DO UPDATE SET encoder = EXCLUDED.encoder
		RETURNING id, dimension`, indexID, encoding.Encoder, encoding.Dimension).Scan(&encodingID, &dimension)
	if err != nil {
		return 0, fmt.Errorf("ensure encoding %q: %w", encoding.Encoder, err)
	}
	if dimension != encoding.Dimension {
		return 0, &vector.ValidationError{Message: fmt.Sprintf(
			"encoding %q was written with dimension %d, cannot write dimension %d",
			encoding.Encoder, dimension, encoding.Dimension)}
	}
	return encodingID, nil
}

// applyPostgresUpsert replaces the key's current document and vector.
func applyPostgresUpsert(ctx context.Context, tx pgx.Tx, indexID int64, upsert *stagedPostgresUpsert) error {
	encodingID, err := ensureEncoding(ctx, tx, indexID, upsert.encoding)
	if err != nil {
		return err
	}
	var documentID int64
	err = tx.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO documents_%[1]s (encoding_id, "key", event_id, text, metadata)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (encoding_id, "key") DO UPDATE
		SET event_id = EXCLUDED.event_id, text = EXCLUDED.text, metadata = EXCLUDED.metadata
		RETURNING id`, upsert.table),
		encodingID, upsert.key, upsert.eventID, upsert.text, upsert.metadata).Scan(&documentID)
	if err != nil {
		return fmt.Errorf("upsert document in documents_%s: %w", upsert.table, err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM vectors_%s WHERE document_id = $1`, upsert.table), documentID); err != nil {
		return fmt.Errorf("clear vector in vectors_%s: %w", upsert.table, err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		INSERT INTO vectors_%s (encoding_id, document_id, vector) VALUES ($1, $2, $3)`, upsert.table),
		encodingID, documentID, upsert.vector); err != nil {
		return fmt.Errorf("insert vector into vectors_%s: %w", upsert.table, err)
	}
	return nil
}

// applyPostgresDelete removes a key only when the encoding scope matches both
// name and dimension. An unknown scope is a no-op.
func applyPostgresDelete(ctx context.Context, tx pgx.Tx, indexID int64, deletion *stagedPostgresDelete) error {
	var encodingID int64
	err := tx.QueryRow(ctx, `
		SELECT id FROM encodings
		WHERE index_id = $1 AND encoder = $2 AND dimension = $3`,
		indexID, deletion.encoding.Encoder, deletion.encoding.Dimension).Scan(&encodingID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("resolve delete encoding %q: %w", deletion.encoding.Encoder, err)
	}
	for _, dimension := range vector.PhysicalDimensions {
		table := fmt.Sprintf("%d", dimension)
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			DELETE FROM documents_%s WHERE encoding_id = $1 AND "key" = $2`, table),
			encodingID, deletion.key); err != nil {
			return fmt.Errorf("delete from documents_%s: %w", table, err)
		}
	}
	return nil
}

// writePosition advances the consumer position without ever moving it back.
func writePosition(ctx context.Context, tx pgx.Tx, consumer string, eventID int64) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO positions (consumer, position, updated_at) VALUES ($1, $2, NOW())
		ON CONFLICT (consumer) DO UPDATE
		SET position = EXCLUDED.position, updated_at = EXCLUDED.updated_at
		WHERE positions.position <= EXCLUDED.position`, consumer, eventID)
	if err != nil {
		return fmt.Errorf("update position: %w", err)
	}
	return nil
}

// Search ranks the current vectors of one encoding scope by cosine similarity.
func (s *PostgresStore) Search(
	ctx context.Context,
	index vector.Index,
	encoding vector.Encoding,
	query []float32,
	topK int,
	minScore float32,
	predicates map[string]any,
) (results []vector.SearchResult, problem error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.postgresStore.search")
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		}
		span.End()
		vector.MetricsSet().RecordOperation(ctx, "search", index, &encoding, problem)
	}()

	padded, err := vector.ValidateVector(encoding, query)
	if err != nil {
		return nil, err
	}
	consumer := vector.ConsumerNameParts(index)
	table, encodingID, err := s.resolveSearchScope(ctx, consumer, index, encoding)
	if err != nil {
		return nil, err
	}
	encodedVector, err := vector.MarshalVector(padded)
	if err != nil {
		return nil, err
	}
	statement, args, err := buildSearchQuery(table, encodingID, encodedVector, minScore, predicates, topK)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("search vectors_%s: %w", table, err)
	}
	defer rows.Close()
	return scanSearchResults(rows)
}

// resolveSearchScope is a pure lookup: the index and encoding must already
// exist, and the recorded logical dimension must match the query exactly.
func (s *PostgresStore) resolveSearchScope(
	ctx context.Context,
	consumer string,
	index vector.Index,
	encoding vector.Encoding,
) (table string, encodingID int64, err error) {
	table, err = vector.PhysicalTable(encoding.Dimension)
	if err != nil {
		return "", 0, err
	}
	var indexID int64
	err = s.db.QueryRow(ctx, `SELECT id FROM indexes WHERE consumer = $1`, consumer).Scan(&indexID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, &vector.IndexNotFoundError{Index: index}
	}
	if err != nil {
		return "", 0, fmt.Errorf("resolve index: %w", err)
	}
	var dimension int
	err = s.db.QueryRow(ctx, `
		SELECT id, dimension FROM encodings WHERE index_id = $1 AND encoder = $2`,
		indexID, encoding.Encoder).Scan(&encodingID, &dimension)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, &vector.EncodingNotFoundError{Index: index, Encoding: encoding}
	}
	if err != nil {
		return "", 0, fmt.Errorf("resolve encoding: %w", err)
	}
	if dimension != encoding.Dimension {
		return "", 0, &vector.ValidationError{Message: fmt.Sprintf(
			"encoding %q was written with dimension %d, query uses dimension %d",
			encoding.Encoder, dimension, encoding.Dimension)}
	}
	return table, encodingID, nil
}

// buildSearchQuery assembles the rank, threshold, and containment filters with
// positional parameters. Score is 1 - cosine distance, higher is better.
func buildSearchQuery(
	table string,
	encodingID int64,
	queryVector string,
	minScore float32,
	predicates map[string]any,
	topK int,
) (statement string, args []any, err error) {
	limit := topK
	if limit <= 0 {
		limit = vector.DefaultTopK
	}
	statement = fmt.Sprintf(`
		SELECT d.event_id, d."key", d.text, d.metadata, 1 - (v.vector <=> $2::vector) AS score
		FROM vectors_%[1]s v
		JOIN documents_%[1]s d ON d.id = v.document_id
		WHERE v.encoding_id = $1`, table)
	args = []any{encodingID, queryVector}
	next := 3
	if minScore != vector.NoMinScore {
		statement += fmt.Sprintf(" AND 1 - (v.vector <=> $2::vector) >= $%d", next)
		args = append(args, minScore)
		next++
	}
	if len(predicates) > 0 {
		predicatesJSON, err := json.Marshal(predicates)
		if err != nil {
			return "", nil, &vector.ValidationError{Message: fmt.Sprintf("predicates are not JSON-serializable: %v", err)}
		}
		statement += fmt.Sprintf(" AND d.metadata @> $%d::jsonb", next)
		args = append(args, string(predicatesJSON))
		next++
	}
	statement += fmt.Sprintf(" ORDER BY v.vector <=> $2::vector LIMIT $%d", next)
	args = append(args, limit)
	return statement, args, nil
}

// scanSearchResults decodes query rows into search results.
func scanSearchResults(rows pgx.Rows) ([]vector.SearchResult, error) {
	var results []vector.SearchResult
	for rows.Next() {
		var result vector.SearchResult
		var metadataJSON []byte
		if err := rows.Scan(&result.EventID, &result.Key, &result.Text, &metadataJSON, &result.Score); err != nil {
			return nil, fmt.Errorf("scan search result: %w", err)
		}
		if len(metadataJSON) > 0 {
			if err := json.Unmarshal(metadataJSON, &result.Metadata); err != nil {
				return nil, fmt.Errorf("unmarshal metadata: %w", err)
			}
		}
		results = append(results, result)
	}
	return results, rows.Err()
}

// Position reads the consumer's last applied event ID.
func (s *PostgresStore) Position(ctx context.Context, index vector.Index) (position int64, problem error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.postgresStore.position")
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		}
		span.End()
		vector.MetricsSet().RecordOperation(ctx, "position", index, nil, problem)
	}()

	consumer := vector.ConsumerNameParts(index)
	err := s.db.QueryRow(ctx, `SELECT position FROM positions WHERE consumer = $1`, consumer).Scan(&position)
	if errors.Is(err, pgx.ErrNoRows) {
		problem = &vector.IndexNotFoundError{Index: index}
		return 0, problem
	}
	if err != nil {
		problem = fmt.Errorf("resolve position: %w", err)
		return 0, problem
	}
	return position, nil
}

// execInTx runs fn in one transaction, rolling back with a joined error on
// failure and committing only after fn succeeds.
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
