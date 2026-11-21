package embedding

import (
	"context"

	"github.com/meschbach/pgcqrs/internal/migrator"
)

// MigrateVectorDB runs the vector database migrations. It is a public thin
// wrapper over the shared internal migration runner, kept for in-module
// callers; the operator-facing surface is the ./migrator vector subcommand —
// deploy applies the schema before the indexer starts.
func MigrateVectorDB(ctx context.Context, dbURL string) error {
	ctx, span := tracer.Start(ctx, "embedding.migrateVectorDB")
	defer span.End()

	if err := migrator.MigrateVector(ctx, dbURL); err != nil {
		span.RecordError(err)
		return err
	}
	return nil
}
