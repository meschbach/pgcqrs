package vector

import "fmt"

// errors.go defines typed vector-store errors. It does not decide validation policy or store
// behavior.

// IndexNotFoundError indicates that no event has ever been applied to the
// index, so it has no stored position or encoding scopes.
type IndexNotFoundError struct {
	Index Index
}

// Error describes the missing index and the consumer name it would use.
func (e *IndexNotFoundError) Error() string {
	return fmt.Sprintf("index not found: %s (%s/%s/%s) has never been written",
		ConsumerNameParts(e.Index), e.Index.Domain, e.Index.Stream, e.Index.Name)
}

// EncodingNotFoundError indicates that the requested (encoder name, dimension)
// scope has never been written for the index. Searches never create scopes.
type EncodingNotFoundError struct {
	Index    Index
	Encoding Encoding
}

// Error describes the missing encoding scope.
func (e *EncodingNotFoundError) Error() string {
	return fmt.Sprintf("encoding %q with dimension %d does not exist for index %s",
		e.Encoding.Encoder, e.Encoding.Dimension, ConsumerNameParts(e.Index))
}

// UnsupportedDimensionError indicates a logical dimension above the largest
// fixed physical table.
type UnsupportedDimensionError struct {
	Dimension int
}

// Error lists the supported physical dimensions.
func (e *UnsupportedDimensionError) Error() string {
	return fmt.Sprintf("unsupported vector dimension %d: supported dimensions are 384, 768, 1024, 2560, 4096", e.Dimension)
}

// ValidationError indicates invalid store input such as a dimension mismatch,
// a zero vector, or malformed predicates.
type ValidationError struct {
	Message string
}

// Error returns the validation message.
func (e *ValidationError) Error() string {
	return fmt.Sprintf("validation error: %s", e.Message)
}
