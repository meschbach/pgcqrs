package semanticsearch

import (
	"context"
	"errors"

	"github.com/golang-migrate/migrate/v4"
	// Register the pgx driver used by the vector migrator.
	_ "github.com/golang-migrate/migrate/v4/database/pgx"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	vectormigrations "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/migrations"
)

// MigrateVectorDB applies the embedded vector migrations to a database URL.
// It is intended for the migrator command with a DDL-capable DSN, never for
// service startup with the runtime DML DSN. One migration set is owned per
// vector database.
func MigrateVectorDB(ctx context.Context, dbURL string) (problem error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.migrateVectorDB")
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		}
		span.End()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}

	source, err := iofs.New(vectormigrations.Vector, "vector")
	if err != nil {
		return err
	}
	migrator, err := migrate.NewWithSourceInstance("vector", source, "pgx://"+dbURL)
	if err != nil {
		return err
	}
	defer func() {
		sourceError, databaseError := migrator.Close()
		problem = errors.Join(problem, sourceError, databaseError)
	}()
	if err := migrator.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return err
	}
	return nil
}
