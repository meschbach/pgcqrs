package embedding

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testIndex() Index {
	return Index{Domain: "incidents", Stream: "events", Name: "semantic"}
}

func apply(t *testing.T, store Store, eventID int64, actions ...EmbedAction) {
	t.Helper()
	require.NoError(t, store.ApplyEvent(t.Context(), testIndex(), eventID, actions))
}

func search(t *testing.T, store Store, encoder string, query []float32, topK int, minScore float32, predicates map[string]interface{}) []SearchResult {
	t.Helper()
	// The dimension names the physical table (the supported-dimension
	// contract); the in-memory backend compares vectors at their natural
	// length, so unit tests may use short vectors.
	results, err := store.Search(t.Context(), testIndex(), encoder, 384, query, topK, minScore, predicates)
	require.NoError(t, err)
	return results
}

// TestAppendUpsertsOverExistingEmbedding pins the single-current-embedding
// model's latest-write-wins: a second append for the same (encoder, identity)
// atomically replaces the first, and the stored event ID advances to the
// producing event.
func TestAppendUpsertsOverExistingEmbedding(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 100,
		AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "first", Metadata: map[string]interface{}{"severity": "high"}},
	)
	apply(t, store, 200,
		AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{0, 1}, Text: "second", Metadata: map[string]interface{}{"severity": "low"}},
	)

	results := search(t, store, "bge-small", []float32{0, 1}, 10, 0, nil)
	require.Len(t, results, 1, "exactly one current embedding per (index, encoder, identity)")
	assert.Equal(t, int64(200), results[0].EventID, "the mutation version advances to the producing event")
	assert.Equal(t, "second", results[0].Text)
	assert.Equal(t, "low", results[0].Metadata["severity"])
}

// TestAppendNewIdentityIsTaggedWithEventID: a fresh append stores the vector
// row linked to the identity, tagged with the originating event ID.
func TestAppendNewIdentityIsTaggedWithEventID(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 42,
		AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "critical failure in auth", Metadata: map[string]interface{}{"severity": "high"}},
	)

	results := search(t, store, "bge-small", []float32{1, 0}, 10, 0, nil)
	require.Len(t, results, 1)
	assert.Equal(t, int64(42), results[0].EventID)
	assert.Equal(t, "incident-42", results[0].Identity)
	assert.Equal(t, "critical failure in auth", results[0].Text)
}

// TestReplayIsIdempotent: re-delivering the same event (at-least-once
// semantics) leaves the store's visible state unchanged — latest-wins upsert
// of identical content.
func TestReplayIsIdempotent(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	action := AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "same"}

	apply(t, store, 100, action)
	apply(t, store, 100, action) // re-delivery after a crash in the heartbeat window

	results := search(t, store, "bge-small", []float32{1, 0}, 10, 0, nil)
	require.Len(t, results, 1)
	assert.Equal(t, int64(100), results[0].EventID)

	pos, err := store.Position(t.Context(), testIndex())
	require.NoError(t, err)
	assert.Equal(t, int64(100), pos, "the monotonic position guard ignores same-position replays")
}

// TestReplaceRemovesAndStoresAtomically: Replace converges with Append for
// existing identities under the single-current-embedding model, and the stored
// event ID reflects the replacing event.
func TestReplaceRemovesAndStoresAtomically(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 100,
		AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "before"},
	)
	apply(t, store, 150,
		ReplaceEmbeddings{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{0, 1}, Text: "after"},
	)

	results := search(t, store, "bge-small", []float32{0, 1}, 10, 0, nil)
	require.Len(t, results, 1)
	assert.Equal(t, int64(150), results[0].EventID)
	assert.Equal(t, "after", results[0].Text)
}

// TestReplaceLeavesOtherEncodersUntouched: replace under one encoder does not
// affect the identity's embeddings under other encoders.
func TestReplaceLeavesOtherEncodersUntouched(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 100,
		AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "small"},
		AppendEmbedding{Encoder: "bge-large", Identity: "incident-42", Vector: []float32{1, 0, 0}, Text: "large"},
	)
	apply(t, store, 150,
		ReplaceEmbeddings{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{0, 1}, Text: "small-updated"},
	)

	small := search(t, store, "bge-small", []float32{0, 1}, 10, 0, nil)
	require.Len(t, small, 1)
	assert.Equal(t, "small-updated", small[0].Text)

	large := search(t, store, "bge-large", []float32{1, 0, 0}, 10, 0, nil)
	require.Len(t, large, 1, "the bge-large embedding is unchanged")
	assert.Equal(t, int64(100), large[0].EventID)
	assert.Equal(t, "large", large[0].Text)
}

// TestDeleteRemovesImmediately: delete under one encoder removes the embedding
// immediately (no tombstone); subsequent searches do not return it.
func TestDeleteRemovesImmediately(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 100,
		AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "doomed"},
	)
	apply(t, store, 150,
		DeleteEmbeddings{Encoder: "bge-small", Identity: "incident-42"},
	)

	results := search(t, store, "bge-small", []float32{1, 0}, 10, 0, nil)
	assert.Empty(t, results, "deleted embeddings are not searchable")
}

// TestDeleteLeavesOtherEncodersUntouched: delete under one encoder does not
// affect the identity's embeddings under other encoders; identity-wide removal
// composes from per-encoder deletes.
func TestDeleteLeavesOtherEncodersUntouched(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 100,
		AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "a"},
		AppendEmbedding{Encoder: "bge-large", Identity: "incident-42", Vector: []float32{1, 0}, Text: "b"},
	)

	// Deleting only the bge-small embedding leaves bge-large searchable.
	apply(t, store, 150, DeleteEmbeddings{Encoder: "bge-small", Identity: "incident-42"})
	large := search(t, store, "bge-large", []float32{1, 0}, 10, 0, nil)
	require.Len(t, large, 1)

	// Identity-wide removal composes from one delete per encoder.
	apply(t, store, 151, DeleteEmbeddings{Encoder: "bge-large", Identity: "incident-42"})
	assert.Empty(t, search(t, store, "bge-large", []float32{1, 0}, 10, 0, nil))
	assert.Empty(t, search(t, store, "bge-small", []float32{1, 0}, 10, 0, nil))
}

// TestTwoEncodersSharingDimensionStayDistinct: two distinct encoders of the
// same dimension never overwrite each other — separate (index, encoder)
// scopes, separate current embeddings, even for one identity.
func TestTwoEncodersSharingDimensionStayDistinct(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 100,
		AppendEmbedding{Encoder: "bge-small", Identity: "incident-42", Vector: []float32{1, 0}, Text: "via bge"},
		AppendEmbedding{Encoder: "minilm", Identity: "incident-42", Vector: []float32{0, 1}, Text: "via minilm"},
	)

	bge := search(t, store, "bge-small", []float32{1, 0}, 10, 0, nil)
	minilm := search(t, store, "minilm", []float32{0, 1}, 10, 0, nil)
	require.Len(t, bge, 1)
	require.Len(t, minilm, 1)
	assert.Equal(t, "via bge", bge[0].Text)
	assert.Equal(t, "via minilm", minilm[0].Text)
}

// TestActionsFromOneEventApplyAtomically: an unknown action type fails the
// whole event, and nothing from that event lands — per-event atomicity.
func TestActionsFromOneEventApplyAtomically(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	err := store.ApplyEvent(t.Context(), testIndex(), 100, []EmbedAction{unknownAction{}})
	require.Error(t, err)

	// The failing event left no trace: no position, no embedding, no index.
	_, serr := store.Search(t.Context(), testIndex(), "bge-small", 384, []float32{1}, 10, 0, nil)
	var notFound *IndexNotFoundError
	require.ErrorAs(t, serr, &notFound)
}

type unknownAction struct{}

func (unknownAction) isEmbedAction() {}

// TestPositionIssuedForActionlessEvents: the per-event position upsert is
// issued even when the plugin returned no actions, mirroring the views
// framework's per-event persist — lag reporting cannot misjudge a caught-up
// index whose recent events produced no embeddings.
func TestPositionIssuedForActionlessEvents(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 300) // no actions at all

	pos, err := store.Position(t.Context(), testIndex())
	require.NoError(t, err)
	assert.Equal(t, int64(300), pos, "events without actions still advance the position")
}

// TestPositionNeverRegresses: the monotonic guard keeps the position from
// regressing when an older event is re-applied.
func TestPositionNeverRegresses(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 300)
	apply(t, store, 100) // stale re-delivery

	pos, err := store.Position(t.Context(), testIndex())
	require.NoError(t, err)
	assert.Equal(t, int64(300), pos, "the position only advances, never regresses")
}

// TestSearchRankingIsMostSimilarFirst: score is cosine similarity, results are
// ordered most-similar-first.
func TestSearchRankingIsMostSimilarFirst(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 1,
		AppendEmbedding{Encoder: "e", Identity: "a", Vector: []float32{1, 0}, Text: "a"},
		AppendEmbedding{Encoder: "e", Identity: "b", Vector: []float32{-1, 0}, Text: "b"},
		AppendEmbedding{Encoder: "e", Identity: "c", Vector: []float32{0.7, 0.7}, Text: "c"},
	)

	results := search(t, store, "e", []float32{1, 0}, 3, 0, nil)
	require.Len(t, results, 3)
	assert.Equal(t, "a", results[0].Identity)
	assert.InDelta(t, 1.0, results[0].Score, 0.001)
	assert.Equal(t, "c", results[1].Identity)
	assert.Equal(t, "b", results[2].Identity)
	assert.InDelta(t, -1.0, results[2].Score, 0.001, "cosine similarity, not distance: higher is more similar")
}

// TestSearchMinScoreExcludesWeakMatches: a positive minScore excludes results
// with a similarity below the threshold.
func TestSearchMinScoreExcludesWeakMatches(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 1,
		AppendEmbedding{Encoder: "e", Identity: "near", Vector: []float32{1, 0}, Text: "near"},
		AppendEmbedding{Encoder: "e", Identity: "far", Vector: []float32{0, 1}, Text: "far"},
	)

	results := search(t, store, "e", []float32{1, 0}, 10, 0.9, nil)
	require.Len(t, results, 1)
	assert.Equal(t, "near", results[0].Identity)
}

// TestSearchMetadataPredicates: predicate entries subset-match the stored
// metadata.
func TestSearchMetadataPredicates(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 1,
		AppendEmbedding{Encoder: "e", Identity: "critical", Vector: []float32{1, 0}, Text: "x", Metadata: map[string]interface{}{"severity": "critical"}},
		AppendEmbedding{Encoder: "e", Identity: "low", Vector: []float32{1, 0}, Text: "y", Metadata: map[string]interface{}{"severity": "low"}},
	)

	results := search(t, store, "e", []float32{1, 0}, 10, 0, map[string]interface{}{"severity": "critical"})
	require.Len(t, results, 1)
	assert.Equal(t, "critical", results[0].Identity)
}

// TestSearchTopKLimitsResults: topK caps the response.
func TestSearchTopKLimitsResults(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	apply(t, store, 1,
		AppendEmbedding{Encoder: "e", Identity: "a", Vector: []float32{1, 0}},
		AppendEmbedding{Encoder: "e", Identity: "b", Vector: []float32{1, 0.1}},
		AppendEmbedding{Encoder: "e", Identity: "c", Vector: []float32{1, 0.2}},
	)

	assert.Len(t, search(t, store, "e", []float32{1, 0}, 2, 0, nil), 2)
}

// TestSearchUnknownTargets: a never-written index or an unregistered encoder
// are errors — the join is a pure lookup, never an auto-registration.
func TestSearchUnknownTargets(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()

	_, err := store.Search(t.Context(), Index{Domain: "prod", Stream: "events", Name: "never-created"}, "bge-small", 384, []float32{1}, 5, 0, nil)
	var indexMissing *IndexNotFoundError
	require.ErrorAs(t, err, &indexMissing)

	apply(t, store, 1, AppendEmbedding{Encoder: "bge-small", Identity: "i", Vector: []float32{1}})
	_, err = store.Search(t.Context(), testIndex(), "unknown-encoder", 384, []float32{1}, 5, 0, nil)
	var encoderMissing *EncoderNotRegisteredError
	require.ErrorAs(t, err, &encoderMissing)
}

// TestPositionUnknownIndex: lag reads on a never-written index fail as
// not-found.
func TestPositionUnknownIndex(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	_, err := store.Position(t.Context(), Index{Domain: "prod", Stream: "events", Name: "never-created"})
	var notFound *IndexNotFoundError
	require.ErrorAs(t, err, &notFound)
}

// TestSearchScopedToIndex: store operations never leak across indexes.
func TestSearchScopedToIndex(t *testing.T) {
	t.Parallel()

	store := NewMemoryStore()
	require.NoError(t, store.ApplyEvent(t.Context(), Index{Domain: "one", Stream: "s", Name: "i"}, 1,
		[]EmbedAction{AppendEmbedding{Encoder: "e", Identity: "x", Vector: []float32{1}}}))

	_, err := store.Search(t.Context(), Index{Domain: "two", Stream: "s", Name: "i"}, "e", 384, []float32{1}, 5, 0, nil)
	var notFound *IndexNotFoundError
	require.ErrorAs(t, err, &notFound)
}

// TestTableForDimension: supported lengths resolve; unsupported lengths fail
// with the clear schema-constraint error.
func TestTableForDimension(t *testing.T) {
	t.Parallel()

	for _, d := range supportedDimensions {
		tbl, err := tableForDimension(d)
		require.NoError(t, err)
		assert.Equal(t, tbl, itoa(d))
	}

	_, err := tableForDimension(1536)
	var unsupported *UnsupportedDimensionError
	require.ErrorAs(t, err, &unsupported)
}

func itoa(d int) string {
	if d == 0 {
		return "0"
	}
	digits := ""
	for d > 0 {
		digits = string(rune('0'+d%10)) + digits
		d /= 10
	}
	return digits
}

// compile-time check: the in-memory backend satisfies the abstraction.
var _ Store = (*MemoryStore)(nil)
