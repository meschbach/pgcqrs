// Package service implements the semantic-search store and query gRPC service.
//
// It owns server handlers, runtime wiring, local version notification, and gRPC status mapping.
// It does not define client wiring, vector domain types, storage backends, or schema migrations;
// use semanticsearch, vector, vectorpg, and the migrator command for those.
//
// # Mental Model
//
// [NewRuntime] selects a [RuntimeStore] and owns its lifecycle. [Runtime.Register] installs
// [NewStoreHandler] and [NewQueryHandler] on a gRPC server, sharing one [NotifierRegistry] so
// version waits observe local applies. [ErrorStatus] maps service and store failures to gRPC codes.
//
// See docs/semantic-search.md for activation and examples/semantic-search for a complete host.
//
// # Contracts
//
// Notifications are process-local. A [Runtime] gives both handlers the same [NotifierRegistry];
// handlers constructed directly must share one or version waits will not observe applies.
// [StoreHandler.ApplyMutations] does not deduplicate replays by event ID. A Search with
// timeout_ms == 0 never waits.
package service
