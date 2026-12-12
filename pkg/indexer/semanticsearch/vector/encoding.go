package vector

import (
	"encoding/json"
	"fmt"
	"math"
)

// encoding.go validates encodings and prepares vectors for storage. It does not own SQL or schema
// migration.

// PhysicalDimensions are the fixed vector widths provided by the schema.
var PhysicalDimensions = [...]int{384, 768, 1024, 2560, 4096}

// DefaultTopK is used when a search asks for a non-positive limit.
const DefaultTopK = 10

// NoMinScore disables min-score filtering: it is supplied when a request omits
// optional min_score. A score is filtered when score < minScore; NoMinScore is
// below any finite cosine, so unset min_score applies no threshold.
const NoMinScore float32 = -math.MaxFloat32

// PhysicalDimension selects the smallest fixed physical dimension that can
// hold the given logical dimension. Non-positive dimensions are validation
// errors; dimensions above 4096 are unsupported.
func PhysicalDimension(dimension int) (int, error) {
	if dimension <= 0 {
		return 0, &ValidationError{Message: "vector dimension must be positive"}
	}
	for _, physical := range PhysicalDimensions {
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
	if err := CheckVectorComponents(vector); err != nil {
		return nil, err
	}
	padded := make([]float32, physical)
	copy(padded, vector)
	return padded, nil
}

// CheckVectorComponents rejects non-finite values and the all-zero vector that
// has no cosine direction.
func CheckVectorComponents(vector []float32) error {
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

// ValidateDeleteEncoding validates a delete's encoding without a vector.
func ValidateDeleteEncoding(encoding Encoding) error {
	_, err := PhysicalDimension(encoding.Dimension)
	return err
}

// PhysicalTable returns the dimension-table suffix for a logical dimension.
func PhysicalTable(dimension int) (string, error) {
	physical, err := PhysicalDimension(dimension)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d", physical), nil
}

// MarshalVector renders a padded vector for the vector column parameter.
func MarshalVector(vector []float32) (string, error) {
	encoded, err := json.Marshal(vector)
	if err != nil {
		return "", fmt.Errorf("marshal vector: %w", err)
	}
	return string(encoded), nil
}
