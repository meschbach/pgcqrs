// Package host wires the semantic-search store and query services to a vector
// store. It is shared by the pgcqrs co-host and the standalone service; neither
// topology needs an upstream PGCQRS connection.
package host
