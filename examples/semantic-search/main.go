// Command semantic-search demonstrates the default bring-your-own-worker flow:
// a declared-kind pump projects events into a semantic-search index, and a
// query client searches vectors through the same service endpoint. The
// PGCQRS_SERVICE_TRANSPORT / PGCQRS_SERVICE_URL variables select the pgcqrs
// transport; PGCQRS_SEMANTIC_SEARCH_SERVICE_URL, when set, overrides only the
// semantic-search endpoint. No vector store URL reaches this app.
package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/fnv1a"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

const (
	app              = "example.semantic-search"
	stream           = "incidents"
	indexName        = "semantic"
	encoderName      = "example-fnv1a"
	encoderDimension = 384
)

type incidentCreated struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
}

type incidentUpdated struct {
	ID     string `json:"id"`
	Detail string `json:"detail"`
}

type incidentResolved struct {
	ID string `json:"id"`
}

// incidentProjector projects incident events into the semantic-search index.
type incidentProjector struct {
	encoder *fnv1a.Encoder
}

// created indexes the searchable summary of a new incident.
func (p incidentProjector) created(
	_ context.Context, _ v1.Envelope, event *incidentCreated,
) (*vector.Mutations, error) {
	if event.ID == "" || event.Summary == "" {
		return nil, nil
	}
	return &vector.Mutations{Upserts: []vector.Upsert{
		p.upsert(event.ID, event.ID, event.Summary),
	}}, nil
}

// updated indexes the detail attached by an update.
func (p incidentProjector) updated(
	_ context.Context, _ v1.Envelope, event *incidentUpdated,
) (*vector.Mutations, error) {
	detail := strings.TrimSpace(event.Detail)
	if event.ID == "" || detail == "" {
		return nil, nil
	}
	return &vector.Mutations{Upserts: []vector.Upsert{
		p.upsert(event.ID+"/detail", event.ID, detail),
	}}, nil
}

// resolved deletes the summary and detail vectors for a resolved incident.
func (p incidentProjector) resolved(
	_ context.Context, _ v1.Envelope, event *incidentResolved,
) (*vector.Mutations, error) {
	if event.ID == "" {
		return nil, nil
	}
	encoding := vector.Encoding{Encoder: encoderName, Dimension: encoderDimension}
	return &vector.Mutations{Deletes: []vector.Delete{
		{Key: event.ID, Encoding: encoding},
		{Key: event.ID + "/detail", Encoding: encoding},
	}}, nil
}

func (p incidentProjector) upsert(key, id, text string) vector.Upsert {
	return vector.Upsert{
		Key:      key,
		Encoding: vector.Encoding{Encoder: encoderName, Dimension: encoderDimension},
		Vector:   p.encoder.Encode(text),
		Text:     text,
		Metadata: map[string]any{"kind": "incident", "id": id},
	}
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
	index := vector.Index{Domain: app, Stream: stream, Name: indexName}
	projector := incidentProjector{encoder: encoder}
	worker, err := semanticsearch.WithWorker(ctx, sys, index,
		semanticsearch.OnKind("IncidentCreated", projector.created),
		semanticsearch.OnKind("IncidentUpdated", projector.updated),
		semanticsearch.OnKind("IncidentResolved", projector.resolved),
	)
	if err != nil {
		panic(err)
	}
	defer worker.Close()
	if err := worker.WaitForState(ctx, indexer.PumpStateWatching); err != nil {
		panic(err)
	}
	query, err := semanticsearch.WithQuery(ctx, sys, index)
	if err != nil {
		panic(err)
	}
	defer query.Close()

	s, err := sys.Stream(ctx, app, stream)
	if err != nil {
		panic(err)
	}
	submissions := []*v1.Submitted{
		s.MustSubmit(ctx, "IncidentCreated", incidentCreated{
			ID: "inc-1", Summary: "authentication failure on login",
		}),
		s.MustSubmit(ctx, "IncidentCreated", incidentCreated{
			ID: "inc-2", Summary: "database connection pool exhausted",
		}),
		s.MustSubmit(ctx, "IncidentUpdated", incidentUpdated{
			ID: "inc-1", Detail: "login failure after password reset",
		}),
		s.MustSubmit(ctx, "IncidentResolved", incidentResolved{ID: "inc-2"}),
	}
	var lastEvent int64
	for _, submission := range submissions {
		if submission.ID > lastEvent {
			lastEvent = submission.ID
		}
	}

	queryText := "authentication failure login"
	results, err := query.Search(ctx, vector.Encoding{Encoder: encoderName, Dimension: encoderDimension},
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
