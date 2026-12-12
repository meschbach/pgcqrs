#!/bin/bash


set -e

# Mode A (and the memory leg) must run without the client endpoint override.
unset PGCQRS_SEMANTIC_SEARCH_SERVICE_URL

function should_skip() {
    local target=$1
    shift
    local skip
    for skip in "$@"; do
        if [ "$skip" = "$target" ]; then
            return 0
        fi
    done
    return 1
}

function run_all() {
    set -x
    go run ./examples/simple
    go run ./examples/bykind
    go run ./examples/query
    go run ./examples/queryInt
    go run ./examples/queryBatch
    go run ./examples/query2
    set +x
    if ! should_skip skip_watch "$@"; then
      set -x
      go run ./examples/watch
      set +x
    fi
    set -x
    go run ./examples/readme
    set +x
    if ! should_skip skip_views "$@"; then
      set -x
      go run ./examples/view-projection
      go run ./examples/view-projection-versioned
      go run ./examples/view-projection-watch
      set +x
    fi
    if ! should_skip skip_semantic_search "$@"; then
      set -x
      go run ./examples/semantic-search
      set +x
    fi
}

function run_semantic_search_override() {
    (
    export PGCQRS_SEMANTIC_SEARCH_SERVICE_URL="$1"
    set -x
    go run ./examples/semantic-search
    set +x
    )
}

echo
echo "Running examples with memory"
echo
export PGCQRS_SERVICE_TRANSPORT="memory"
export ENV="system_test.memory"
run_all skip_watch skip_views

echo
echo "Running examples with HTTP"
echo
export PGCQRS_SERVICE_TRANSPORT="http"
export ENV="system_test.http"
(
  export PGCQRS_SERVICE_URL=${PGCQRS_SERVICE_URL_HTTP:-http://localhost:9000}
  run_all skip_watch skip_views skip_semantic_search
)

echo
echo "Running examples with gRPC"
echo
(
: "${PGCQRS_SERVICE_URL_GRPC:=localhost:9001}"
export PGCQRS_SERVICE_URL="$PGCQRS_SERVICE_URL_GRPC"
export PGCQRS_SERVICE_TRANSPORT="grpc"
run_all skip_watch

# Mode B: override points at the same co-hosted gRPC listener.
run_semantic_search_override "$PGCQRS_SERVICE_URL_GRPC"
# Mode C: override points at the dedicated standalone listener.
run_semantic_search_override "${PGCQRS_SEMANTIC_SEARCH_SERVICE_URL_STANDALONE:-localhost:26003}"
)

echo
echo "Success!"
echo
