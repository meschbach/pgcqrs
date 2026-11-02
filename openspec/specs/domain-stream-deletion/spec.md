# Domain Stream Deletion Specification

## Purpose

Provides administrative capability to delete domains (apps) and individual streams with full cascade cleanup of all dependent data, supporting both immediate execution and dry-run preview modes.

## Requirements

### Requirement: Delete domain with cascade cleanup
The system SHALL delete an entire domain (app) and all its dependent data (streams, events, consumer positions, consumer locks, and view projections) when deletion is requested for a domain.

#### Scenario: Successful domain deletion
- **WHEN** deletion is requested for an existing domain name
- **THEN** the system deletes the domain and all streams, events, consumer positions, consumer locks, and view projections belonging to that domain, returning status DELETED with counts of deleted streams and events

#### Scenario: Domain not found
- **WHEN** deletion is requested for a non-existent domain name
- **THEN** the system returns status NOT_FOUND with zero counts

#### Scenario: Dry-run domain deletion
- **WHEN** deletion is requested with dry-run mode enabled for a domain
- **THEN** the system returns status DRY_RUN with counts of streams and events that would be deleted, without modifying any data

### Requirement: Delete stream with cascade cleanup
The system SHALL delete a single stream within a domain and all its dependent data (events, consumer positions, consumer locks, and view projections) when deletion is requested for a specific stream.

#### Scenario: Successful stream deletion
- **WHEN** deletion is requested for an existing domain and stream name
- **THEN** the system deletes the stream and all events, consumer positions, consumer locks, and view projections belonging to that stream, returning status DELETED with count of deleted events

#### Scenario: Stream not found
- **WHEN** deletion is requested for a non-existent domain or stream name
- **THEN** the system returns status NOT_FOUND with zero counts

#### Scenario: Dry-run stream deletion
- **WHEN** deletion is requested with dry-run mode enabled for a stream
- **THEN** the system returns status DRY_RUN with count of events that would be deleted, without modifying any data

### Requirement: Cascade foreign key constraints
The `events` and `view_projection_names` tables SHALL have ON DELETE CASCADE foreign key constraints to `events_stream`. The `consumer_positions` and `consumer_locks` tables already have these constraints and require no changes.

#### Scenario: Automatic cascade cleanup
- **WHEN** a row is deleted from `events_stream`
- **THEN** all dependent rows in `events`, `consumer_positions`, `consumer_locks`, and `view_projection_names` are automatically deleted by the database

### Requirement: CLI domain deletion command
The CLI SHALL provide a command to delete a domain with optional dry-run flag.

#### Scenario: CLI domain deletion without confirmation
- **WHEN** user runs the domain delete command
- **THEN** the CLI immediately deletes the domain and reports "Deleted domain '<domain>' (X streams, Y events)."

#### Scenario: CLI domain deletion dry-run
- **WHEN** user runs the domain delete command with --dry-run flag
- **THEN** the CLI reports "Would delete domain '<domain>' (X streams, Y events)." without deleting

#### Scenario: CLI domain not found
- **WHEN** user runs the domain delete command for a non-existent domain
- **THEN** the CLI reports "Domain '<domain>' not found." and exits with status 0

### Requirement: CLI stream deletion command
The CLI SHALL provide a command to delete a stream with optional dry-run and force flags, and confirmation prompt by default.

#### Scenario: CLI stream deletion with confirmation
- **WHEN** user runs the stream delete command
- **THEN** the CLI prompts "Delete stream '<domain>/<stream>'? (yes/no):", waits for confirmation, deletes the stream if confirmed, and reports "Deleted stream '<domain>/<stream>' (X events)."

#### Scenario: CLI stream deletion with force
- **WHEN** user runs the stream delete command with --force flag
- **THEN** the CLI skips confirmation, deletes the stream, and reports "Deleted stream '<domain>/<stream>' (X events)."

#### Scenario: CLI stream deletion dry-run
- **WHEN** user runs the stream delete command with --dry-run flag
- **THEN** the CLI reports "Would delete stream '<domain>/<stream>' (X events)." without deleting

#### Scenario: CLI stream not found
- **WHEN** user runs the stream delete command for a non-existent stream
- **THEN** the CLI reports "Stream '<domain>/<stream>' not found." and exits with status 0

### Requirement: Administrative deletion service
The system SHALL expose administrative deletion capability for programmatic access via gRPC. This capability is only supported on PostgreSQL storage; the memory transport does not implement deletion operations.

#### Scenario: Administrative service availability
- **WHEN** the service starts with PostgreSQL storage
- **THEN** administrative deletion operations are available and accessible via gRPC

#### Scenario: Memory transport limitation
- **WHEN** the system uses memory transport
- **THEN** deletion operations are not available and return an appropriate error
