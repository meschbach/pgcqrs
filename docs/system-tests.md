# System Tests (systest)

Operational notes for the `./systest` suite: what running it requires, what the transport matrix
covers, and which resume/handoff scenarios guard the consumer machinery. The suite is driven by
`./integration-tests.sh` (modes: `local`, `docked`) and mirrors CI.

## Required setup

The suite is a transport matrix: the same tests run against in-process, HTTP, and gRPC systems,
selected by environment variables.

| Variable               | Required | Notes                                                          |
|------------------------|----------|----------------------------------------------------------------|
| `PGCQRS_TEST_URL`      | yes      | Service URL; required even on the memory leg (asserted, unused) |
| `PGCQRS_TEST_APP_BASE` | yes      | Domain-name prefix; must be run-unique per invocation          |
| `PGCQRS_TEST_TRANSPORT`| no       | `memory`, `http`, or `grpc`; **unset means HTTP by design**     |

Per leg:

- **memory**: self-contained; no service needed, but the env vars above are still asserted.
- **http / gRPC**: a running service. Local: `./dev.sh services` (or `docker-compose up -d`),
  publishing HTTP on 26000 and gRPC on 26001. The driver gates on `GET /ops/readiness` returning
  a literal 200 (see `docs/operations.md` for what readiness does and does not prove).
- Driver tunables: `GO_TEST_TIMEOUT` (per-suite `go test --timeout`, default 5s),
  `INTEGRATION_RUN_COUNT` (set >1 to shake out flakes), `PGCQRS_TEST_DIAG_DIR` overrides the
  diagnostics root (default `run/test-diagnostics/`).

Manual leg invocation, matching what the driver exports:

```bash
PGCQRS_TEST_TRANSPORT=grpc PGCQRS_TEST_URL=localhost:26001 \
  PGCQRS_TEST_APP_BASE="systest-$(date +%s)-$$-" \
  go test -count=1 --timeout 60s ./systest/...
```

## Run-unique app base (isolation convention)

`integration-tests.sh` pins `PGCQRS_TEST_APP_BASE=systest-<epoch>-<pid>-` per invocation. This is
load-bearing, not cosmetic: the faker vocabulary used for generated domain names is small enough
that a constant base collides across runs on a persistent dev database, and a leftover domain from
a failed run pollutes exact-count assertions (the historical
`TestGRPCAdminDeleteDomainWithMultipleStreams` flake: expected 3 streams, found 8). Manual runs
should follow the same convention.

The accumulated corpus is intentional — leftover data gives realistic position-resume distances,
query planning, and lag behavior. It is not garbage to be cleaned; isolation comes from the
run-unique base, not from wiping the database. Resetting the docker volume is an operator choice
(trade-off: wall-clock creep as the corpus grows; reference numbers below), not a ritual.

## What each leg exercises

- **memory + gRPC** (tests calling `skipHTTP`): consumer locks (`WaitForLock`, keepalive bind /
  heartbeat-with-position / release), watches, view projections, and semantic search (declared-kind
  worker, pump/consumer lock, store/query RPCs, version waits). HTTP exposes neither view nor lock
  connectivity (`v1.ViewConnectivity`, `v1.LockConnectivity`) and the tests skip with that reason.
- **http**: the query/service surface only. A semantic-search query-only client can use
  `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` to reach a dedicated endpoint; worker clients are rejected
  because their pump still needs a pgcqrs memory/gRPC transport.
- Subpackages `systest/batchr2` and `systest/meta` cover their protocol surfaces across all legs.

## Client topologies and environment

The semantic-search suite exercises the same contract in three client topologies (see
`docs/semantic-search.md`):

| Mode | Service | Client endpoint | What it proves |
|------|---------|-----------------|----------------|
| A | pgcqrs co-hosted | default pgcqrs gRPC connection, no override | default co-hosted path |
| B | pgcqrs co-hosted | `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` pointed at the same co-hosted gRPC listener | override-first resolution and client-owned connection machinery only |
| C | standalone `semantic-search` container | `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` pointed at the dedicated listener (host port 26003 in the dev stack) | dedicated service path |

`integration-tests.sh` exports the transport variables below. Its docked run sets
`PGCQRS_SEMANTIC_SEARCH_SERVICE_URL=localhost:26003`, so it covers modes A, B, and C; the local run
leaves the override unset unless the caller supplies one:

| Variable | Used for | Notes |
|----------|----------|-------|
| `PGCQRS_TEST_TRANSPORT` | System-test legs | `memory`, `http`, or `grpc`; unset means HTTP |
| `PGCQRS_TEST_URL` | System-test legs | Service URL (pgcqrs gRPC for the grpc leg) |
| `PGCQRS_TEST_APP_BASE` | System-test legs | Run-unique domain prefix |
| `PGCQRS_SERVICE_TRANSPORT` | Example legs | `memory`, `http`, or `grpc` |
| `PGCQRS_SERVICE_URL` | Example legs | pgcqrs endpoint; still required with a semantic-search override |
| `PGCQRS_SEMANTIC_SEARCH_SERVICE_URL` | Example modes B/C | Client-only override, resolved before feature lookup; never a vector-store DSN |

For example, with a co-hosted pgcqrs listener on 26001 and the standalone container on 26003:

```bash
PGCQRS_SERVICE_TRANSPORT=grpc PGCQRS_SERVICE_URL=localhost:26001 \
  PGCQRS_SEMANTIC_SEARCH_SERVICE_URL=localhost:26003 \
  go run ./examples/semantic-search
```

`./dev.sh examples` / `./run-examples.sh` run memory, A, B, and C; no example process receives a
vector-store URL.

## Resume and handoff scenarios

The consumer machinery's restart story is exercised at two layers.

Foundation (`systest/lock_grpc_test.go`, `systest/position_grpc_test.go`):

- `WaitForLock` blocks until released; a second consumer takes over after release.
- KeepAlive bind establishes the lock context; first heartbeat validates the holder; release
  without heartbeat; unauthorized release rejected; messages before bind rejected.
- Heartbeats carry the consumer position — the resume coordinate.
- Submit-with-lock and submit-with-expired-lock (ordering vs. lock ownership).
- Position set/get/list/delete semantics per consumer.

Framework layer:

- **Semantic search** (`systest/semantic_search_test.go`): the declared-kind worker matrix —
  lock acquisition, one event at a time through the pump, `ApplyMutations` (including `Skip`),
  position advance, version/status reads, predicate-scoped search, deterministic replay, and
  holder-label independence. The restart story closes a worker and lets a second instance take
  over the same index: the PGCQRS consumer lock is released on shutdown over each wire and the
  pump resumes from the stored consumer position, while the vector-store position is only version
  state. This leg also guards the shared-pump fixes from 2026-11-22 (deferred release on a canceled
  context and the gRPC keepalive stream bound to the acquiring context); handoff completes in tens
  of milliseconds rather than waiting out the lock TTL.
- **Views** (`systest/views_handoff_test.go`): the same handoff shape over the views pump —
  immediate takeover after `Close`, zero reprocessing on resume (the handler-dispatch count is
  asserted), which serves as the regression gate for the shared-pump fixes over the views path.
  State continuity is asserted over gRPC only: the views memory backend builds a fresh
  in-process store per client (`client_memory.go`), so a restart with a persistent transport
  yields an empty projection there by construction — the dev-only trade-off for a backend whose
  transport, store, and process die together in a real restart. Production state continuity is
  the server-side store's claim, and the gRPC subtest holds it to that (entity readable at the
  writing event's version).
- **Views** (`systest/views_recovery_test.go`): documents handler-error behavior — a failing
  handler stops projection processing rather than silently skipping events. Production owners
  should know handler bugs surface as a stopped pump, not data loss.

## Diagnostics and flake hunting

- Per-run artifacts land in `run/test-diagnostics/<run-id>/` (see `docs/operations.md` for the
  inventory and CI archival).
- Failing legs dump a console tail (`FAIL_TAIL_LINES`) and goroutine dumps before the driver
  reports the verdict.
- For order- or timing-dependent suspicions, rerun with `INTEGRATION_RUN_COUNT=3` and compare
  per-leg wall clocks (see the corpus trade-off above).

Reference wall clocks on a dev corpus of a few hundred accumulated domains (2026-11-22, with both
framework handoff legs in the suite): memory 1.5-1.7s, gRPC 1.75-2.2s per suite run. A creeping
number is data for the reset decision, not an automatic failure.
