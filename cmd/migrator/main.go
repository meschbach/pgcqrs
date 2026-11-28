package main

import (
	"fmt"
	"os"

	"github.com/meschbach/go-junk-bucket/pkg"
	"github.com/meschbach/go-junk-bucket/pkg/files"
	"github.com/meschbach/pgcqrs/internal"
	"github.com/meschbach/pgcqrs/internal/migrator"
	"github.com/spf13/cobra"
)

func main() {
	primaryStorageFile := pkg.EnvOrDefault("CFG_PRIMARY", "")

	vector := cobra.Command{
		Use:   "vector",
		Short: "Migrates the semantic-search vector (VectorChord) repository",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbURL, err := vectorDBURL(cmd)
			if err != nil {
				return err
			}
			return migrator.MigrateVector(cmd.Context(), dbURL)
		},
	}
	vector.Flags().String("url", "", "Semantic-search vector database URL (overrides PGCQRS_SEMANTIC_SEARCH_STORE_URL)")

	vectorDown := cobra.Command{
		Use:   "vector-down",
		Short: "Rolls back one migration from the semantic-search vector repository",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbURL, err := vectorDBURL(cmd)
			if err != nil {
				return err
			}
			return migrator.MigrateVectorDown(cmd.Context(), dbURL)
		},
	}
	vectorDown.Flags().String("url", "", "Semantic-search vector database URL (overrides PGCQRS_SEMANTIC_SEARCH_STORE_URL)")

	vectorVersion := cobra.Command{
		Use:   "vector-version",
		Short: "Reports the current migration version of the semantic-search vector repository",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbURL, err := vectorDBURL(cmd)
			if err != nil {
				return err
			}
			return migrator.MigrateVectorVersion(cmd.Context(), dbURL)
		},
	}
	vectorVersion.Flags().String("url", "", "Semantic-search vector database URL (overrides PGCQRS_SEMANTIC_SEARCH_STORE_URL)")

	serve := cobra.Command{
		Use:   "primary",
		Short: "Migrates teh primary repository",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := migrator.Config{
				Storage: internal.Storage{},
			}
			if primaryStorageFile != "" {
				if err := files.ParseJSONFile(primaryStorageFile, &cfg); err != nil {
					return err
				}
			}
			if value := pkg.EnvOrDefault("PGCQRS_STORAGE_POSTGRES_URL", ""); value != "" {
				cfg.Storage.Primary.DatabaseURL = value
			}
			return migrator.MigratePrimary(cmd.Context(), cfg)
		},
	}

	down := cobra.Command{
		Use:   "down",
		Short: "Rolls back one migration from the primary repository",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := migrator.Config{
				Storage: internal.Storage{},
			}
			if primaryStorageFile != "" {
				if err := files.ParseJSONFile(primaryStorageFile, &cfg); err != nil {
					return err
				}
			}
			if value := pkg.EnvOrDefault("PGCQRS_STORAGE_POSTGRES_URL", ""); value != "" {
				cfg.Storage.Primary.DatabaseURL = value
			}
			return migrator.MigratePrimaryDown(cmd.Context(), cfg)
		},
	}

	version := cobra.Command{
		Use:   "version",
		Short: "Reports the current migration version of the primary repository",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := migrator.Config{
				Storage: internal.Storage{},
			}
			if primaryStorageFile != "" {
				if err := files.ParseJSONFile(primaryStorageFile, &cfg); err != nil {
					return err
				}
			}
			if value := pkg.EnvOrDefault("PGCQRS_STORAGE_POSTGRES_URL", ""); value != "" {
				cfg.Storage.Primary.DatabaseURL = value
			}
			return migrator.MigratePrimaryVersion(cmd.Context(), cfg)
		},
	}

	root := cobra.Command{
		Use:           "migrator",
		Short:         "Migrations against pgcqrs system.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(&serve)
	root.AddCommand(&down)
	root.AddCommand(&version)
	root.AddCommand(&vector)
	root.AddCommand(&vectorDown)
	root.AddCommand(&vectorVersion)

	if err := root.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Encoutnered error while servicing request: %s\n", err.Error())
		os.Exit(-1)
	}
}

// vectorDBURL resolves the semantic-search vector database URL from the --url
// flag, falling back to the PGCQRS_SEMANTIC_SEARCH_STORE_URL environment
// variable — mirroring how the primary migrator resolves
// PGCQRS_STORAGE_POSTGRES_URL. The vector database is host-side infrastructure:
// it is never part of the service's CFG_PRIMARY config.
func vectorDBURL(cmd *cobra.Command) (string, error) {
	if cmd.Flags().Changed("url") {
		return cmd.Flags().GetString("url")
	}
	if value := pkg.EnvOrDefault("PGCQRS_SEMANTIC_SEARCH_STORE_URL", ""); value != "" {
		return value, nil
	}
	return "", fmt.Errorf("semantic-search vector database URL required: pass --url or set PGCQRS_SEMANTIC_SEARCH_STORE_URL")
}
