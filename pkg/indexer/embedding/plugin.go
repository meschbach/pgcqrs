package embedding

import (
	"context"
)

// Specification declares which events the plugin is interested in.
type Specification struct {
	// Domains is a dispatch guard, not a fan-out: the framework never spawns
	// pumps across domains itself — the host's binary decides which partitions
	// to run — so when a non-empty domain list is declared, the indexer skips
	// (does not dispatch) events from partitions outside the list, protecting
	// a plugin from being wired to a partition it did not ask for. An empty
	// list matches every domain the host runs the pump for.
	Domains []string
	// Kinds selects which events are dispatched to the plugin: the indexer
	// registers one query handler per declared kind. Only declared kinds reach
	// HandleEvent.
	Kinds []string
}

// Plugin is the extension point for building an embedding indexer. The host
// binary implements it and compiles the framework around it.
type Plugin interface {
	// Specification declares event interest: the kinds that drive dispatch,
	// and the domains guarding it.
	Specification() Specification
	// HandleEvent processes a single event, in stream order, one at a time.
	// The plugin maintains its own projection state; replay from the consumer
	// position rebuilds it. The returned actions are the plugin's vocabulary
	// for what changed; the originating event's ID travels separately.
	//
	// Error semantics follow indexer.HandlerError: returning a recoverable
	// error (e.g. *indexer.RecoverableError) releases the lock and resumes
	// from the stored position after backoff; any other error fails the pump.
	// The framework never skips a failed event.
	HandleEvent(ctx context.Context, event Event) ([]EmbedAction, error)
	// EmbedQuery embeds search query text using the named encoder. The search
	// handler calls this to embed incoming queries; the framework keeps no
	// encoder registry of its own.
	EmbedQuery(ctx context.Context, query string, encoderName string) ([]float32, error)
}
