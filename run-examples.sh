#!/bin/bash


set -e

# Mode A (and the memory leg) must run without the client endpoint override.
unset PGCQRS_SEMANTIC_SEARCH_SERVICE_URL

function run_all() {
    local skip_watch=$1
    local skip_views=$2
    local skip_embed=$3

    set -x
    go run ./examples/simple
    go run ./examples/bykind
    go run ./examples/query
    go run ./examples/queryInt
    go run ./examples/queryBatch
    go run ./examples/query2
    set +x
    if [ "$skip_watch" != "no_watch" ]; then
      set -x
      go run ./examples/watch
      set +x
    fi
    set -x
    go run ./examples/readme
    set +x
    if [ "$skip_views" != "no_views" ]; then
      set -x
      go run ./examples/view-projection
      go run ./examples/view-projection-versioned
      go run ./examples/view-projection-watch
      set +x
    fi
    if [ "$skip_embed" != "no_embed" ]; then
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
run_all no_watch no_views run_embed

echo
echo "Running examples with HTTP"
echo
export PGCQRS_SERVICE_TRANSPORT="http"
export ENV="system_test.http"
(
  export PGCQRS_SERVICE_URL=${PGCQRS_SERVICE_URL_HTTP:-http://localhost:9000}
  run_all no_watch no_views no_embed
)

echo
echo "Running examples with gRPC"
echo
(
: "${PGCQRS_SERVICE_URL_GRPC:=localhost:9001}"
export PGCQRS_SERVICE_URL="$PGCQRS_SERVICE_URL_GRPC"
export PGCQRS_SERVICE_TRANSPORT="grpc"
run_all no_watch run_views run_embed

# Mode B: override points at the same co-hosted gRPC listener.
run_semantic_search_override "$PGCQRS_SERVICE_URL_GRPC"
# Mode C: override points at the dedicated standalone listener.
run_semantic_search_override "${PGCQRS_SEMANTIC_SEARCH_SERVICE_URL_STANDALONE:-localhost:26003}"
)

echo
echo "Success!"
echo
