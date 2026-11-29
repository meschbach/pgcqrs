package semanticsearch

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testIndex(name string) Index {
	return Index{Domain: "shop", Stream: "orders", Name: name}
}

func applyUpsert(t *testing.T, store Store, index Index, eventID int64, upsert *Upsert) {
	t.Helper()
	require.NoError(t, store.Apply(t.Context(), index, eventID, &Mutations{Upserts: []Upsert{*upsert}}))
}

func searchKeys(results []SearchResult) []string {
	keys := make([]string, 0, len(results))
	for _, result := range results {
		keys = append(keys, result.Key)
	}
	return keys
}

func TestConsumerName(t *testing.T) {
	t.Parallel()
	index := Index{Domain: "shop", Stream: "orders", Name: "semantic"}
	assert.Equal(t, "semanticsearch-shop.orders.semantic", ConsumerName(index.Domain, index.Stream, index.Name))
	assert.Equal(t, ConsumerName(index.Domain, index.Stream, index.Name), ConsumerNameParts(index))
}

func TestMemoryApplyAtomicOneToMany(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	index := testIndex("atomic")
	encoding := Encoding{Encoder: "fnv1a", Dimension: 3}
	mutations := &Mutations{
		Upserts: []Upsert{
			{Key: "one", Encoding: encoding, Vector: []float32{1, 0, 0}, Text: "one"},
			{Key: "two", Encoding: encoding, Vector: []float32{0, 1, 0}, Text: "two"},
		},
		Deletes: []Delete{{Key: "absent", Encoding: encoding}},
	}

	require.NoError(t, store.Apply(t.Context(), index, 10, mutations))
	results, err := store.Search(t.Context(), index, encoding, []float32{1, 0, 0}, 10, 0, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"one", "two"}, searchKeys(results))

	invalid := &Mutations{Upserts: []Upsert{
		{Key: "three", Encoding: encoding, Vector: []float32{0, 0, 1}},
		{Key: "bad", Encoding: encoding, Vector: []float32{0, 0, 0}},
	}}
	err = store.Apply(t.Context(), index, 11, invalid)
	var validation *ValidationError
	require.ErrorAs(t, err, &validation)
	position, err := store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, int64(10), position)
	results, err = store.Search(t.Context(), index, encoding, []float32{1, 0, 0}, 10, 0, nil)
	require.NoError(t, err)
	assert.NotContains(t, searchKeys(results), "three")
}

func TestMemoryEmptyApplyRecordsPosition(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	index := testIndex("empty")
	require.NoError(t, store.Apply(t.Context(), index, 7, nil))
	position, err := store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, int64(7), position)

	require.NoError(t, store.Apply(t.Context(), index, 8, &Mutations{}))
	position, err = store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, int64(8), position)

	require.NoError(t, store.Apply(t.Context(), index, 5, &Mutations{}))
	position, err = store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, int64(8), position)
}

func TestMemoryUpsertOverwriteAndReplay(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	index := testIndex("overwrite")
	encoding := Encoding{Encoder: "fnv1a", Dimension: 3}
	upsert := Upsert{Key: "same", Encoding: encoding, Text: "first", Vector: []float32{1, 0, 0}}
	applyUpsert(t, store, index, 4, &upsert)

	upsert.Text = "second"
	upsert.Vector = []float32{0, 1, 0}
	applyUpsert(t, store, index, 5, &upsert)

	results, err := store.Search(t.Context(), index, encoding, []float32{0, 1, 0}, 10, 0, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "second", results[0].Text)
	assert.Equal(t, int64(5), results[0].EventID)

	upsert.Text = "replayed"
	applyUpsert(t, store, index, 3, &upsert)
	results, err = store.Search(t.Context(), index, encoding, []float32{0, 1, 0}, 10, 0, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "replayed", results[0].Text)
	position, err := store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, int64(5), position)
}

func TestMemoryDeleteScopedByEncodingAndDimension(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	index := testIndex("delete-scope")
	first := Encoding{Encoder: "first", Dimension: 3}
	second := Encoding{Encoder: "second", Dimension: 4}
	applyUpsert(t, store, index, 1, &Upsert{Key: "same", Encoding: first, Vector: []float32{1, 0, 0}})
	applyUpsert(t, store, index, 2, &Upsert{Key: "same", Encoding: second, Vector: []float32{1, 0, 0, 0}})

	require.NoError(t, store.Apply(t.Context(), index, 3, &Mutations{
		Deletes: []Delete{{Key: "same", Encoding: first}},
	}))
	results, err := store.Search(t.Context(), index, first, []float32{1, 0, 0}, 10, 0, nil)
	require.NoError(t, err)
	assert.Empty(t, results)
	results, err = store.Search(t.Context(), index, second, []float32{1, 0, 0, 0}, 10, 0, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"same"}, searchKeys(results))

	applyUpsert(t, store, index, 4, &Upsert{Key: "again", Encoding: first, Vector: []float32{0, 1, 0}})
	require.NoError(t, store.Apply(t.Context(), index, 5, &Mutations{Deletes: []Delete{
		{Key: "again", Encoding: Encoding{Encoder: "first", Dimension: 5}},
		{Key: "again", Encoding: Encoding{Encoder: "unknown", Dimension: 3}},
	}}))
	results, err = store.Search(t.Context(), index, first, []float32{0, 1, 0}, 10, 0, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"again"}, searchKeys(results))
}

func TestMemoryCosineRankingMinScoreAndPadding(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	index := testIndex("ranking")
	logical := Encoding{Encoder: "fnv1a", Dimension: 3}
	applyUpsert(t, store, index, 1, &Upsert{Key: "best", Encoding: logical, Vector: []float32{1, 0, 0}})
	applyUpsert(t, store, index, 2, &Upsert{Key: "middle", Encoding: logical, Vector: []float32{0.6, 0.8, 0}})
	applyUpsert(t, store, index, 3, &Upsert{Key: "worst", Encoding: logical, Vector: []float32{0, 1, 0}})

	results, err := store.Search(t.Context(), index, logical, []float32{1, 0, 0}, 2, 0, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"best", "middle"}, searchKeys(results))
	assert.InDelta(t, 1.0, results[0].Score, 0.0001)
	middleScore := results[1].Score
	assert.InDelta(t, 0.6, middleScore, 0.0001)

	results, err = store.Search(t.Context(), index, logical, []float32{1, 0, 0}, 10, 0.7, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"best"}, searchKeys(results))

	physical, err := PhysicalDimension(logical.Dimension)
	require.NoError(t, err)
	assert.Equal(t, 384, physical)
	wide := Encoding{Encoder: "wide", Dimension: physical}
	wideVector := make([]float32, physical)
	wideVector[0], wideVector[1] = 0.6, 0.8
	applyUpsert(t, store, index, 4, &Upsert{Key: "padded", Encoding: wide, Vector: wideVector})
	wideQuery := make([]float32, physical)
	wideQuery[0] = 1
	wideResults, err := store.Search(t.Context(), index, wide, wideQuery, 10, 0, nil)
	require.NoError(t, err)
	require.Len(t, wideResults, 1)
	assert.InDelta(t, middleScore, wideResults[0].Score, 0.0001)
}

func TestMemoryPredicateContainment(t *testing.T) {
	t.Parallel()
	metadata := map[string]any{
		"color":  "red",
		"nested": map[string]any{"a": float64(1), "b": float64(2)},
		"tags":   []any{"x", "y"},
		"nil":    nil,
	}
	assert.True(t, metadataContains(map[string]any{"nested": map[string]any{"a": 1}}, metadata))
	assert.True(t, metadataContains(map[string]any{"tags": []any{"x"}}, metadata))
	assert.True(t, metadataContains(map[string]any{"nil": nil}, metadata))
	assert.False(t, metadataContains(map[string]any{"color": 1}, metadata))
	assert.False(t, metadataContains(map[string]any{"nil": ""}, metadata))
	assert.False(t, metadataContains(map[string]any{"missing": nil}, metadata))
	assert.False(t, metadataContains(map[string]any{"nested": map[string]any{"c": 3}}, metadata))
	assert.True(t, metadataContains(nil, metadata))

	store := NewMemoryStore()
	index := testIndex("predicates")
	encoding := Encoding{Encoder: "fnv1a", Dimension: 3}
	applyUpsert(t, store, index, 1, &Upsert{
		Key: "matched", Encoding: encoding, Vector: []float32{1, 0, 0}, Metadata: metadata,
	})
	results, err := store.Search(t.Context(), index, encoding, []float32{1, 0, 0}, 10, 0,
		map[string]any{"tags": []any{"y"}})
	require.NoError(t, err)
	assert.Len(t, results, 1)
	results, err = store.Search(t.Context(), index, encoding, []float32{1, 0, 0}, 10, 0,
		map[string]any{"color": float64(2)})
	require.NoError(t, err)
	assert.Empty(t, results)
}

func TestMemoryInvalidMetadataDoesNotAdvancePosition(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	index := testIndex("invalid-metadata")
	encoding := Encoding{Encoder: "fnv1a", Dimension: 3}
	err := store.Apply(t.Context(), index, 9, &Mutations{Upserts: []Upsert{{
		Key: "bad", Encoding: encoding, Vector: []float32{1, 0, 0},
		Metadata: map[string]any{"channel": make(chan int)},
	}}})
	var validation *ValidationError
	require.ErrorAs(t, err, &validation)
	_, err = store.Position(t.Context(), index)
	var notFound *IndexNotFoundError
	require.ErrorAs(t, err, &notFound)
}

func TestMemoryDimensionValidation(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	index := testIndex("dimensions")
	encoding := Encoding{Encoder: "fnv1a", Dimension: 3}
	applyUpsert(t, store, index, 1, &Upsert{Key: "known", Encoding: encoding, Vector: []float32{1, 0, 0}})

	_, err := store.Search(t.Context(), index, encoding, []float32{0, 0, 0}, 10, 0, nil)
	var validation *ValidationError
	require.ErrorAs(t, err, &validation)

	_, err = store.Search(t.Context(), index, Encoding{Encoder: "fnv1a", Dimension: 4}, []float32{1, 0, 0, 0}, 10, 0, nil)
	require.ErrorAs(t, err, &validation)

	err = store.Apply(t.Context(), index, 2, &Mutations{Upserts: []Upsert{{
		Key: "other", Encoding: Encoding{Encoder: "fnv1a", Dimension: 4}, Vector: []float32{1, 0, 0, 0},
	}}})
	require.ErrorAs(t, err, &validation)

	_, err = store.Search(t.Context(), index, Encoding{Encoder: "missing", Dimension: 3}, []float32{1, 0, 0}, 10, 0, nil)
	var encodingNotFound *EncodingNotFoundError
	require.ErrorAs(t, err, &encodingNotFound)

	_, err = store.Search(t.Context(), testIndex("never"), encoding, []float32{1, 0, 0}, 10, 0, nil)
	var indexNotFound *IndexNotFoundError
	require.ErrorAs(t, err, &indexNotFound)

	_, err = PhysicalDimension(0)
	require.ErrorAs(t, err, &validation)
	_, err = PhysicalDimension(5000)
	var unsupported *UnsupportedDimensionError
	require.ErrorAs(t, err, &unsupported)
	_, err = ValidateVector(encoding, []float32{1, 0})
	require.ErrorAs(t, err, &validation)
	assert.Equal(t, 4096, mustPhysicalDimension(t, 4096))
}

func mustPhysicalDimension(t *testing.T, dimension int) int {
	t.Helper()
	physical, err := PhysicalDimension(dimension)
	require.NoError(t, err)
	return physical
}

func TestMemoryFirstWriteCreatesEncodingScope(t *testing.T) {
	t.Parallel()
	store := NewMemoryStore()
	index := testIndex("first-write")
	encoding := Encoding{Encoder: "fnv1a", Dimension: 3}
	require.NoError(t, store.Apply(t.Context(), index, 1, &Mutations{}))

	_, err := store.Search(t.Context(), index, encoding, []float32{1, 0, 0}, 10, 0, nil)
	var encodingNotFound *EncodingNotFoundError
	require.ErrorAs(t, err, &encodingNotFound)

	applyUpsert(t, store, index, 2, &Upsert{Key: "first", Encoding: encoding, Vector: []float32{1, 0, 0}})
	results, err := store.Search(t.Context(), index, encoding, []float32{1, 0, 0}, 10, 0, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"first"}, searchKeys(results))
	position, err := store.Position(t.Context(), index)
	require.NoError(t, err)
	assert.Equal(t, int64(2), position)
}

func TestValidateVectorPadsWithoutMutatingInput(t *testing.T) {
	t.Parallel()
	original := []float32{1, 2, 3}
	padded, err := ValidateVector(Encoding{Encoder: "fnv1a", Dimension: 3}, original)
	require.NoError(t, err)
	assert.Len(t, original, 3)
	require.Len(t, padded, 384)
	assert.Equal(t, []float32{1, 2, 3}, padded[:3])
	assert.Zero(t, padded[383])
	assert.False(t, math.IsNaN(float64(padded[10])))
}
