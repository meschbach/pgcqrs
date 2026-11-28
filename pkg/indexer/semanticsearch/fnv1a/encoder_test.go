package fnv1a

import (
	"math"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEncoderDeterministic verifies that the same text and dimension produce
// the same vector across instances and repeated calls.
func TestEncoderDeterministic(t *testing.T) {
	t.Parallel()

	encoder, err := NewEncoder(64)
	require.NoError(t, err)

	first := encoder.Encode("Alpha beta ALPHA")
	second := encoder.Encode("Alpha beta ALPHA")
	require.Equal(t, first, second)

	other, err := NewEncoder(64)
	require.NoError(t, err)
	require.Equal(t, first, other.Encode("Alpha beta ALPHA"))
}

// TestEncoderReturnsNormalizedVectors verifies vector length and L2
// normalization for several positive dimensions.
func TestEncoderReturnsNormalizedVectors(t *testing.T) {
	t.Parallel()

	for _, dimension := range []int{1, 2, 3, 16, 384} {
		t.Run(strconv.Itoa(dimension), func(t *testing.T) {
			t.Parallel()

			encoder, err := NewEncoder(dimension)
			require.NoError(t, err)
			require.Equal(t, dimension, encoder.Dimension())

			vector := encoder.Encode("alpha beta alpha gamma")
			require.Len(t, vector, dimension)
			require.InDelta(t, 1.0, vectorNorm(vector), 1e-6)
		})
	}
}

// TestNewEncoderRejectsNonPositiveDimension verifies that zero and negative
// dimensions fail with a clear validation error.
func TestNewEncoderRejectsNonPositiveDimension(t *testing.T) {
	t.Parallel()

	for _, dimension := range []int{0, -1, -384} {
		t.Run(strconv.Itoa(dimension), func(t *testing.T) {
			t.Parallel()

			encoder, err := NewEncoder(dimension)
			require.ErrorContains(t, err, "dimension must be positive")
			require.Nil(t, encoder)
		})
	}
}

// TestEncoderCollidesAtSmallDimension shows that a one-bucket encoder conflates
// distinct words, as documented for small dimensions.
func TestEncoderCollidesAtSmallDimension(t *testing.T) {
	t.Parallel()

	encoder, err := NewEncoder(1)
	require.NoError(t, err)

	alpha := encoder.Encode("alpha")
	beta := encoder.Encode("beta")
	require.Equal(t, []float32{1}, alpha)
	require.Equal(t, alpha, beta, "distinct words collide into the only bucket")
}

// TestEncoderRepeatedWordsDominate verifies that repeated terms receive more
// weight than a single occurrence.
func TestEncoderRepeatedWordsDominate(t *testing.T) {
	t.Parallel()

	encoder, err := NewEncoder(256)
	require.NoError(t, err)

	alpha, beta := encoder.Encode("alpha"), encoder.Encode("beta")
	alphaBucket, betaBucket := dominantIndex(alpha), dominantIndex(beta)
	require.NotEqual(t, alphaBucket, betaBucket)

	repeated := encoder.Encode("alpha alpha beta")
	require.InDelta(t, 2/math.Sqrt(5), float64(repeated[alphaBucket]), 1e-6)
	require.InDelta(t, 1/math.Sqrt(5), float64(repeated[betaBucket]), 1e-6)
}

// TestEncoderEmptyTextReturnsZeroVector verifies that empty and whitespace-only
// text produce a zero vector that callers must not submit to the service.
func TestEncoderEmptyTextReturnsZeroVector(t *testing.T) {
	t.Parallel()

	encoder, err := NewEncoder(8)
	require.NoError(t, err)

	zero := make([]float32, 8)
	for _, text := range []string{"", "  \t\n "} {
		vector := encoder.Encode(text)
		require.Equal(t, zero, vector)
		require.Zero(t, vectorNorm(vector))
	}
}

// TestEncoderCosineSimilarityOrdering verifies that lexical overlap ranks
// closer text above unrelated text when scored by cosine similarity.
func TestEncoderCosineSimilarityOrdering(t *testing.T) {
	t.Parallel()

	encoder, err := NewEncoder(512)
	require.NoError(t, err)

	query := encoder.Encode("alpha")
	closeMatch := encoder.Encode("alpha beta")
	weakMatch := encoder.Encode("beta gamma")
	require.Greater(t, cosineSimilarity(query, closeMatch), cosineSimilarity(query, weakMatch))
	require.InDelta(t, 1.0, cosineSimilarity(query, query), 1e-6)
	require.Zero(t, cosineSimilarity(query, encoder.Encode("")))
}

func vectorNorm(vector []float32) float64 {
	var sum float64
	for _, v := range vector {
		sum += float64(v) * float64(v)
	}
	return math.Sqrt(sum)
}

func cosineSimilarity(a, b []float32) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}

func dominantIndex(vector []float32) int {
	index, best := -1, float32(0)
	for i, v := range vector {
		if v > best {
			index, best = i, v
		}
	}
	return index
}
