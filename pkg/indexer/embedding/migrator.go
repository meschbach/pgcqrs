// Package embedding provides vector storage migrations.
package embedding

import (
	"context"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	// Register database driver for migrations.
	_ "github.com/golang-migrate/migrate/v4/database/pgx"
	// Register source driver for migrations.
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/meschbach/pgcqrs/pkg/indexer/embedding/migrations"
)

// MigrateVectorDB runs the vector database migrations.
func MigrateVectorDB(_ context.Context, dbURL string) (problem error) {
	migrationsFS, err := iofs.New(migrations.Vector, "vector")
	if err != nil {
		return err
	}
	db := "pgx://" + dbURL

	migrator, err := migrate.NewWithSourceInstance("vector", migrationsFS, db)
	if err != nil {
		fmt.Println("Migration creation failed")
		return err
	}
	defer func() {
		sourceError, destinationError := migrator.Close()
		problem = errors.Join(problem, sourceError, destinationError)
	}()
	// Note: we don't set a custom logger to keep it simple; golang-migrate uses default
	if err := migrator.Up(); err != nil {
		if err.Error() != "no change" {
			return err
		}
	}
	return nil
}
