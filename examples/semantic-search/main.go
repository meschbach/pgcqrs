// Command semantic-search demonstrates the embedding indexer framework: a
// plugin projecting incident events into a vector index, the consumer loop on
// the shared pump, and the optional gRPC search service — all wired into one
// binary.
//
// The plugin maintains its own projection state (incident summaries) and
// provides pre-computed vectors from two toy encoders: "summary-encoder" at
// 384 dimensions and "detail-encoder" at 1024 dimensions, demonstrating
// multiple encoders serving one index concurrently. A real deployment would
// call an embedding API from the plugin instead of the toy hash encoder.
//
// In production the responsibilities split, and this example marks the seams:
//
//   - Event producers — the host's application submits incident events to the
//     stream. The example seeds them itself (seedDemoData) for a
//     self-contained run; an indexer binary never submits.
//   - Indexer host — this binary's actual job: compile the framework with its
//     plugin, run the consumer loop via embedding.With, and optionally serve
//     search.
//   - Operator — applies the vector schema once per deployment
//     (./migrator vector); the framework owns all schema DDL.
//   - Search clients — remote callers query the optional gRPC service; the
//     host process can also call it directly, as below.
//
// The vector store defaults to the in-memory backend so the example runs
// self-contained; set PGCQRS_VECTOR_POSTGRES_URL to target a VectorChord
// PostgreSQL (apply its schema first with ./dev.sh db-vector-dev or
// ./migrator vector).
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	"github.com/meschbach/pgcqrs/pkg/indexer/embedding"
	embeddinggrpc "github.com/meschbach/pgcqrs/pkg/indexer/embedding/grpc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

const (
	app    = "example.semantic-search"
	stream = "incidents"
	domain = app
	index  = "semantic"

	summaryEncoder = "summary-encoder"
	detailEncoder  = "detail-encoder"

	summaryDimension = 384
	detailDimension  = 1024
)

func printSearch(resp *embeddinggrpc.SearchResponse, query, encoder string, dimension int32) {
	fmt.Printf("\nSearching %q under %q (%dD)\n", query, encoder, dimension)
	for _, result := range resp.GetResults() {
		fmt.Printf("  identity=%s event=%d score=%.3f text=%q metadata=%s\n",
			result.GetIdentity(), result.GetEventId(), result.GetScore(), result.GetText(), string(result.GetMetadataJson()))
	}
	fmt.Printf("  lastIndexedEventID=%d\n", resp.GetLastIndexedEventId())
}

func main() {
	ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
	defer done()

	cfg := v1.NewConfig().LoadEnv()
	sys, err := cfg.SystemFromConfig()
	if err != nil {
		panic(err)
	}
	defer sys.Close()

	// The plugin — the only framework-facing code a host writes: incident
	// events become embedding actions, search queries become vectors.
	plugin := newIncidentPlugin()
	store, closeStore := vectorStore(ctx)
	defer closeStore()

	target := embedding.Index{Domain: domain, Stream: stream, Name: index}

	// One call wires the consumer loop: the transport's lock connectivity
	// resolves the wire, the pump acquires the consumer lock, resumes from
	// the stored position, and watches the stream. This plus the plugin above
	// is the indexer host's whole runtime.
	client, err := embedding.With(ctx, sys, target, plugin, store, embedding.WithHolder("example-pod-1"))
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer client.Close()

	// Readiness: watching means the lock is held and the stream is being
	// consumed.
	if err := client.WaitForState(ctx, indexer.PumpStateWatching); err != nil {
		panic(err)
	}

	s, err := sys.Stream(ctx, domain, stream)
	if err != nil {
		panic(err)
	}

	// The producer stand-in: in production the host's application writes
	// these events from elsewhere.
	lastEvent := seedDemoData(ctx, s)

	// Wait for the index to catch up using the store's own lag reporting —
	// the per-index position record, uniform with the views projection
	// version.
	fmt.Printf("Waiting for the index to catch up to event %d\n", lastEvent)
	waitForPosition(ctx, store, target, lastEvent)

	// The search service: the host calls it directly here; register it on
	// any gRPC server for remote clients (see embedding.NewSearchService).
	svc := embedding.NewSearchService(plugin, store)

	printSearch(search(ctx, svc, "authentication failure login", summaryEncoder, summaryDimension, 0), "authentication failure login", summaryEncoder, summaryDimension)
	printSearch(search(ctx, svc, "connection pool exhausted timeout", detailEncoder, detailDimension, 0), "connection pool exhausted timeout", detailEncoder, detailDimension)
	printSearch(search(ctx, svc, "database", summaryEncoder, summaryDimension, 0.1), "database", summaryEncoder, summaryDimension)

	fmt.Println("Success")
}

// seedDemoData stands in for the event producers a real deployment already
// has — the host's application writes incidents to the stream, and the indexer
// binary only ever consumes them. It returns the highest submitted event ID so
// the demo can wait for the index to catch up.
func seedDemoData(ctx context.Context, s *v1.Stream) int64 {
	submitted := []*v1.Submitted{
		s.MustSubmit(ctx, "IncidentCreated", IncidentCreated{ID: "inc-1", Summary: "authentication failure on login", Detail: "users cannot log in; token validation rejects valid credentials"}),
		s.MustSubmit(ctx, "IncidentCreated", IncidentCreated{ID: "inc-2", Summary: "database connection pool exhausted", Detail: "connection pool exhausted under load; queries queue and time out"}),
		s.MustSubmit(ctx, "IncidentCreated", IncidentCreated{ID: "inc-3", Summary: "network outage in region east", Detail: "packet loss between regions; retries amplify the failure"}),
		s.MustSubmit(ctx, "IncidentUpdated", IncidentUpdated{ID: "inc-2", Summary: "database connection pool exhausted", Detail: "pool exhausted under load; queries queue and time out; failover planned"}),
		s.MustSubmit(ctx, "IncidentResolved", IncidentResolved{ID: "inc-3"}),
	}
	var lastEvent int64
	for _, sub := range submitted {
		if sub.ID > lastEvent {
			lastEvent = sub.ID
		}
	}
	return lastEvent
}

// waitForPosition blocks until the vector store's per-index position record —
// its own record of the last event the indexer processed — reaches until.
// This is demo synchronization so the searches below see fully indexed data;
// a production search client does not poll: the search response carries
// lastIndexedEventID for staleness instead.
func waitForPosition(ctx context.Context, store embedding.Store, target embedding.Index, until int64) {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		position, err := store.Position(ctx, target)
		if err == nil && position >= until {
			fmt.Printf("Index caught up: position %d\n", position)
			return
		}
		select {
		case <-ctx.Done():
			panic(ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	panic("index did not catch up in time")
}
