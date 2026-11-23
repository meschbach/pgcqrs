package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/meschbach/pgcqrs/pkg/indexer/embedding"
)

// vectorStore picks the vector store backend: a real VectorChord PostgreSQL
// when PGCQRS_VECTOR_POSTGRES_URL is set (schema applied beforehand via
// ./migrator vector), or the in-memory backend for a self-contained run.
func vectorStore(ctx context.Context) (embedding.Store, func()) {
	dbURL := os.Getenv("PGCQRS_VECTOR_POSTGRES_URL")
	if dbURL == "" {
		fmt.Println("PGCQRS_VECTOR_POSTGRES_URL unset; using the in-memory vector store")
		return embedding.NewMemoryStore(), func() {}
	}

	// The repo's URL convention is scheme-less (mirroring
	// PGCQRS_STORAGE_POSTGRES_URL); pgxpool needs the scheme spelled out.
	if !strings.Contains(dbURL, "://") {
		dbURL = "postgres://" + dbURL
	}
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		panic(err)
	}
	fmt.Println("Using the VectorChord PostgreSQL vector store")
	return embedding.NewPostgresStore(pool), func() { pool.Close() }
}
