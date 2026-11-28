package fnv1a

import (
	"fmt"
	"math"
	"strings"
)

const (
	fnvOffset32 uint32 = 2166136261
	fnvPrime32  uint32 = 16777619
)

// Encoder produces L2-normalized term-frequency vectors using FNV-1a 32-bit
// feature hashing. It is safe for concurrent use. See the package docs for
// pitfalls: collisions, no IDF/stemming/synonyms/context, repeated-word
// dominance, and lexical-only similarity.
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

// Encode lowercases text, splits it on whitespace, hashes each token with
// FNV-1a 32-bit, increments the term-frequency bucket at hash % Dimension, and
// L2-normalizes the result. Empty or whitespace-only text returns a zero
// vector. The service rejects zero write and query vectors, so callers must
// avoid submitting that vector.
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
