# Tasks

## 1. Database Migration

- [x] 1.1 Create migration file `migrations/primary/000009_cascade_delete.up.sql` that alters foreign key constraints on `events` and `view_projection_names` tables to add `ON DELETE CASCADE`, and verify the migration file syntax is correct
- [x] 1.2 Create down migration file `migrations/primary/000009_cascade_delete.down.sql` that restores original constraints without CASCADE, and verify it reverses the up migration
- [x] 1.3 Test migration in development environment using `migrator primary` and verify constraints are altered correctly by inspecting the database schema

## 2. Protocol Buffer Definitions

- [x] 2.1 Add `Admin` service definition to `pkg/ipc/query.proto` with `DeleteDomain` and `DeleteStream` RPCs, and verify the proto file compiles
- [x] 2.2 Define `DeleteDomainRequest`, `DeleteDomainResponse`, `DeleteStreamRequest`, `DeleteStreamResponse` messages with status enum (DELETED, DRY_RUN, NOT_FOUND) and count fields, and verify proto compilation succeeds
- [x] 2.3 Regenerate gRPC code using `./gen-grpc.sh` and verify new files are created without errors

## 3. Storage Layer Implementation

- [x] 3.1 Create `DeleteOptions` struct in `internal/service/storage/repository.go` (initially empty, fields added when needed) and verify the struct is accessible
- [x] 3.2 Implement `DeleteDomain` method on `Repository` that accepts context, domain name, and DeleteOptions, returns status and counts (streams, events), and verify it deletes all streams and dependent data via CASCADE. For dry-run mode, use SELECT COUNT(*) queries without executing DELETE.
- [x] 3.3 Implement `DeleteStream` method on `Repository` that accepts context, domain, stream name, and DeleteOptions, returns status and event count, and verify it deletes the stream and dependent data. For dry-run mode, use SELECT COUNT(*) queries without executing DELETE.
- [x] 3.4 Add unit tests for `DeleteDomain` and `DeleteStream` in `internal/service/storage/` using testcontainers, covering successful deletion, not-found cases, and dry-run mode, and verify all tests pass

## 4. gRPC Server Implementation

- [x] 4.1 Create `grpcAdmin` struct in `internal/service/grpcAdmin.go` following the pattern of `grpcQuery`, with references to Repository and ConsumerStore, and verify the file compiles
- [x] 4.2 Implement `DeleteDomain` RPC handler in `grpcAdmin` that calls Repository.DeleteDomain, handles dry_run flag, maps results to proto response with appropriate status, and verify the handler compiles
- [x] 4.3 Implement `DeleteStream` RPC handler in `grpcAdmin` that calls Repository.DeleteStream, handles dry_run flag, maps results to proto response, and verify the handler compiles
- [x] 4.4 Register Admin service in gRPC server setup in `internal/service/grpc.go` by calling `ipc.RegisterAdminServer`, and verify the server starts without errors
- [x] 4.5 Add unit tests for gRPC Admin handlers in `internal/service/grpcAdmin_test.go` using testcontainers, covering all three status outcomes, and verify all tests pass

## 5. CLI Implementation

- [x] 5.1 Add `--grpc-host` flag to CLI in `cmd/pgcqrs/main.go` (defaulting to `localhost:26001`) and gRPC client initialization for Admin service, and verify the CLI builds and shows the new flag in help
- [x] 5.2 Implement `pgcqrs apps delete <domain>` command with `--dry-run` flag, calling gRPC DeleteDomain, handling all three status outcomes, and verify the command works against a running service
- [x] 5.3 Implement `pgcqrs streams delete <domain> <stream>` command with `--dry-run` and `--force` flags, confirmation prompt (skipped with --force), calling gRPC DeleteStream, and verify the command works with and without confirmation
- [x] 5.4 Test CLI commands against development environment with various scenarios (existing domain, non-existent domain, dry-run, force), and verify all output messages match the spec

## 6. Integration Testing

- [x] 6.1 Create integration test in `systest/` directory that tests deletion operations via gRPC transport, covering domain deletion with cascade cleanup and stream deletion, and verify the test passes
- [x] 6.2 CLI command behavior verified by unit tests in `cmd/pgcqrs/main_test.go` using an injected fake admin client covering all three status outcomes, confirmation prompt, `--force`, `--dry-run`, and exact output messages matching the spec
- [x] 6.3 Run full test suite (`./dev.sh up`) to verify no regressions in existing functionality, and verify all tests pass including new deletion tests
