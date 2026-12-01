package fnv1a

import (
	"fmt"
	"math"
	"strings"
)

// encoder.go does the FNV-1a feature-hashing encoder. It must not own embedding models,
// normalization beyond lowercasing, or store/table dimension limits.

const (
	fnvOffset32 uint32 = 2166136261
	fnvPrime32  uint32 = 16777619
)

// Encoder produces deterministic L2-normalized term-frequency vectors from text. It is safe for
// concurrent use; see the package documentation for the lexical-only limitations.
type Encoder struct {
	dimension int
}

// NewEncoder creates an Encoder producing vectors of the given dimension.
// dimension must be positive; non-positive dimensions are rejected.
func NewEncoder(dimension int) (*Encoder, error) {
	if dimension <= 0 {
		return nil, fmt.Errorf("fnv1a: dimension must be positive, got %d", dimension)
	}
	return &Encoder{dimension: dimension}, nil
}

// Dimension reports the vector length produced by Encode.
func (e *Encoder) Dimension() int {
	return e.dimension
}

// Encode returns a deterministic normalized vector for text. Text is lowercased and split on
// whitespace, and encoding depends only on the encoder's dimension. Empty or whitespace-only text
// returns a zero vector; the service rejects zero write and query vectors, so callers must avoid
// submitting that vector.
func (e *Encoder) Encode(text string) []float32 {
	vector := make([]float32, e.dimension)
	for token := range strings.FieldsSeq(strings.ToLower(text)) {
		bucket := int(hashToken(token)) % e.dimension
		vector[bucket]++
	}

	var norm float64
	for _, v := range vector {
		norm += float64(v) * float64(v)
	}
	if norm == 0 {
		return vector
	}

	scale := float32(1 / math.Sqrt(norm))
	for i := range vector {
		vector[i] *= scale
	}
	return vector
}

func hashToken(token string) uint32 {
	hash := fnvOffset32
	for i := range len(token) {
		hash ^= uint32(token[i])
		hash *= fnvPrime32
	}
	return hash
}
