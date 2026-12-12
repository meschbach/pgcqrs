# Proposal

## Why

The pgcqrs CLI currently only supports listing domains and streams but provides no way to remove them. Operators managing production clusters have no mechanism to clean up obsolete test data, remove decommissioned applications, or reclaim storage. Hard deletes via direct database access bypass application logic and risk leaving orphaned data in dependent tables.

## What Changes

- Add capability to delete an entire domain (app) with automatic cascade cleanup of all dependent data
- Add capability to delete an individual stream within a domain with automatic cascade cleanup
- Support preview mode to report what would be deleted without performing the operation
- Return structured status outcomes: DELETED, DRY_RUN, and NOT_FOUND (not-found is not an error)
- Add CLI commands for domain and stream deletion with appropriate confirmation behavior
- Ensure database integrity via cascade foreign keys on all dependent tables

## Capabilities

### New Capabilities

- `domain-stream-deletion`: Administrative capability to delete domains (apps) and individual streams with full cascade cleanup of events, consumer positions, consumer locks, and view projections. Supports dry-run preview and returns structured status outcomes.

### Modified Capabilities

None. This introduces new administrative functionality without altering existing capabilities.

## Impact

**Database**: Schema changes to enforce cascade deletion on dependent tables. The migration is backward compatible — existing application code continues to work unchanged. The CASCADE constraint adds new DELETE behavior (automatic cleanup of dependent rows) but does not alter existing INSERT, UPDATE, or SELECT operations.

**API**: New administrative endpoints for deletion operations. Authentication and authorization are out of scope for this change but the design should accommodate future security controls.

**CLI**: New subcommands under `apps` and `streams` command groups. The CLI currently uses HTTP transport for most operations; this change introduces a new transport connectivity for admin operations.

**Storage layer**: New deletion methods on the storage abstraction. The memory transport implementation is skipped as it's not used from the CLI.

**Future extensibility**: The interface design should allow for soft-delete functionality in the future without breaking the API.
