package vectorpg

import (
	"testing"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildSearchQueryFiltersAndRanking(t *testing.T) {
	t.Parallel()
	statement, args, err := buildSearchQuery("384", 7, "[1,0]", 0.5, map[string]any{"tag": "x"}, 4)
	require.NoError(t, err)
	assert.Contains(t, statement, "1 - (v.vector <=> $2::vector) AS score")
	assert.Contains(t, statement, "1 - (v.vector <=> $2::vector) >= $3")
	assert.Contains(t, statement, "d.metadata @> $4::jsonb")
	assert.Contains(t, statement, "ORDER BY v.vector <=> $2::vector LIMIT $5")
	require.Len(t, args, 5)
	assert.Equal(t, int64(7), args[0])
	assert.Equal(t, "[1,0]", args[1])
	assert.InDelta(t, 0.5, args[2], 0)
	predicatesJSON, ok := args[3].(string)
	require.True(t, ok)
	assert.JSONEq(t, `{"tag":"x"}`, predicatesJSON)
	assert.Equal(t, 4, args[4])
}

func TestBuildSearchQueryDefaults(t *testing.T) {
	t.Parallel()
	statement, args, err := buildSearchQuery("768", 1, "[1]", vector.NoMinScore, nil, 0)
	require.NoError(t, err)
	assert.NotContains(t, statement, "@>")
	assert.NotContains(t, statement, ">= $3")
	assert.Contains(t, statement, "LIMIT $3")
	require.Len(t, args, 3)
	assert.Equal(t, vector.DefaultTopK, args[2])
}

func TestBuildSearchQueryRejectsInvalidPredicates(t *testing.T) {
	t.Parallel()
	_, _, err := buildSearchQuery("384", 1, "[1]", 0, map[string]any{"bad": make(chan int)}, 10)
	var validation *vector.ValidationError
	require.ErrorAs(t, err, &validation)
}

func TestStagePostgresMutationsValidatesBeforeWrite(t *testing.T) {
	t.Parallel()
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}
	staged, err := stagePostgresMutations(9, &vector.Mutations{Upserts: []vector.Upsert{
		{Key: "good", Encoding: encoding, Vector: []float32{1, 0, 0}},
		{Key: "bad", Encoding: encoding, Vector: []float32{0, 0, 0}},
	}})
	var validation *vector.ValidationError
	require.ErrorAs(t, err, &validation)
	assert.Empty(t, staged.upserts)

	staged, err = stagePostgresMutations(9, &vector.Mutations{
		Upserts: []vector.Upsert{{Key: "good", Encoding: encoding, Text: "good text", Vector: []float32{1, 0, 0}}},
		Deletes: []vector.Delete{{Key: "old", Encoding: encoding}},
	})
	require.NoError(t, err)
	require.Len(t, staged.upserts, 1)
	require.Len(t, staged.deletes, 1)
	assert.Equal(t, "384", staged.upserts[0].table)
	assert.Equal(t, "good text", staged.upserts[0].text)
	assert.JSONEq(t, "{}", string(staged.upserts[0].metadata))
	assert.Contains(t, staged.upserts[0].vector, "0")
}
