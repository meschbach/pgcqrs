package systest

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"strings"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	"github.com/meschbach/pgcqrs/pkg/indexer/embedding"
	embeddinggrpc "github.com/meschbach/pgcqrs/pkg/indexer/embedding/grpc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/require"
)

const (
	systestEncoder = "systest-encoder"
	// systestDimension must be one of the schema's dimension tables (384,
	// 768, 1024, 2560, 4096): the stores enforce the schema constraint.
	systestDimension = 384
)

// systestIncident is the event payload projected into the vector index.
type systestIncident struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
}

// hashWords is a toy deterministic encoder: each lowercased word hashes into
// one dimension slot, so similarity tracks word overlap and the test needs no
// external embedding API.
func hashWords(text string) []float32 {
	vector := make([]float32, systestDimension)
	for _, word := range strings.Fields(strings.ToLower(text)) {
		hasher := fnv.New32a()
		_, _ = hasher.Write([]byte(word))
		vector[hasher.Sum32()%systestDimension]++
	}
	return vector
}

// newEmbeddingPlugin builds the projection under test: one typed handler
// tagging every embedding with the run token, and one query encoder.
func newEmbeddingPlugin(domain, token string) embedding.Plugin {
	return embedding.NewPlugin(
		embedding.WithDomains(domain),
		embedding.OnKind("SystestIncidentCreated", func(_ context.Context, _ v1.Envelope, evt *systestIncident) ([]embedding.EmbedAction, error) {
			return []embedding.EmbedAction{
				embedding.AppendEmbedding{
					Encoder:  systestEncoder,
					Identity: evt.ID,
					Vector:   hashWords(evt.Summary),
					Text:     evt.Summary,
					Metadata: map[string]interface{}{"run": token},
				},
			}, nil
		}),
		embedding.OnEncoder(systestEncoder, func(_ context.Context, query string) ([]float32, error) {
			return hashWords(query), nil
		}),
	)
}

// waitForEmbeddingPosition blocks until the store's own position record — its
// record of the last processed event — reaches until. Before the pump's
// first write the index does not exist yet, so IndexNotFound is part of the
// normal catch-up window, not a failure.
func waitForEmbeddingPosition(ctx context.Context, t *testing.T, store embedding.Store, index embedding.Index, until int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		position, err := store.Position(ctx, index)
		if err == nil && position >= until {
			return
		}
		var notYet *embedding.IndexNotFoundError
		if err != nil && !errors.As(err, &notYet) {
			require.NoError(t, err)
		}
		if time.Now().After(deadline) {
			require.FailNowf(t, "index never caught up", "position %d, waiting for %d", position, until)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// searchThisRun queries the search service scoped to this run's token via a
// metadata predicate, so leftover data on a persistent stack cannot perturb
// the assertions.
func searchThisRun(ctx context.Context, t *testing.T, svc *embedding.SearchService, h *harness, query string) *embeddinggrpc.SearchResponse {
	t.Helper()
	predicates, err := json.Marshal(map[string]string{"run": h.streamName})
	require.NoError(t, err)
	resp, err := svc.Search(ctx, &embeddinggrpc.SearchRequest{
		Domain:         h.appName,
		Stream:         h.streamName,
		Index:          "systest",
		Encoder:        systestEncoder,
		Dimension:      systestDimension,
		Query:          query,
		TopK:           10,
		PredicatesJson: predicates,
	})
	require.NoError(t, err)
	return resp
}

// TestEmbeddingIndexerAcrossTransports exercises the embedding framework over
// the transport under test: one-call wiring acquires the consumer lock over
// the transport's lock wire, the watch drives dispatch into the typed
// handlers, the store's position record reflects processing, search returns
// this run's results ranked by similarity, and Close releases the lock so a
// second instance can take over the same index — the restart story.
func TestEmbeddingIndexerAcrossTransports(t *testing.T) {
	t.Parallel()
	skipHTTP(t)
	h := setupHarnessT(t)
	ctx := h.ctx
	token := h.streamName

	index := embedding.Index{Domain: h.appName, Stream: h.streamName, Name: "systest"}
	plugin := newEmbeddingPlugin(h.appName, token)
	store := embedding.NewMemoryStore()

	client, err := embedding.With(ctx, h.system, index, plugin, store)
	require.NoError(t, err)

	require.NoError(t, client.WaitForState(ctx, indexer.PumpStateWatching), "one-call wiring should reach watching over %s", h.system.Transport)

	var lastEvent int64
	for _, word := range []string{"alpha", "beta", "gamma"} {
		sub, err := h.stream.Submit(ctx, "SystestIncidentCreated", systestIncident{
			ID:      "inc-" + token + "-" + word,
			Summary: word + " incident",
		})
		require.NoError(t, err)
		if sub.ID > lastEvent {
			lastEvent = sub.ID
		}
	}
	waitForEmbeddingPosition(ctx, t, store, index, lastEvent)

	svc := embedding.NewSearchService(plugin, store)
	resp := searchThisRun(ctx, t, svc, h, "alpha")
	results := resp.GetResults()
	require.NotEmpty(t, results, "the predicate-scoped search should find this run's alpha incident")
	require.Equal(t, "inc-"+token+"-alpha", results[0].GetIdentity(), "results rank most-similar first")
	require.GreaterOrEqual(t, resp.GetLastIndexedEventId(), lastEvent, "search lag reporting covers the processed events")

	// Clean shutdown releases the consumer lock: a second instance takes over
	// the same index and resumes from the stored position.
	require.NoError(t, client.Close())
	require.NoError(t, client.LastError(), "cancellation is the clean shutdown path")

	resumeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resumed, err := embedding.With(resumeCtx, h.system, index, plugin, store)
	require.NoError(t, err)
	require.NoError(t, resumed.WaitForState(resumeCtx, indexer.PumpStateWatching), "the lock handoff should let a second instance take over")
	require.NoError(t, resumed.Close())
}
