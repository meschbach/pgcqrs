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
// The vector store defaults to the in-memory backend so the example runs
// self-contained; set PGCQRS_VECTOR_POSTGRES_URL to target a VectorChord
// PostgreSQL (apply its schema first with ./dev.sh db-vector-dev or
// ./migrator vector).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/meschbach/pgcqrs/pkg/indexer"
	"github.com/meschbach/pgcqrs/pkg/indexer/embedding"
	embeddinggrpc "github.com/meschbach/pgcqrs/pkg/indexer/embedding/grpc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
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

// -- Toy encoder: deterministic bag-of-words hashing, so similarity tracks
// word overlap without any external embedding API. --

func embedText(text string, dimension int) []float32 {
	vector := make([]float32, dimension)
	for _, word := range strings.Fields(strings.ToLower(text)) {
		hasher := fnv.New32a()
		_, _ = hasher.Write([]byte(word))
		vector[hasher.Sum32()%uint32(dimension)] += 1
	}
	var norm float64
	for _, v := range vector {
		norm += float64(v) * float64(v)
	}
	if norm == 0 {
		return vector
	}
	norm = math.Sqrt(norm)
	for i := range vector {
		vector[i] = float32(float64(vector[i]) / norm)
	}
	return vector
}

// -- Incident events --

type IncidentCreated struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Detail  string `json:"detail"`
}

type IncidentUpdated struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Detail  string `json:"detail"`
}

type IncidentResolved struct {
	ID string `json:"id"`
}

// -- The plugin: projects incident state and emits embedding actions. --

// incidentPlugin projects incident state over the stream and provides
// pre-computed vectors from its two encoders.
type incidentPlugin struct {
	mu        sync.Mutex
	incidents map[string]IncidentCreated
}

func newIncidentPlugin() *incidentPlugin {
	return &incidentPlugin{incidents: make(map[string]IncidentCreated)}
}

func (p *incidentPlugin) Specification() embedding.Specification {
	return embedding.Specification{
		// The domain guard: this plugin only makes sense for its own domain.
		Domains: []string{domain},
		Kinds:   []string{"IncidentCreated", "IncidentUpdated", "IncidentResolved"},
	}
}

func (p *incidentPlugin) HandleEvent(_ context.Context, event embedding.Event) ([]embedding.EmbedAction, error) {
	switch event.Envelope.Kind {
	case "IncidentCreated":
		var created IncidentCreated
		if err := decode(event, &created); err != nil {
			return nil, err
		}
		p.mu.Lock()
		p.incidents[created.ID] = created
		p.mu.Unlock()

		// Two encoders, two dimensions, one event: the framework writes each
		// action to the dimension table matching the vector length.
		return []embedding.EmbedAction{
			embedding.AppendEmbedding{
				Encoder:  summaryEncoder,
				Identity: created.ID,
				Vector:   embedText(created.Summary, summaryDimension),
				Text:     created.Summary,
				Metadata: map[string]interface{}{"kind": "incident"},
			},
			embedding.AppendEmbedding{
				Encoder:  detailEncoder,
				Identity: created.ID,
				Vector:   embedText(created.Summary+" "+created.Detail, detailDimension),
				Text:     created.Detail,
				Metadata: map[string]interface{}{"kind": "incident"},
			},
		}, nil
	case "IncidentUpdated":
		var updated IncidentUpdated
		if err := decode(event, &updated); err != nil {
			return nil, err
		}
		p.mu.Lock()
		current := p.incidents[updated.ID]
		if updated.Summary != "" {
			current.Summary = updated.Summary
		}
		if updated.Detail != "" {
			current.Detail = updated.Detail
		}
		p.incidents[updated.ID] = current
		p.mu.Unlock()

		// Replace converges with Append under the single-current-embedding
		// model, scoped per encoder.
		return []embedding.EmbedAction{
			embedding.ReplaceEmbeddings{
				Encoder:  summaryEncoder,
				Identity: updated.ID,
				Vector:   embedText(current.Summary, summaryDimension),
				Text:     current.Summary,
				Metadata: map[string]interface{}{"kind": "incident"},
			},
			embedding.ReplaceEmbeddings{
				Encoder:  detailEncoder,
				Identity: updated.ID,
				Vector:   embedText(current.Summary+" "+current.Detail, detailDimension),
				Text:     current.Detail,
				Metadata: map[string]interface{}{"kind": "incident"},
			},
		}, nil
	case "IncidentResolved":
		var resolved IncidentResolved
		if err := decode(event, &resolved); err != nil {
			return nil, err
		}
		p.mu.Lock()
		delete(p.incidents, resolved.ID)
		p.mu.Unlock()

		// Identity-wide removal composes from one delete per encoder the
		// plugin uses.
		return []embedding.EmbedAction{
			embedding.DeleteEmbeddings{Encoder: summaryEncoder, Identity: resolved.ID},
			embedding.DeleteEmbeddings{Encoder: detailEncoder, Identity: resolved.ID},
		}, nil
	default:
		return nil, fmt.Errorf("unexpected kind %q", event.Envelope.Kind)
	}
}

func (p *incidentPlugin) EmbedQuery(_ context.Context, query string, encoderName string) ([]float32, error) {
	switch encoderName {
	case summaryEncoder:
		return embedText(query, summaryDimension), nil
	case detailEncoder:
		return embedText(query, detailDimension), nil
	default:
		return nil, fmt.Errorf("unknown encoder %q", encoderName)
	}
}

func decode(event embedding.Event, target interface{}) error {
	return json.Unmarshal(event.Body, target)
}

// -- Wiring --

func main() {
	ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
	defer done()

	plugin := newIncidentPlugin()
	store, closeStore := vectorStore(ctx)
	defer closeStore()

	cfg := v1.NewConfig().LoadEnv()
	switch cfg.TransportType {
	case v1.TransportTypeMemory:
		transport := v1.NewMemoryTransport()
		sys := v1.NewSystem(transport)
		run(ctx, sys, v1.NewMemoryWire(transport), plugin, store)
	case v1.TransportTypeGRPC:
		conn, err := grpc.NewClient(cfg.ServiceURL, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			panic(err)
		}
		defer func() { _ = conn.Close() }()
		sys := v1.NewSystem(v1.NewGrpcAdapter(conn))
		run(ctx, sys, v1.NewGrpcWire(conn), plugin, store)
	default:
		fmt.Printf("consumer locks require the memory or gRPC transport; %q has no lock wire\n", cfg.TransportType)
		os.Exit(1)
	}

	fmt.Println("Success")
}

// vectorStore picks the vector store backend: a real VectorChord PostgreSQL
// when PGCQRS_VECTOR_POSTGRES_URL is set (schema applied beforehand via
// ./migrator vector), or the in-memory backend for a self-contained run.
func vectorStore(ctx context.Context) (embedding.Store, func()) {
	dbURL := os.Getenv("PGCQRS_VECTOR_POSTGRES_URL")
	if dbURL == "" {
		fmt.Println("PGCQRS_VECTOR_POSTGRES_URL unset; using the in-memory vector store")
		return embedding.NewMemoryStore(), func() {}
	}

	// The repo's URL convention is scheme-less (mirroring
	// PGCQRS_STORAGE_POSTGRES_URL); pgxpool needs the scheme spelled out.
	if !strings.Contains(dbURL, "://") {
		dbURL = "postgres://" + dbURL
	}
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		panic(err)
	}
	fmt.Println("Using the VectorChord PostgreSQL vector store")
	return embedding.NewPostgresStore(pool), func() { pool.Close() }
}

// run wires the consumer loop and search service against the selected
// transport, submits a demonstration event stream, and serves searches.
func run[L indexer.Lock](ctx context.Context, sys *v1.System, wire indexer.Wire[L], plugin *incidentPlugin, store embedding.Store) {
	target := embedding.Index{Domain: domain, Stream: stream, Name: index}

	s, err := sys.Stream(ctx, domain, stream)
	if err != nil {
		panic(err)
	}

	// A warm-up event consumes ID 0: the memory transport's position 0 means
	// "no position recorded", so the tracked events need positive IDs. On the
	// gRPC transport event IDs start at 1 and the warm-up is harmless.
	if _, err := s.Submit(ctx, "Warmup", map[string]string{"purpose": "consume id zero"}); err != nil {
		panic(err)
	}

	created := []*v1.Submitted{
		s.MustSubmit(ctx, "IncidentCreated", IncidentCreated{ID: "inc-1", Summary: "authentication failure on login", Detail: "users cannot log in; token validation rejects valid credentials"}),
		s.MustSubmit(ctx, "IncidentCreated", IncidentCreated{ID: "inc-2", Summary: "database connection pool exhausted", Detail: "connection pool exhausted under load; queries queue and time out"}),
		s.MustSubmit(ctx, "IncidentCreated", IncidentCreated{ID: "inc-3", Summary: "network outage in region east", Detail: "packet loss between regions; retries amplify the failure"}),
	}
	s.MustSubmit(ctx, "IncidentUpdated", IncidentUpdated{ID: "inc-2", Summary: "database connection pool exhausted", Detail: "pool exhausted under load; queries queue and time out; failover planned"})
	s.MustSubmit(ctx, "IncidentResolved", IncidentResolved{ID: "inc-3"})
	lastEvent := latestEventID(created)

	// The consumer loop: the shared pump drives lock acquisition, position
	// resume, watch, and heartbeats; the embedding adapter dispatches to the
	// plugin and applies actions to the store.
	pump, err := embedding.NewPump(ctx, sys, wire, target, plugin, store, embedding.WithHolder("example-pod-1"))
	if err != nil {
		panic(err)
	}

	pumpCtx, pumpDone := context.WithCancel(ctx)
	defer pumpDone()
	runDone := make(chan error, 1)
	go func() { runDone <- pump.Run(pumpCtx) }()
	if err := pump.WaitForState(pumpCtx, indexer.PumpStateWatching); err != nil {
		panic(err)
	}

	// Wait for the index to catch up using the store's own lag reporting —
	// the per-index position record, uniform with the views projection
	// version.
	fmt.Printf("Waiting for the index to catch up to event %d\n", lastEvent)
	waitForPosition(ctx, store, target, lastEvent)

	// The optional gRPC search service, served in-process.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	searchServer := grpc.NewServer()
	embeddinggrpc.RegisterEmbeddingSearchServer(searchServer, embedding.NewSearchService(plugin, store))
	go func() { _ = searchServer.Serve(listener) }()
	defer searchServer.Stop()

	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		panic(err)
	}
	defer func() { _ = conn.Close() }()
	client := embeddinggrpc.NewEmbeddingSearchClient(conn)

	search(ctx, client, "authentication failure login", summaryEncoder, summaryDimension, 0)
	search(ctx, client, "connection pool exhausted timeout", detailEncoder, detailDimension, 0)
	search(ctx, client, "database", summaryEncoder, summaryDimension, 0.1)

	// Stopping the pump releases the lock cleanly; the pump exits with the
	// cancellation, which is the expected shutdown path.
	pumpDone()
	runErr := <-runDone
	if runErr != nil && ctx.Err() == nil && runErr.Error() != "context canceled" {
		panic(runErr)
	}
}

func search(ctx context.Context, client embeddinggrpc.EmbeddingSearchClient, query, encoder string, dimension int32, minScore float32) {
	fmt.Printf("\nSearching %q under %q (%dD)\n", query, encoder, dimension)
	var minScoreArg *float32
	if minScore > 0 {
		minScoreArg = &minScore
	}
	resp, err := client.Search(ctx, &embeddinggrpc.SearchRequest{
		Domain:    domain,
		Stream:    stream,
		Index:     index,
		Encoder:   encoder,
		Dimension: dimension,
		Query:     query,
		TopK:      3,
		MinScore:  minScoreArg,
	})
	if err != nil {
		panic(err)
	}
	for _, result := range resp.GetResults() {
		fmt.Printf("  identity=%s event=%d score=%.3f text=%q metadata=%s\n",
			result.GetIdentity(), result.GetEventId(), result.GetScore(), result.GetText(), string(result.GetMetadataJson()))
	}
	fmt.Printf("  lastIndexedEventID=%d\n", resp.GetLastIndexedEventId())
}

func latestEventID(submitted []*v1.Submitted) int64 {
	var max int64
	for _, sub := range submitted {
		if sub.ID > max {
			max = sub.ID
		}
	}
	return max
}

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
