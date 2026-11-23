// Package embedding provides a framework for building semantic-search indexers
// over pgcqrs streams.
//
// A host binary compiles the framework with its Plugin: the plugin declares
// which event kinds it wants (Specification), receives events in stream order
// (HandleEvent), and returns pre-computed embedding actions naming the encoder
// that produced each vector. NewPlugin builds a Plugin from typed OnKind and
// OnEncoder registrations so the kind list derives from the handlers; the
// Plugin interface remains the low-level escape hatch. The framework applies
// those actions to a vector store — PostgreSQL with the VectorChord extension,
// or any Store implementation — following the views framework's current-state
// model: one current embedding per (index, encoder, identity), atomic
// latest-wins writes, immediate deletes, no tombstones or vacuum.
//
// # Consumer loop
//
// The event processing loop rides the shared pkg/indexer pump foundation: the
// embedding Indexer adapter implements indexer.Indexer, and the pump acquires
// the consumer lock (WaitForLock), resumes from the stored position, watches
// the stream via query2, deduplicates already-processed events, and heartbeats
// the position. With wires the pump against a system in one call — resolving
// the consumer-lock wire from the transport's declared lock connectivity —
// and returns the lifecycle client; NewPump remains for hosts assembling
// their own loop. The consumer name — the lock partition and position key — is
// derived deterministically from the {domain, stream, index} triple, so two
// instances of the same index never process concurrently and restarts resume
// the same position; the holder identity merely labels which instance holds
// the lock. Plugin errors control pump behavior through indexer.HandlerError
// semantics: recoverable errors release the lock, back off, and re-acquire;
// any other error fails the pump.
//
// # Schema
//
// The framework owns the vector database schema via embedded SQL migrations
// (the ./migrator vector subcommand, or MigrateVectorDB for in-module
// callers). Vectors are stored in per-dimension tables for 384, 768, 1024,
// 2560, and 4096 dimensions; the physical schema constrains which encoders can
// be stored. Multiple encoders may serve one index concurrently, and multiple
// indexer instances may share one vector database: data is partitioned by the
// {domain, stream, index, encoder} tuple.
//
// # Search
//
// The host may embed an optional gRPC search service alongside its indexer.
// Search requests target one index, name the encoder and its dimension, and
// are embedded by the plugin (EmbedQuery). Results carry the event ID that
// produced each embedding and the index's last processed event ID, so clients
// judge staleness the same way views clients do.
//
// See the examples/ directory for a complete working indexer.
package embedding
