// Package migrations provides embedded SQL migrations for the VectorChord database.
package migrations

import "embed"

// Vector is an embedded file system containing vector migrations.
//
//go:embed "vector/*.sql"
var Vector embed.FS
