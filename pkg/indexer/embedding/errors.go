package embedding

import "fmt"

// IndexNotFoundError indicates the target index has never been written: no
// indexes row exists for the {domain, stream, index} triple.
type IndexNotFoundError struct {
	Index Index
}

func (e *IndexNotFoundError) Error() string {
	return fmt.Sprintf("index not found: %s/%s/%s has never been written; submit events and run an indexer before searching", e.Index.Domain, e.Index.Stream, e.Index.Name)
}

// EncoderNotRegisteredError indicates the requested encoder has no registration
// for the target index: no index_encoders row links the two. The join is a pure
// lookup — search never auto-registers.
type EncoderNotRegisteredError struct {
	Index   Index
	Encoder string
}

func (e *EncoderNotRegisteredError) Error() string {
	return fmt.Sprintf("encoder %q is not registered for index %s/%s/%s", e.Encoder, e.Index.Domain, e.Index.Stream, e.Index.Name)
}

// UnsupportedDimensionError indicates a vector whose length has no dimension
// table: the physical schema constrains which dimensions can be stored, and
// the write fails as a schema constraint surfacing, not a framework-level
// validation.
type UnsupportedDimensionError struct {
	Dimension int
}

func (e *UnsupportedDimensionError) Error() string {
	return fmt.Sprintf("unsupported vector dimension %d: no dimension table exists (supported: 384, 768, 1024, 2560, 4096)", e.Dimension)
}
