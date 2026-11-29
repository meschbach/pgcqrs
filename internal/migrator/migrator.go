// Package migrator handles database migrations for the CQRS service.
package migrator

import (
	"context"
	"embed"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	// Register database driver for migrations.
	_ "github.com/golang-migrate/migrate/v4/database/pgx"
	// Register source driver for migrations.
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/meschbach/pgcqrs/migrations"
	vectormigrations "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/migrations"
)

// migrationOp selects which migration operation the shared runner performs.
type migrationOp int

const (
	opUp migrationOp = iota
	opVersion
	opDownOne
)

// runMigrations owns the golang-migrate setup shared by every migrator in this
// module: an io/fs source from the given embedded file system, a pgx
// destination at dbURL, one of Up / Version / Steps(-1), and clean teardown
// with joined Close errors. A "no change" result from Up or Steps is a success,
// and an unversioned database reports version 0 (migrate.ErrNilVersion) rather
// than an error.
func runMigrations(dbURL string, sourceFS embed.FS, sourcePath string, op migrationOp) (problem error) {
	migrationsFS, err := iofs.New(sourceFS, sourcePath)
	if err != nil {
		return err
	}
	db := "pgx://" + dbURL

	migrator, err := migrate.NewWithSourceInstance(sourcePath, migrationsFS, db)
	if err != nil {
		fmt.Println("Migration creation failed")
		return err
	}
	defer func() {
		sourceError, destinationError := migrator.Close()
		problem = errors.Join(problem, sourceError, destinationError)
	}()
	migrator.Log = &migratorLogger{}

	switch op {
	case opUp, opVersion, opDownOne:
		return runMigrationOp(migrator, op)
	default:
		return fmt.Errorf("unknown migration operation %d", op)
	}
}

// runMigrationOp performs the requested operation against a prepared
// migrator. A "no change" result from Up or Steps is a success, and an
// unversioned database reports version 0 (migrate.ErrNilVersion) rather than
// an error.
func runMigrationOp(migrator *migrate.Migrate, op migrationOp) error {
	switch op {
	case opUp:
		return runMigrationUp(migrator)
	case opVersion:
		return reportMigrationVersion(migrator)
	case opDownOne:
		return runMigrationDown(migrator)
	default:
		return fmt.Errorf("unknown migration operation %d", op)
	}
}

// runMigrationUp applies every pending migration; an unchanged database is a
// success.
func runMigrationUp(migrator *migrate.Migrate) error {
	if err := migrator.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return err
	}
	fmt.Println("Migrations completed.")
	return nil
}

// reportMigrationVersion prints the database's current migration version; an
// unversioned database reports version 0.
func reportMigrationVersion(migrator *migrate.Migrate) error {
	version, dirty, err := migrator.Version()
	if errors.Is(err, migrate.ErrNilVersion) {
		fmt.Println("Current version: 0 (no migrations applied)")
		return nil
	}
	if err != nil {
		return err
	}
	if dirty {
		fmt.Printf("Current version: %d (dirty)\n", version)
	} else {
		fmt.Printf("Current version: %d\n", version)
	}
	return nil
}

// runMigrationDown rolls back exactly one migration; an unchanged database is
// a success.
func runMigrationDown(migrator *migrate.Migrate) error {
	if err := migrator.Steps(-1); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return err
	}
	fmt.Println("Migration rollback completed.")
	return nil
}

// MigratePrimary runs the primary database migrations.
func MigratePrimary(_ context.Context, config Config) error {
	return runMigrations(config.Storage.Primary.DatabaseURL, migrations.Primary, "primary", opUp)
}

// MigratePrimaryVersion reports the current migration version of the primary database.
func MigratePrimaryVersion(_ context.Context, config Config) error {
	return runMigrations(config.Storage.Primary.DatabaseURL, migrations.Primary, "primary", opVersion)
}

// MigratePrimaryDown rolls back one migration from the primary database.
func MigratePrimaryDown(_ context.Context, config Config) error {
	return runMigrations(config.Storage.Primary.DatabaseURL, migrations.Primary, "primary", opDownOne)
}

// MigrateVector runs the semantic-search vector database migrations from an
// embedded FS. It is the internal plumbing beneath the public MigrateVectorDB
// wrapper and the ./migrator vector up subcommand.
func MigrateVector(_ context.Context, dbURL string) error {
	return runMigrations(dbURL, vectormigrations.Vector, "vector", opUp)
}

// MigrateVectorVersion reports the current migration version of the semantic-search vector database.
func MigrateVectorVersion(_ context.Context, dbURL string) error {
	return runMigrations(dbURL, vectormigrations.Vector, "vector", opVersion)
}

// MigrateVectorDown rolls back one migration from the semantic-search vector database.
func MigrateVectorDown(_ context.Context, dbURL string) error {
	return runMigrations(dbURL, vectormigrations.Vector, "vector", opDownOne)
}
