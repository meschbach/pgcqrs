# Design

## Context

See proposal.md for motivation. The current CLI only supports listing operations. The storage layer uses PostgreSQL with foreign key relationships to `events_stream`. Some cascades exist (consumer_positions, consumer_locks) but are missing for `events` and `view_projection_names`.

## Goals / Non-Goals

**Goals:**
- Provide CLI commands to delete domains and streams with full cascade cleanup
- Expose deletion capability via gRPC Admin service for programmatic access
- Support dry-run mode to preview deletion impact
- Use option pattern in storage layer to allow future soft-delete extension
- Ensure database integrity via cascade foreign keys

**Non-Goals:**
- Implement soft deletes (deferred to future change)
- Add authentication/authorization to Admin service (deferred to future change)
- Implement deletion on memory transport (not used from CLI)
- Create HTTP/REST endpoints for deletion (gRPC only for now)

## Decisions

### 1. Single gRPC Admin service vs extending existing services

**Decision**: Create a new `Admin` gRPC service rather than extending `Command` or `Query` services.

**Rationale**: Administrative operations are conceptually distinct from data operations. Keeping them separate allows future authorization policies to be applied uniformly (e.g., admin-only access). The service follows the same pattern as `ConsumerPosition` and `ConsumerLock` services.

**Alternatives considered**:
- Extend `Command` service: Rejected because admin operations shouldn't be mixed with event submission
- Extend `Query` service: Rejected because deletion is a mutation, not a query

### 2. Delete options pattern vs separate methods

**Decision**: Use a single `DeleteOptions` struct passed to `DeleteDomain`/`DeleteStream` methods in the storage layer. `DeleteOptions` carries `DryRun`, and the storage layer branches on it to perform either a dry-run count or an actual delete. Fields can be added when needed (e.g., `RetainMetadata`, `CascadeTimeout`).

**Rationale**: Simpler API surface, easier to extend with additional options later. Keeping the option in the storage layer keeps the gRPC handler thin.

**Alternatives considered**:
- Separate `DryRunDeleteDomain`/`DryRunDeleteStream` methods: Rejected because it duplicates the interface and makes the gRPC handler more complex
- Variadic options pattern: Rejected because it's more complex than needed for a single boolean option today
- Include `Soft` field for future soft-delete: Rejected as YAGNI — soft delete is a non-goal; add fields when actually needed

### 3. Cascade enforcement at database level

**Decision**: Alter foreign key constraints in migration `000009` to add `ON DELETE CASCADE` to `events` and `view_projection_names` tables. The `consumer_positions` and `consumer_locks` tables already have CASCADE constraints.

**Rationale**: Database-level cascades are atomic, efficient, and prevent orphaned data even if the application has bugs. The migration completes the cascade chain by adding it to the two tables missing it.

**Alternatives considered**:
- Application-level cascade (delete dependent rows first): Rejected because it's slower, requires more code, and risks partial failures leaving orphaned data
- No cascade (require manual cleanup): Rejected because it violates the "delete all dependent data" requirement
- Alter all four tables: Rejected because two already have CASCADE; altering them would be redundant

### 4. CLI gRPC connectivity

**Decision**: Add `--grpc-host` flag to CLI (defaulting to `localhost:26001`) for admin operations, keeping existing `--host` flag for HTTP operations.

**Rationale**: The CLI currently uses HTTP for most operations. Admin operations require gRPC because the Admin service is gRPC-only. Separate flags allow different ports for HTTP and gRPC.

**Alternatives considered**:
- Reuse `--host` flag: Rejected because HTTP and gRPC use different ports, and conflating them would be confusing
- Add HTTP endpoints for admin: Rejected because it duplicates the API surface; gRPC is sufficient for admin operations

### 5. Three-state response status

**Decision**: Use enum status (`DELETED`, `DRY_RUN`, `NOT_FOUND`) in gRPC responses instead of boolean success/error.

**Rationale**: Makes the outcome explicit and allows the CLI to provide appropriate feedback. NOT_FOUND is not an error, so it shouldn't be an error response. This makes scripting easier (idempotent operations).

**Alternatives considered**:
- Boolean `ok` field: Rejected because it doesn't distinguish DRY_RUN from DELETED, and NOT_FOUND would need to be an error
- Separate RPCs for each outcome: Rejected because it complicates the interface
- Include UNKNOWN status: Rejected because all error cases should use gRPC error responses, not status codes

### 6. Dry-run implementation approach

**Decision**: Dry-run mode uses read-only COUNT queries to report what would be deleted, without executing any DELETE operations.

**Rationale**: COUNT queries are fast, read-only, and don't acquire locks or modify data. This approach is simpler and safer than transaction-based methods that would DELETE then ROLLBACK. The counts accurately reflect the number of rows that would be affected by the CASCADE delete.

**Implementation**: For dry-run, the storage layer executes SELECT COUNT(*) queries against events_stream and events tables to determine how many streams and events would be deleted. No DELETE statements are executed.

**Alternatives considered**:
- Transaction with DELETE then ROLLBACK: Rejected because it acquires locks, is slower, and adds complexity for no benefit
- Simulate CASCADE in application code: Rejected because it's complex and error-prone; database CASCADE is the source of truth
- Return no counts (just confirm existence): Rejected because operators need to understand the scope of deletion before executing

### 7. Confirmation prompt behavior

**Decision**: Stream deletion prompts by default, domain deletion does not. Stream deletion supports `--force` to skip prompts; domain deletion has no prompt mechanism.

**Rationale**: Domain deletion is a more deliberate action (the user typed the full command), so no prompt is needed. Stream deletion is more granular and prone to accidental invocation, so a prompt is safer. The `--dry-run` flag serves as the safety check for domain deletion. The `--force` flag is only applicable to stream deletion since domain deletion never prompts.

**Alternatives considered**:
- Prompt for both: Rejected per user preference
- No prompts for either: Rejected because stream deletion is too easy to invoke accidentally
- Add `--force` to domain deletion: Rejected because it's redundant when there's no prompt

### 8. Admin service port

**Decision**: Register the Admin service on the existing gRPC port (26001) alongside Command and Query services. Structure the code to allow moving Admin to a separate port in the future.

**Rationale**: Simpler deployment initially; avoids running multiple gRPC servers. The service is separated at the protocol level (different service name, different RPCs), so future port separation only requires running a second gRPC server instance with the same Admin service registration.

**Implementation**: Register `ipc.RegisterAdminServer` on the same gRPC server instance in `internal/service/grpc.go`. No separate listener or port configuration in this change.

**Alternatives considered**:
- Separate port from the start: Rejected as premature complexity; can be added later when auth requirements drive the need
- Separate gRPC server instance on same port: Rejected — no benefit over single server

### 9. Concurrent deletion

**Decision**: Concurrent deletion of the same domain or stream is explicitly undefined behavior. Deletion is an administrative operation expected to be rare; no concurrency control is implemented beyond what PostgreSQL provides naturally (row-level locks).

**Rationale**: Adding explicit concurrency handling (locking, queuing, retries) adds significant complexity for an operation that should be infrequent. Operators should coordinate manually if needed.

**Alternatives considered**:
- Document PostgreSQL behavior (first wins, second gets NOT_FOUND): Rejected as it exposes implementation details and may change
- Application-level mutex/locking: Rejected as over-engineering for a rare operation
- Queue and serialize deletions: Rejected as unnecessary complexity

### 10. Error handling

**Decision**: Business logic outcomes use the status enum (DELETED, DRY_RUN, NOT_FOUND). All infrastructure errors use standard gRPC status codes: UNAVAILABLE (DB connection), DEADLINE_EXCEEDED (timeout), INTERNAL (unexpected error), PERMISSION_DENIED (when auth is added).

**Rationale**: This is the idiomatic gRPC pattern — status enum for domain-level outcomes, gRPC codes for infrastructure failures. The CLI can surface gRPC errors to users while handling the three status codes explicitly.

**Alternatives considered**:
- Add ERROR status to enum: Rejected as it duplicates gRPC error handling and conflates business logic with infrastructure
- Define all error scenarios in spec: Rejected — gRPC standard codes are well-understood and sufficient

## Risks / Trade-offs

### Risk: Migration alters production schema

**Impact**: Migration `000009` alters foreign key constraints, which may require exclusive table locks in PostgreSQL.

**Mitigation**: Use `ALTER TABLE ... DROP CONSTRAINT` followed by `ALTER TABLE ... ADD CONSTRAINT` in a single transaction. Document that this should be run during low-traffic periods. Test in staging first.

### Risk: Accidental deletion in production

**Impact**: Operators could accidentally delete production data.

**Mitigation**:
- Domain deletion supports `--dry-run` to preview impact
- Stream deletion prompts by default
- Both commands report counts of deleted items
- Future: Add confirmation token or require typing the domain name

### Risk: No authorization on Admin service

**Impact**: Any gRPC client can delete domains and streams.

**Mitigation**: This is out of scope for this change. Future work will add authentication/authorization. For now, restrict gRPC port access at the network level.

### Risk: Cascade delete performance

**Impact**: Deleting a domain with many streams and events could be slow and lock tables.

**Mitigation**: PostgreSQL cascade deletes are efficient. For very large datasets, operators should use `--dry-run` first to understand the scope. Future optimization could batch deletes or use background jobs, but this is out of scope.

## Migration Plan

1. **Pre-migration**: Review migration script in staging environment
2. **Migration execution**: Run `migrator primary` which will execute migration `000009`
3. **Rollback**: Down migration `000009` restores original constraints (removes CASCADE)
4. **Verification**: Test deletion operations in staging before production rollout

**Note**: The migration is backward compatible — existing code continues to work. The CASCADE constraint only affects DELETE operations, which are new in this change.
