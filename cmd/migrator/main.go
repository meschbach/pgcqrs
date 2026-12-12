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
	root := newRootCommand(primaryStorageFile)

	if err := root.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Encoutnered error while servicing request: %s\n", err.Error())
		os.Exit(-1)
	}
}

func newRootCommand(primaryStorageFile string) *cobra.Command {
	root := &cobra.Command{
		Use:           "migrator",
		Short:         "Migrations against pgcqrs system.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newPrimaryCommand(primaryStorageFile))
	root.AddCommand(newVectorCommand())
	return root
}

func newPrimaryCommand(primaryStorageFile string) *cobra.Command {
	primary := &cobra.Command{
		Use:   "primary",
		Short: "Migrates the primary repository",
	}
	primary.AddCommand(
		&cobra.Command{
			Use:   "up",
			Short: "Applies migrations to the primary repository",
			RunE: func(cmd *cobra.Command, _ []string) error {
				cfg, err := primaryConfig(primaryStorageFile)
				if err != nil {
					return err
				}
				return migrator.MigratePrimary(cmd.Context(), cfg)
			},
		},
		&cobra.Command{
			Use:   "down",
			Short: "Rolls back one migration from the primary repository",
			RunE: func(cmd *cobra.Command, _ []string) error {
				cfg, err := primaryConfig(primaryStorageFile)
				if err != nil {
					return err
				}
				return migrator.MigratePrimaryDown(cmd.Context(), cfg)
			},
		},
		&cobra.Command{
			Use:   "version",
			Short: "Reports the current migration version of the primary repository",
			RunE: func(cmd *cobra.Command, _ []string) error {
				cfg, err := primaryConfig(primaryStorageFile)
				if err != nil {
					return err
				}
				return migrator.MigratePrimaryVersion(cmd.Context(), cfg)
			},
		},
	)
	return primary
}

func newVectorCommand() *cobra.Command {
	vector := &cobra.Command{
		Use:   "vector",
		Short: "Migrates the semantic-search vector (VectorChord) repository",
	}
	vector.PersistentFlags().String("url", "", "Semantic-search vector database URL (overrides PGCQRS_SEMANTIC_SEARCH_STORE_URL)")
	vector.AddCommand(
		&cobra.Command{
			Use:   "up",
			Short: "Applies migrations to the semantic-search vector repository",
			RunE: func(cmd *cobra.Command, _ []string) error {
				dbURL, err := vectorDBURL(cmd)
				if err != nil {
					return err
				}
				return migrator.MigrateVector(cmd.Context(), dbURL)
			},
		},
		&cobra.Command{
			Use:   "down",
			Short: "Rolls back one migration from the semantic-search vector repository",
			RunE: func(cmd *cobra.Command, _ []string) error {
				dbURL, err := vectorDBURL(cmd)
				if err != nil {
					return err
				}
				return migrator.MigrateVectorDown(cmd.Context(), dbURL)
			},
		},
		&cobra.Command{
			Use:   "version",
			Short: "Reports the current migration version of the semantic-search vector repository",
			RunE: func(cmd *cobra.Command, _ []string) error {
				dbURL, err := vectorDBURL(cmd)
				if err != nil {
					return err
				}
				return migrator.MigrateVectorVersion(cmd.Context(), dbURL)
			},
		},
	)
	return vector
}

func primaryConfig(primaryStorageFile string) (migrator.Config, error) {
	cfg := migrator.Config{
		Storage: internal.Storage{},
	}
	if primaryStorageFile != "" {
		if err := files.ParseJSONFile(primaryStorageFile, &cfg); err != nil {
			return cfg, err
		}
	}
	if value := pkg.EnvOrDefault("PGCQRS_STORAGE_POSTGRES_URL", ""); value != "" {
		cfg.Storage.Primary.DatabaseURL = value
	}
	return cfg, nil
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
