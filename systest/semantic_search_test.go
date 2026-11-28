package systest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/fnv1a"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	semKind        = "SemanticIncidentCreated"
	semEncoderName = "systest-fnv1a"
	semDimension   = 384
	semServiceEnv  = "PGCQRS_SEMANTIC_SEARCH_SERVICE_URL"
)

var semClientLock sync.Mutex

type semIncident struct {
	ID   string   `json:"id"`
	Text string   `json:"text"`
	Tags []string `json:"tags,omitempty"`
	Team string   `json:"team,omitempty"`
}

type semFailingStore struct {
	semanticsearch.Store
	mu       sync.Mutex
	failNext int
	calls    int
}

func (s *semFailingStore) Apply(ctx context.Context, index semanticsearch.Index, eventID int64, mutations *semanticsearch.Mutations) error {
	s.mu.Lock()
	shouldFail := s.failNext > 0
	if shouldFail {
		s.failNext--
	}
	s.calls++
	s.mu.Unlock()
	if shouldFail {
		return &indexer.RecoverableError{Err: errors.New("semantic-search store unavailable")}
	}
	return s.Store.Apply(ctx, index, eventID, mutations)
}

func (s *semFailingStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// pinSemanticServiceURL serializes client construction while the process-wide
// endpoint override is pinned; client construction is the only place it is read.
func pinSemanticServiceURL(t *testing.T, value string) {
	t.Helper()
	semClientLock.Lock()
	t.Cleanup(func() { semClientLock.Unlock() })
	previous, present := os.LookupEnv(semServiceEnv)
	if value == "" {
		require.NoError(t, os.Unsetenv(semServiceEnv))
	} else {
		require.NoError(t, os.Setenv(semServiceEnv, value))
	}
	t.Cleanup(func() {
		if present {
			require.NoError(t, os.Setenv(semServiceEnv, previous))
			return
		}
		require.NoError(t, os.Unsetenv(semServiceEnv))
	})
}

func semTestIndex(h *harness, name string) semanticsearch.Index {
	return semanticsearch.Index{Domain: h.appName, Stream: h.streamName, Name: name}
}

func semEncoding() semanticsearch.Encoding {
	return semanticsearch.Encoding{Encoder: semEncoderName, Dimension: semDimension}
}

func semEncoder(t *testing.T) *fnv1a.Encoder {
	t.Helper()
	encoder, err := fnv1a.NewEncoder(semDimension)
	require.NoError(t, err)
	return encoder
}

func semMutations(
	encoder *fnv1a.Encoder, token string, envelope v1.Envelope, raw json.RawMessage,
) (*semanticsearch.Mutations, error) {
	var event semIncident
	if err := json.Unmarshal(raw, &event); err != nil {
		return nil, err
	}
	if event.ID == "" || event.Text == "" {
		return nil, nil
	}
	encoding := semEncoding()
	detail := event.Text + " detail"
	metadata := map[string]any{
		"run": token, "event_id": envelope.ID, "tags": event.Tags, "owner": map[string]any{"team": event.Team},
	}
	return &semanticsearch.Mutations{
		Upserts: []semanticsearch.Upsert{
			{Key: event.ID, Encoding: encoding, Vector: encoder.Encode(event.Text), Text: event.Text, Metadata: metadata},
			{Key: event.ID + "/detail", Encoding: encoding, Vector: encoder.Encode(detail), Text: detail, Metadata: metadata},
		},
		Deletes: []semanticsearch.Delete{{Key: "stale/" + event.ID, Encoding: encoding}},
	}, nil
}

func semProjector(t *testing.T, token string) semanticsearch.EventHandler {
	t.Helper()
	encoder := semEncoder(t)
	return func(_ context.Context, envelope v1.Envelope, raw json.RawMessage) (*semanticsearch.Mutations, error) {
		return semMutations(encoder, token, envelope, raw)
	}
}

func semCountingHandler(handler semanticsearch.EventHandler, calls *atomic.Int64) semanticsearch.EventHandler {
	return func(ctx context.Context, envelope v1.Envelope, raw json.RawMessage) (*semanticsearch.Mutations, error) {
		calls.Add(1)
		return handler(ctx, envelope, raw)
	}
}

func semSubmit(ctx context.Context, t *testing.T, h *harness, texts ...string) []*v1.Submitted {
	t.Helper()
	submitted := make([]*v1.Submitted, 0, len(texts))
	for _, text := range texts {
		sub, err := h.stream.Submit(ctx, semKind, semIncident{
			ID:   h.streamName + "-" + text,
			Text: text + " incident",
			Tags: []string{"blue"},
			Team: "ops",
		})
		require.NoError(t, err)
		submitted = append(submitted, sub)
	}
	return submitted
}

func semSubmitUnwatched(ctx context.Context, t *testing.T, h *harness) *v1.Submitted {
	t.Helper()
	sub, err := h.stream.Submit(ctx, "SemanticUnwatched", semIncident{ID: h.streamName + "-ignored", Text: "ignored incident"})
	require.NoError(t, err)
	return sub
}

func semLastID(submissions []*v1.Submitted) int64 {
	var last int64
	for _, submission := range submissions {
		if submission.ID > last {
			last = submission.ID
		}
	}
	return last
}

func semVersion(ctx context.Context, t *testing.T, query semanticsearch.QueryClient) int64 {
	t.Helper()
	version, err := query.Version(ctx)
	var missing *semanticsearch.IndexNotFoundError
	if errors.As(err, &missing) {
		return 0
	}
	require.NoError(t, err)
	return version
}

func semAwaitVersion(ctx context.Context, t *testing.T, query semanticsearch.QueryClient, target int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		if semVersion(ctx, t, query) >= target {
			return
		}
		select {
		case <-ctx.Done():
			require.FailNowf(t, "semantic-search index never caught up", "waiting for event %d", target)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func semAwaitWorkerState(ctx context.Context, t *testing.T, worker semanticsearch.WorkerClient, target indexer.PumpState) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		if worker.State() == target {
			return
		}
		select {
		case <-ctx.Done():
			require.FailNowf(t, "worker did not reach pump state", "target=%s current=%s", target, worker.State())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func semAwaitHandlerCalls(ctx context.Context, t *testing.T, calls *atomic.Int64, target int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		if calls.Load() >= target {
			return
		}
		select {
		case <-ctx.Done():
			require.FailNowf(t, "handler was not redelivered the event", "waiting for %d calls", target)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func semAssertRanking(ctx context.Context, t *testing.T, query semanticsearch.QueryClient, targetID int64) {
	t.Helper()
	queryVector := semEncoder(t).Encode("alpha incident")
	results, err := query.Search(ctx, semEncoding(), queryVector,
		semanticsearch.TopK(6), semanticsearch.UntilIndexed(targetID, 5*time.Second))
	require.NoError(t, err)
	require.NotEmpty(t, results.Results)
	assert.Equal(t, semanticsearch.StatusOK, results.Status)
	assert.Contains(t, results.Results[0].Key, "alpha")
	assert.Greater(t, results.Results[0].Score, float32(0.9))
	assert.GreaterOrEqual(t, results.LastIndexedEventID, targetID)

	narrow, err := query.Search(ctx, semEncoding(), queryVector,
		semanticsearch.TopK(6), semanticsearch.MinScore(0.9), semanticsearch.UntilIndexed(targetID, 0))
	require.NoError(t, err)
	require.Len(t, narrow.Results, 1, "min_score should filter weaker cosine matches")
	assert.Contains(t, narrow.Results[0].Key, "alpha")
}

func semAssertStatusesAndErrors(
	ctx context.Context, t *testing.T, query semanticsearch.QueryClient, targetID, futureID int64, remote bool,
) {
	t.Helper()
	queryVector := semEncoder(t).Encode("alpha incident")
	stale, err := query.Search(ctx, semEncoding(), queryVector, semanticsearch.After(futureID))
	require.NoError(t, err)
	assert.Equal(t, semanticsearch.StatusStale, stale.Status)

	timeout, err := query.Search(ctx, semEncoding(), queryVector, semanticsearch.UntilIndexed(futureID, 0))
	require.NoError(t, err)
	assert.Equal(t, semanticsearch.StatusTimeout, timeout.Status)

	var missing *semanticsearch.EncodingNotFoundError
	_, err = query.Search(ctx, semanticsearch.Encoding{Encoder: "systest-absent", Dimension: semDimension}, queryVector)
	require.ErrorAs(t, err, &missing)

	if remote {
		var validation *semanticsearch.ValidationError
		_, err = query.Search(ctx, semEncoding(), queryVector, semanticsearch.Predicates(map[string]any{"bad": func() {}}))
		require.ErrorAs(t, err, &validation)
	} else {
		invalid, err := query.Search(ctx, semEncoding(), queryVector, semanticsearch.Predicates(map[string]any{"bad": func() {}}))
		require.NoError(t, err)
		assert.Empty(t, invalid.Results)
	}
	assert.GreaterOrEqual(t, semVersion(ctx, t, query), targetID)
}

func semAssertPredicates(ctx context.Context, t *testing.T, query semanticsearch.QueryClient, token string, targetID int64) {
	t.Helper()
	queryVector := semEncoder(t).Encode("alpha incident")
	matching, err := query.Search(ctx, semEncoding(), queryVector,
		semanticsearch.Predicates(map[string]any{
			"run": token, "owner": map[string]any{"team": "ops"}, "tags": []any{"blue"},
		}),
		semanticsearch.UntilIndexed(targetID, 0))
	require.NoError(t, err)
	require.NotEmpty(t, matching.Results)

	mismatch, err := query.Search(ctx, semEncoding(), queryVector,
		semanticsearch.Predicates(map[string]any{"tags": []any{"purple"}}),
		semanticsearch.UntilIndexed(targetID, 0))
	require.NoError(t, err)
	assert.Empty(t, mismatch.Results)
}

func semAssertReplayAndInvalidApply(
	ctx context.Context, t *testing.T, h *harness, worker semanticsearch.WorkerClient,
	query semanticsearch.QueryClient, eventID int64,
) {
	t.Helper()
	raw, err := json.Marshal(semIncident{ID: h.streamName + "-alpha", Text: "alpha incident", Tags: []string{"blue"}, Team: "ops"})
	require.NoError(t, err)
	mutations, err := semMutations(semEncoder(t), h.streamName, v1.Envelope{ID: eventID, Kind: semKind}, raw)
	require.NoError(t, err)
	require.NotNil(t, mutations)
	before, err := query.Search(ctx, semEncoding(), semEncoder(t).Encode("alpha incident"), semanticsearch.TopK(20))
	require.NoError(t, err)
	require.NoError(t, worker.Apply(ctx, eventID, mutations))
	require.NoError(t, worker.Apply(ctx, eventID, mutations))
	after, err := query.Search(ctx, semEncoding(), semEncoder(t).Encode("alpha incident"), semanticsearch.TopK(20))
	require.NoError(t, err)
	assert.Len(t, after.Results, len(before.Results), "deterministic replay converges under last-write-wins")
	assert.Equal(t, eventID, semVersion(ctx, t, query))

	var validation *semanticsearch.ValidationError
	err = worker.Apply(ctx, eventID+100, &semanticsearch.Mutations{Upserts: []semanticsearch.Upsert{
		{Key: "zero", Encoding: semEncoding(), Vector: make([]float32, semDimension)},
	}})
	require.ErrorAs(t, err, &validation)
	assert.Equal(t, eventID, semVersion(ctx, t, query), "an invalid apply must not advance the position")
}

func semProbeRemote(ctx context.Context, t *testing.T, query semanticsearch.QueryClient) {
	t.Helper()
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := query.Version(probeCtx)
	var missing *semanticsearch.IndexNotFoundError
	if err != nil && !errors.As(err, &missing) {
		t.Skipf("semantic-search service is unavailable: %v", err)
	}
}

func semRunRemoteFlow(t *testing.T, h *harness, name string, override bool) {
	t.Helper()
	ctx := h.ctx
	index := semTestIndex(h, name)
	query, err := semanticsearch.WithQuery(ctx, h.system, index)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, query.Close()) })
	semProbeRemote(ctx, t, query)

	var calls atomic.Int64
	worker, err := semanticsearch.WithWorker(ctx, h.system, index,
		semanticsearch.WithKinds(semKind),
		semanticsearch.WithHandler(semCountingHandler(semProjector(t, h.streamName), &calls)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })
	require.NoError(t, worker.WaitForState(ctx, indexer.PumpStateWatching))

	submitted := semSubmit(ctx, t, h, "alpha", "beta", "gamma")
	lastID := semLastID(submitted)
	semAssertRanking(ctx, t, query, lastID)
	semAssertStatusesAndErrors(ctx, t, query, lastID, lastID+100, true)
	semAssertPredicates(ctx, t, query, h.streamName, lastID)
	assert.Equal(t, int64(len(submitted)), calls.Load())

	require.NoError(t, worker.Close())
	semAwaitWorkerState(ctx, t, worker, indexer.PumpStateClosed)
	require.NoError(t, worker.LastError())
	if override {
		require.NoError(t, query.Close())
		_, err = query.Version(ctx)
		require.Error(t, err, "an override client owns and closes its connection")
	}
}

func TestSemanticSearchMemoryFlow(t *testing.T) {
	t.Parallel()
	skipHTTP(t)
	pinSemanticServiceURL(t, "")
	h := setupHarnessT(t)
	ctx := h.ctx
	index := semTestIndex(h, "memory-flow")
	store := semanticsearch.NewMemoryStore()
	query, err := semanticsearch.WithQuery(ctx, h.system, index, semanticsearch.WithMemory(store))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, query.Close()) })

	var missingIndex *semanticsearch.IndexNotFoundError
	_, err = query.Search(ctx, semEncoding(), semEncoder(t).Encode("alpha incident"))
	require.ErrorAs(t, err, &missingIndex, "the first upsert creates the encoding scope")

	var calls atomic.Int64
	worker, err := semanticsearch.WithWorker(ctx, h.system, index,
		semanticsearch.WithKinds(semKind),
		semanticsearch.WithMemory(store),
		semanticsearch.WithHandler(semCountingHandler(semProjector(t, h.streamName), &calls)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })
	require.NoError(t, worker.WaitForState(ctx, indexer.PumpStateWatching))

	submitted := semSubmit(ctx, t, h, "alpha", "beta", "gamma")
	lastID := semLastID(submitted)
	unwatched := semSubmitUnwatched(ctx, t, h)
	semAwaitVersion(ctx, t, query, lastID)

	version, err := query.Version(ctx)
	require.NoError(t, err)
	assert.Equal(t, lastID, version, "events outside declared interest never advance position")
	assert.Equal(t, int64(len(submitted)), calls.Load())
	semAssertStatusesAndErrors(ctx, t, query, lastID, unwatched.ID, false)
	semAssertRanking(ctx, t, query, lastID)
	semAssertPredicates(ctx, t, query, h.streamName, lastID)
	semAssertReplayAndInvalidApply(ctx, t, h, worker, query, lastID)

	require.NoError(t, worker.Close())
	semAwaitWorkerState(ctx, t, worker, indexer.PumpStateClosed)
	require.NoError(t, worker.LastError())
}

func TestSemanticSearchRecoverableRedelivery(t *testing.T) {
	t.Parallel()
	skipHTTP(t)
	pinSemanticServiceURL(t, "")
	h := setupHarnessT(t)
	ctx := h.ctx
	index := semTestIndex(h, "recoverable")
	store := &semFailingStore{Store: semanticsearch.NewMemoryStore(), failNext: 1}
	query, err := semanticsearch.WithQuery(ctx, h.system, index, semanticsearch.WithMemory(store))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, query.Close()) })

	var calls atomic.Int64
	worker, err := semanticsearch.WithWorker(ctx, h.system, index,
		semanticsearch.WithKinds(semKind),
		semanticsearch.WithMemory(store),
		semanticsearch.WithHandler(semCountingHandler(semProjector(t, h.streamName), &calls)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })
	require.NoError(t, worker.WaitForState(ctx, indexer.PumpStateWatching))

	submitted := semSubmit(ctx, t, h, "replayable")
	semAwaitHandlerCalls(ctx, t, &calls, 2)
	semAwaitVersion(ctx, t, query, submitted[0].ID)
	assert.Equal(t, 2, store.count(), "the framework redelivers after a recoverable store failure")
	require.NoError(t, worker.LastError())

	results, err := query.Search(ctx, semEncoding(), semEncoder(t).Encode("replayable incident"),
		semanticsearch.UntilIndexed(submitted[0].ID, 0))
	require.NoError(t, err)
	require.Len(t, results.Results, 2, "reapplying deterministic mutations leaves one current value per key")
	assert.Equal(t, submitted[0].ID, results.Results[0].EventID)
}

func TestSemanticSearchStandbyHandoff(t *testing.T) {
	t.Parallel()
	skipHTTP(t)
	pinSemanticServiceURL(t, "")
	h := setupHarnessT(t)
	ctx := h.ctx
	index := semTestIndex(h, "standby")
	store := semanticsearch.NewMemoryStore()
	query, err := semanticsearch.WithQuery(ctx, h.system, index, semanticsearch.WithMemory(store))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, query.Close()) })

	var activeCalls, standbyCalls atomic.Int64
	active, err := semanticsearch.WithWorker(ctx, h.system, index,
		semanticsearch.WithKinds(semKind),
		semanticsearch.WithMemory(store),
		semanticsearch.WithHolder("active-holder"),
		semanticsearch.WithHandler(semCountingHandler(semProjector(t, h.streamName), &activeCalls)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, active.Close()) })
	require.NoError(t, active.WaitForState(ctx, indexer.PumpStateWatching))

	consumer := semanticsearch.ConsumerNameParts(index)
	lock, found, err := h.system.Transport.GetLock(ctx, index.Domain, index.Stream, consumer)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "active-holder", lock.Holder)
	_, found, err = h.system.Transport.GetLock(ctx, index.Domain, index.Stream, "active-holder")
	require.NoError(t, err)
	assert.False(t, found, "the holder label is not a lock partition")

	contended := semSubmit(ctx, t, h, "contended")
	semAwaitVersion(ctx, t, query, contended[0].ID)
	standby, err := semanticsearch.WithWorker(ctx, h.system, index,
		semanticsearch.WithKinds(semKind),
		semanticsearch.WithMemory(store),
		semanticsearch.WithHolder("standby-holder"),
		semanticsearch.WithHandler(semCountingHandler(semProjector(t, h.streamName), &standbyCalls)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, standby.Close()) })

	require.NoError(t, active.Close())
	require.NoError(t, standby.WaitForState(ctx, indexer.PumpStateWatching))
	handoff := semSubmit(ctx, t, h, "handoff")
	semAwaitVersion(ctx, t, query, handoff[0].ID)
	assert.Equal(t, int64(1), activeCalls.Load())
	assert.Equal(t, int64(1), standbyCalls.Load())
	require.NoError(t, active.LastError())
}

func TestSemanticSearchGRPCDefaultTopology(t *testing.T) {
	t.Parallel()
	pinSemanticServiceURL(t, "")
	skipUnlessGRPC(t)
	h := setupHarnessT(t)
	semRunRemoteFlow(t, h, "grpc-default", false)
}

func TestSemanticSearchGRPCOverrideTopology(t *testing.T) {
	t.Parallel()
	skipUnlessGRPC(t)
	h := setupHarnessT(t)
	pinSemanticServiceURL(t, h.serviceURL)
	semRunRemoteFlow(t, h, "grpc-override", true)
}

func TestSemanticSearchStandaloneOverrideTopology(t *testing.T) {
	t.Parallel()
	skipUnlessGRPC(t)
	override := os.Getenv(semServiceEnv)
	if override == "" {
		t.Skip("no standalone semantic-search endpoint configured")
	}
	h := setupHarnessT(t)
	pinSemanticServiceURL(t, override)
	semRunRemoteFlow(t, h, "standalone", true)
}

func TestSemanticSearchHTTPQueryOverride(t *testing.T) {
	t.Parallel()
	transport := os.Getenv("PGCQRS_TEST_TRANSPORT")
	if transport != "" && transport != v1.TransportTypeHTTP {
		t.Skip("query-only HTTP override applies to the HTTP host")
	}
	override := os.Getenv(semServiceEnv)
	if override == "" {
		t.Skip("no semantic-search endpoint override configured")
	}
	pinSemanticServiceURL(t, override)
	h := setupHarnessT(t)
	ctx := h.ctx
	index := semTestIndex(h, "http-query")

	_, err := semanticsearch.WithWorker(ctx, h.system, index, semanticsearch.WithKinds(semKind))
	require.ErrorContains(t, err, "consumer locks require memory or gRPC")

	memorySystem := v1.NewSystem(v1.NewMemoryTransport())
	t.Cleanup(func() { require.NoError(t, memorySystem.Close()) })
	memoryStream, err := memorySystem.Stream(ctx, index.Domain, index.Stream)
	require.NoError(t, err)
	query, err := semanticsearch.WithQuery(ctx, h.system, index)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, query.Close()) })
	semProbeRemote(ctx, t, query)

	worker, err := semanticsearch.WithWorker(ctx, memorySystem, index,
		semanticsearch.WithKinds(semKind),
		semanticsearch.WithHandler(semProjector(t, h.streamName)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, worker.Close()) })
	require.NoError(t, worker.WaitForState(ctx, indexer.PumpStateWatching))

	submitted, err := memoryStream.Submit(ctx, semKind, semIncident{
		ID: h.streamName + "-http", Text: "alpha incident", Tags: []string{"blue"}, Team: "ops",
	})
	require.NoError(t, err)
	results, err := query.Search(ctx, semEncoding(), semEncoder(t).Encode("alpha incident"),
		semanticsearch.Predicates(map[string]any{"run": h.streamName}),
		semanticsearch.UntilIndexed(submitted.ID, 5*time.Second))
	require.NoError(t, err)
	require.NotEmpty(t, results.Results)
	assert.Contains(t, results.Results[0].Key, "http")
	assert.Equal(t, fmt.Sprintf("semanticsearch-%s.%s.http-query", index.Domain, index.Stream),
		semanticsearch.ConsumerNameParts(index))
}
