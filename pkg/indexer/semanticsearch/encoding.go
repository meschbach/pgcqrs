package semanticsearch

import "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/model"

const defaultTopK = model.DefaultTopK

var physicalDimensions = model.PhysicalDimensions

// PhysicalDimension selects the physical dimension that can hold a logical one.
func PhysicalDimension(dimension int) (int, error) {
	return model.PhysicalDimension(dimension)
}

// ValidateVector validates and pads a vector for storage.
func ValidateVector(encoding Encoding, vector []float32) ([]float32, error) {
	return model.ValidateVector(encoding, vector)
}

func validateDeleteEncoding(encoding Encoding) error {
	return model.ValidateDeleteEncoding(encoding)
}

func physicalTable(dimension int) (string, error) {
	return model.PhysicalTable(dimension)
}

func vectorJSON(vector []float32) (string, error) {
	return model.VectorJSON(vector)
}
