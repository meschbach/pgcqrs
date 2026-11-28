// Package migrations provides embedded SQL migrations for the VectorChord
// database owned by the semantic-search service.
package migrations

import "embed"

// Vector is the embedded file system containing the vector migration set. One
// set is applied per vector database so schema_migrations cannot collide with
// the pgcqrs primary database.
//
//go:embed "vector/*.sql"
var Vector embed.FS
