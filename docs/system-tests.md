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
  heartbeat-with-position / release), watches, view projections, and the embedding indexer.
  HTTP exposes neither view nor lock connectivity (`v1.ViewConnectivity`, `v1.LockConnectivity`)
  and the tests skip with that reason.
- **http**: the query/service surface only.
- Subpackages `systest/batchr2` and `systest/meta` cover their protocol surfaces across all legs.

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

- **Embedding** (`systest/embedding_test.go`): the indexer's full matrix — one-call wiring, typed
  dispatch, store-position catch-up, predicate-scoped search, then the restart story: `Close` and
  a second instance takes over the same index (lock released on shutdown over each wire, resuming
  from the stored consumer position). This leg found two real defects on its first run
  (2026-11-22): the pump's deferred release ran on the already-canceled shutdown context, and the
  gRPC keepalive stream was bound to the acquiring context so cancellation tore it down before the
  release landed — every gRPC indexer shutdown left its successor blocked up to the 30s TTL.
  Both are fixed; this leg is their regression gate (handoff completes in tens of milliseconds).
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
