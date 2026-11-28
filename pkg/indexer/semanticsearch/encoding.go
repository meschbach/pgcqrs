package semanticsearch

import (
	"encoding/json"
	"fmt"
	"math"
)

// physicalDimensions are the fixed vector widths provided by the schema.
var physicalDimensions = [...]int{384, 768, 1024, 2560, 4096}

// defaultTopK is used when a search asks for a non-positive limit.
const defaultTopK = 10

// PhysicalDimension selects the smallest fixed physical dimension that can
// hold the given logical dimension. Non-positive dimensions are validation
// errors; dimensions above 4096 are unsupported.
func PhysicalDimension(dimension int) (int, error) {
	if dimension <= 0 {
		return 0, &ValidationError{Message: "vector dimension must be positive"}
	}
	for _, physical := range physicalDimensions {
		if dimension <= physical {
			return physical, nil
		}
	}
	return 0, &UnsupportedDimensionError{Dimension: dimension}
}

// ValidateVector checks a logical vector and returns a copy right-padded with
// zeros to its physical dimension. It rejects non-positive or oversized
// dimensions, length mismatches, non-finite components, and all-zero vectors.
func ValidateVector(encoding Encoding, vector []float32) ([]float32, error) {
	physical, err := PhysicalDimension(encoding.Dimension)
	if err != nil {
		return nil, err
	}
	if len(vector) != encoding.Dimension {
		return nil, &ValidationError{Message: fmt.Sprintf(
			"vector length %d does not match logical dimension %d", len(vector), encoding.Dimension)}
	}
	if err := checkVectorComponents(vector); err != nil {
		return nil, err
	}
	padded := make([]float32, physical)
	copy(padded, vector)
	return padded, nil
}

// checkVectorComponents rejects non-finite values and the all-zero vector that
// has no cosine direction.
func checkVectorComponents(vector []float32) error {
	nonZero := false
	for _, value := range vector {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return &ValidationError{Message: "vector contains a non-finite component"}
		}
		if value != 0 {
			nonZero = true
		}
	}
	if !nonZero {
		return &ValidationError{Message: "zero vector cannot be indexed or queried"}
	}
	return nil
}

// validateDeleteEncoding validates a delete's encoding without a vector.
func validateDeleteEncoding(encoding Encoding) error {
	_, err := PhysicalDimension(encoding.Dimension)
	return err
}

// physicalTable returns the dimension-table suffix for a logical dimension.
func physicalTable(dimension int) (string, error) {
	physical, err := PhysicalDimension(dimension)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d", physical), nil
}

// vectorJSON renders a padded vector for the vector column parameter.
func vectorJSON(vector []float32) (string, error) {
	encoded, err := json.Marshal(vector)
	if err != nil {
		return "", fmt.Errorf("marshal vector: %w", err)
	}
	return string(encoded), nil
}
