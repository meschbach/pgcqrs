package embedding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store provides vector storage operations.
type Store interface {
	Upsert(ctx context.Context, indexDomain, indexStream, indexName string, action EmbedAction) error
	Search(ctx context.Context, indexDomain, indexStream, indexName, encoder string, dimension int, query []float32, topK int, minScore float32, predicates map[string]interface{}) ([]SearchResult, error)
	DeleteByIdentity(ctx context.Context, indexDomain, indexStream, indexName, encoder string, identity string) error
}

// SearchResult represents a search result.
type SearchResult struct {
	EventID  int64
	Identity string
	Text     string
	Metadata map[string]interface{}
	Score    float32
}

// PostgresStore implements Store using PostgreSQL with VectorChord.
type PostgresStore struct {
	db *pgxpool.Pool
}

// NewPostgresStore creates a new PostgresStore.
func NewPostgresStore(db *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) ensureIndexEncoder(ctx context.Context, indexDomain, indexStream, indexName, encoder string) (int64, error) {
	var indexID int64
	err := s.db.QueryRow(ctx,
		`INSERT INTO indexes (domain, stream, name) VALUES ($1, $2, $3)
		ON CONFLICT (domain, stream, name) DO UPDATE SET name = EXCLUDED.name
		RETURNING id`, indexDomain, indexStream, indexName).Scan(&indexID)
	if err != nil {
		return 0, fmt.Errorf("ensure index: %w", err)
	}

	var encoderID int64
	err = s.db.QueryRow(ctx,
		`INSERT INTO encoders (name) VALUES ($1)
		ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
		RETURNING id`, encoder).Scan(&encoderID)
	if err != nil {
		return 0, fmt.Errorf("ensure encoder: %w", err)
	}

	var indexEncoderID int64
	err = s.db.QueryRow(ctx,
		`INSERT INTO index_encoders (index_id, encoder_id) VALUES ($1, $2)
		ON CONFLICT (index_id, encoder_id) DO NOTHING
		RETURNING id`, indexID, encoderID).Scan(&indexEncoderID)
	if err != nil {
		// ON CONFLICT DO NOTHING means no rows returned - fetch existing
		err = s.db.QueryRow(ctx,
			`SELECT id FROM index_encoders WHERE index_id = $1 AND encoder_id = $2`,
			indexID, encoderID).Scan(&indexEncoderID)
		if err != nil {
			return 0, fmt.Errorf("ensure index_encoder: %w", err)
		}
	}
	return indexEncoderID, nil
}

func tableForDimension(dimension int) string {
	switch dimension {
	case 384:
		return "384"
	case 768:
		return "768"
	case 1024:
		return "1024"
	case 2560:
		return "2560"
	case 4096:
		return "4096"
	default:
		return fmt.Sprintf("%d", dimension)
	}
}

// Upsert inserts or updates an embedding based on the action type.
func (s *PostgresStore) Upsert(ctx context.Context, indexDomain, indexStream, indexName string, action EmbedAction) error {
	switch a := action.(type) {
	case AppendEmbedding:
		return s.append(ctx, indexDomain, indexStream, indexName, &a)
	case ReplaceEmbeddings:
		return s.replace(ctx, indexDomain, indexStream, indexName, &a)
	case DeleteEmbeddings:
		return s.delete(ctx, indexDomain, indexStream, indexName, a)
	default:
		return fmt.Errorf("unknown embed action type %T", action)
	}
}

func (s *PostgresStore) append(ctx context.Context, indexDomain, indexStream, indexName string, a *AppendEmbedding) error {
	indexEncoderID, err := s.ensureIndexEncoder(ctx, indexDomain, indexStream, indexName, a.Encoder)
	if err != nil {
		return err
	}

	dim := len(a.Vector)
	tbl := tableForDimension(dim)
	metadataJSON, err := json.Marshal(a.Metadata)
	if err != nil {
		return fmt.Errorf("marshal metadata: %w", err)
	}

	// Build vector string
	b, err := json.Marshal(a.Vector)
	if err != nil {
		return fmt.Errorf("marshal vector: %w", err)
	}
	vectorVal := string(b)

	// Insert document and vector
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	var txErr error
	defer func() { txErr = errors.Join(txErr, tx.Rollback(ctx)) }()

	var docID int64
	err = tx.QueryRow(ctx,
		fmt.Sprintf(`INSERT INTO embedded_documents_%s (index_encoder_id, identity, text, metadata)
		VALUES ($1, $2, $3, $4)
		RETURNING id`, tbl),
		indexEncoderID, a.Identity, a.Text, metadataJSON).Scan(&docID)
	if err != nil {
		return fmt.Errorf("insert document: %w", err)
	}

	_, err = tx.Exec(ctx,
		fmt.Sprintf(`INSERT INTO embedded_vectors_%s (index_encoder_id, document_id, vector)
		VALUES ($1, $2, $3)`, tbl),
		indexEncoderID, docID, vectorVal)
	if err != nil {
		return fmt.Errorf("insert vector: %w", err)
	}

	if txErr != nil {
		return txErr
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) execInTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	var txErr error
	defer func() { txErr = errors.Join(txErr, tx.Rollback(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	if txErr != nil {
		return txErr
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) replace(ctx context.Context, indexDomain, indexStream, indexName string, a *ReplaceEmbeddings) error {
	indexEncoderID, err := s.ensureIndexEncoder(ctx, indexDomain, indexStream, indexName, a.Encoder)
	if err != nil {
		return err
	}

	dim := len(a.Vector)
	tbl := tableForDimension(dim)
	metadataJSON, err := json.Marshal(a.Metadata)
	if err != nil {
		return fmt.Errorf("marshal metadata: %w", err)
	}

	b, err := json.Marshal(a.Vector)
	if err != nil {
		return fmt.Errorf("marshal vector: %w", err)
	}
	vectorVal := string(b)

	return s.execInTx(ctx, func(tx pgx.Tx) error {
		// Delete existing documents/vectors for this identity
		if _, err := tx.Exec(ctx,
			fmt.Sprintf(`DELETE FROM embedded_documents_%s WHERE index_encoder_id = $1 AND identity = $2`, tbl),
			indexEncoderID, a.Identity); err != nil {
			return fmt.Errorf("delete existing: %w", err)
		}

		var docID int64
		if err := tx.QueryRow(ctx,
			fmt.Sprintf(`INSERT INTO embedded_documents_%s (index_encoder_id, identity, text, metadata)
			VALUES ($1, $2, $3, $4)
			RETURNING id`, tbl),
			indexEncoderID, a.Identity, a.Text, metadataJSON).Scan(&docID); err != nil {
			return fmt.Errorf("insert document: %w", err)
		}

		if _, err := tx.Exec(ctx,
			fmt.Sprintf(`INSERT INTO embedded_vectors_%s (index_encoder_id, document_id, vector)
			VALUES ($1, $2, $3)`, tbl),
			indexEncoderID, docID, vectorVal); err != nil {
			return fmt.Errorf("insert vector: %w", err)
		}
		return nil
	})
}

func (s *PostgresStore) delete(ctx context.Context, indexDomain, indexStream, indexName string, a DeleteEmbeddings) error {
	indexEncoderID, err := s.ensureIndexEncoder(ctx, indexDomain, indexStream, indexName, a.Encoder)
	if err != nil {
		return err
	}

	// Delete across all dimensions? Or we need to know dimension - spec says delete all embeddings for identity
	// We'll delete from all known dimension tables
	for _, dim := range []int{384, 768, 1024, 2560, 4096} {
		tbl := tableForDimension(dim)
		_, err = s.db.Exec(ctx,
			fmt.Sprintf(`DELETE FROM embedded_documents_%s WHERE index_encoder_id = $1 AND identity = $2`, tbl),
			indexEncoderID, a.Identity)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *PostgresStore) scanSearchResult(rows pgx.Rows) ([]SearchResult, error) {
	var results []SearchResult
	for rows.Next() {
		var res SearchResult
		var metadataJSON []byte
		if err := rows.Scan(&res.EventID, &res.Identity, &res.Text, &metadataJSON, &res.Score); err != nil {
			return nil, err
		}
		if len(metadataJSON) > 0 {
			if err := json.Unmarshal(metadataJSON, &res.Metadata); err != nil {
				return nil, fmt.Errorf("unmarshal metadata: %w", err)
			}
		}
		results = append(results, res)
	}
	return results, nil
}

// Search finds similar vectors in the index.
func (s *PostgresStore) Search(ctx context.Context, indexDomain, indexStream, indexName, encoder string, dimension int, query []float32, topK int, _ float32, _ map[string]interface{}) ([]SearchResult, error) {
	indexEncoderID, err := s.ensureIndexEncoder(ctx, indexDomain, indexStream, indexName, encoder)
	if err != nil {
		return nil, err
	}

	tbl := tableForDimension(dimension)
	b, err := json.Marshal(query)
	if err != nil {
		return nil, fmt.Errorf("marshal query vector: %w", err)
	}
	vectorVal := string(b)

	// Build base query
	queryStr := fmt.Sprintf(`
		SELECT ev.id, ed.identity, ed.text, ed.metadata, (ev.vector <-> $2::vector) as score
		FROM embedded_vectors_%s ev
		JOIN embedded_documents_%s ed ON ev.document_id = ed.id
		WHERE ev.index_encoder_id = $1
		ORDER BY ev.vector <-> $2::vector
		LIMIT $3`, tbl, tbl)
	limit := 10
	if topK > 0 {
		limit = topK
	}
	args := []interface{}{indexEncoderID, vectorVal, limit}

	rows, err := s.db.Query(ctx, queryStr, args...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()

	return s.scanSearchResult(rows)
}

// DeleteByIdentity deletes all embeddings for a given identity.
func (s *PostgresStore) DeleteByIdentity(ctx context.Context, indexDomain, indexStream, indexName, encoder, identity string) error {
	indexEncoderID, err := s.ensureIndexEncoder(ctx, indexDomain, indexStream, indexName, encoder)
	if err != nil {
		return err
	}

	for _, dim := range []int{384, 768, 1024, 2560, 4096} {
		tbl := tableForDimension(dim)
		_, err = s.db.Exec(ctx,
			fmt.Sprintf(`DELETE FROM embedded_documents_%s WHERE index_encoder_id = $1 AND identity = $2`, tbl),
			indexEncoderID, identity)
		if err != nil {
			return err
		}
	}
	return nil
}
