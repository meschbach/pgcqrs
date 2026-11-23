package main

import (
	"hash/fnv"
	"math"
	"strings"
)

// embedText is the toy encoder: deterministic bag-of-words hashing, so
// similarity tracks word overlap without any external embedding API. A real
// deployment would call an embedding API from the plugin instead.
func embedText(text string, dimension int) []float32 {
	vector := make([]float32, dimension)
	for word := range strings.FieldsSeq(strings.ToLower(text)) {
		hasher := fnv.New32a()
		_, _ = hasher.Write([]byte(word))
		vector[hasher.Sum32()%uint32(dimension)] += 1
	}
	var norm float64
	for _, v := range vector {
		norm += float64(v) * float64(v)
	}
	if norm == 0 {
		return vector
	}
	norm = math.Sqrt(norm)
	for i := range vector {
		vector[i] = float32(float64(vector[i]) / norm)
	}
	return vector
}
