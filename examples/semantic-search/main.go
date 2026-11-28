// Command semantic-search demonstrates the default bring-your-own-worker flow:
// a declared-kind pump projects events into a semantic-search index, and a
// query client searches vectors through the same service endpoint. The
// PGCQRS_SERVICE_TRANSPORT / PGCQRS_SERVICE_URL variables select the pgcqrs
// transport; PGCQRS_SEMANTIC_SEARCH_SERVICE_URL, when set, overrides only the
// semantic-search endpoint. No vector store URL reaches this app.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/fnv1a"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

const (
	app              = "example.semantic-search"
	stream           = "incidents"
	indexName        = "semantic"
	encoderName      = "example-fnv1a"
	encoderDimension = 384
)

type incident struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Detail  string `json:"detail"`
}

func projectIncident(encoder *fnv1a.Encoder, envelope v1.Envelope, raw json.RawMessage) (*semanticsearch.Mutations, error) {
	var event incident
	if err := json.Unmarshal(raw, &event); err != nil {
		return nil, err
	}
	if event.ID == "" {
		return nil, nil
	}
	encoding := semanticsearch.Encoding{Encoder: encoderName, Dimension: encoderDimension}
	if envelope.Kind == "IncidentResolved" {
		return &semanticsearch.Mutations{Deletes: []semanticsearch.Delete{
			{Key: event.ID, Encoding: encoding},
			{Key: event.ID + "/detail", Encoding: encoding},
		}}, nil
	}
	if event.Summary == "" {
		return nil, nil
	}
	detail := strings.TrimSpace(event.Summary + " " + event.Detail)
	return &semanticsearch.Mutations{
		Upserts: []semanticsearch.Upsert{
			{
				Key:      event.ID,
				Encoding: encoding,
				Vector:   encoder.Encode(event.Summary),
				Text:     event.Summary,
				Metadata: map[string]any{"kind": "incident", "id": event.ID},
			},
			{
				Key:      event.ID + "/detail",
				Encoding: encoding,
				Vector:   encoder.Encode(detail),
				Text:     detail,
				Metadata: map[string]any{"kind": "incident", "id": event.ID},
			},
		},
		Deletes: []semanticsearch.Delete{{Key: "stale/" + event.ID, Encoding: encoding}},
	}, nil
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

	encoder, err := fnv1a.NewEncoder(encoderDimension)
	if err != nil {
		panic(err)
	}
	index := semanticsearch.Index{Domain: app, Stream: stream, Name: indexName}
	workerOpts := []semanticsearch.WorkerOption{
		semanticsearch.WithKinds("IncidentCreated", "IncidentUpdated", "IncidentResolved"),
		semanticsearch.WithHandler(func(_ context.Context, envelope v1.Envelope, raw json.RawMessage) (*semanticsearch.Mutations, error) {
			return projectIncident(encoder, envelope, raw)
		}),
	}
	queryOpts := []semanticsearch.QueryOption{}
	if cfg.TransportType == v1.TransportTypeMemory {
		store := semanticsearch.NewMemoryStore()
		workerOpts = append(workerOpts, semanticsearch.WithMemory(store))
		queryOpts = append(queryOpts, semanticsearch.WithMemory(store))
	}

	worker, err := semanticsearch.WithWorker(ctx, sys, index, workerOpts...)
	if err != nil {
		panic(err)
	}
	defer worker.Close()
	if err := worker.WaitForState(ctx, indexer.PumpStateWatching); err != nil {
		panic(err)
	}
	query, err := semanticsearch.WithQuery(ctx, sys, index, queryOpts...)
	if err != nil {
		panic(err)
	}
	defer query.Close()

	s, err := sys.Stream(ctx, app, stream)
	if err != nil {
		panic(err)
	}
	submissions := []*v1.Submitted{
		s.MustSubmit(ctx, "IncidentCreated", incident{ID: "inc-1", Summary: "authentication failure on login", Detail: "token validation rejects valid credentials"}),
		s.MustSubmit(ctx, "IncidentCreated", incident{ID: "inc-2", Summary: "database connection pool exhausted", Detail: "queries queue and time out"}),
		s.MustSubmit(ctx, "IncidentUpdated", incident{ID: "inc-1", Summary: "authentication failure after password reset", Detail: "login retries fail"}),
		s.MustSubmit(ctx, "IncidentResolved", incident{ID: "inc-2"}),
	}
	var lastEvent int64
	for _, submission := range submissions {
		if submission.ID > lastEvent {
			lastEvent = submission.ID
		}
	}

	queryText := "authentication failure login"
	results, err := query.Search(ctx, semanticsearch.Encoding{Encoder: encoderName, Dimension: encoderDimension},
		encoder.Encode(queryText), semanticsearch.TopK(3), semanticsearch.UntilIndexed(lastEvent, 5*time.Second))
	if err != nil {
		panic(err)
	}
	fmt.Printf("Searching %q: status=%s lastIndexedEventID=%d\n", queryText, results.Status, results.LastIndexedEventID)
	for _, result := range results.Results {
		fmt.Printf("  key=%s event=%d score=%.3f text=%q metadata=%v\n", result.Key, result.EventID, result.Score, result.Text, result.Metadata)
	}
	fmt.Println("Success")
}
