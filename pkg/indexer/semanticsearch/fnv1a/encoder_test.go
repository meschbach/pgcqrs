package fnv1a

import (
	"math"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEncoderProducesStableNormalizedVectors verifies the core contract: encoding is case- and
// whitespace-insensitive, repeatable across encoders, dimensioned as requested, and unit length.
func TestEncoderProducesStableNormalizedVectors(t *testing.T) {
	t.Parallel()

	for _, dimension := range []int{1, 2, 3, 16, 384} {
		t.Run(strconv.Itoa(dimension), func(t *testing.T) {
			t.Parallel()

			encoder, err := NewEncoder(dimension)
			require.NoError(t, err)
			other, err := NewEncoder(dimension)
			require.NoError(t, err)

			first := encoder.Encode("alpha beta ALPHA gamma")
			require.Len(t, first, dimension)
			require.InDelta(t, 1.0, vectorNorm(first), 1e-6)
			require.Equal(t, first, encoder.Encode("alpha beta ALPHA gamma"))
			require.Equal(t, first, other.Encode("alpha beta ALPHA gamma"))
			require.Equal(t, encoder.Encode("alpha beta"), encoder.Encode("ALPHA\tBETA"))
		})
	}
}

// TestNewEncoderRejectsNonPositiveDimension verifies that a vector length must be positive.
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

// TestEncoderTermFrequency verifies the lexical quirks: small dimensions collide unrelated words,
// and repeated words receive proportionally more weight.
func TestEncoderTermFrequency(t *testing.T) {
	t.Parallel()

	colliding, err := NewEncoder(1)
	require.NoError(t, err)
	require.Equal(t, []float32{1}, colliding.Encode("alpha"))
	require.Equal(t, []float32{1}, colliding.Encode("beta"), "distinct words collide into one bucket")

	encoder, err := NewEncoder(256)
	require.NoError(t, err)
	alpha, beta := encoder.Encode("alpha"), encoder.Encode("beta")
	alphaBucket, betaBucket := dominantIndex(alpha), dominantIndex(beta)
	require.NotEqual(t, alphaBucket, betaBucket)

	repeated := encoder.Encode("alpha alpha beta")
	require.InDelta(t, 2/math.Sqrt(5), float64(repeated[alphaBucket]), 1e-6)
	require.InDelta(t, 1/math.Sqrt(5), float64(repeated[betaBucket]), 1e-6)
}

// TestEncoderRanksLexicalOverlap verifies that shared words rank above unrelated text, an exact
// match scores one, and text without tokens produces a zero vector that matches nothing.
func TestEncoderRanksLexicalOverlap(t *testing.T) {
	t.Parallel()

	encoder, err := NewEncoder(512)
	require.NoError(t, err)
	query := encoder.Encode("alpha")
	require.InDelta(t, 1.0, dot(query, query), 1e-6)
	for _, text := range []string{"", "  \t\n "} {
		require.Zero(t, dot(query, encoder.Encode(text)))
	}

	closeMatch := encoder.Encode("alpha beta")
	weakMatch := encoder.Encode("beta gamma")
	require.Greater(t, dot(query, closeMatch), dot(query, weakMatch))
}

func vectorNorm(vector []float32) float64 {
	return math.Sqrt(dot(vector, vector))
}

func dot(a, b []float32) float64 {
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

func dominantIndex(vector []float32) int {
	return slices.Index(vector, slices.Max(vector))
}
