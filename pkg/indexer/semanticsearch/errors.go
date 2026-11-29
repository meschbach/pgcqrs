package semanticsearch

import "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/model"

// IndexNotFoundError indicates that an index has never been written.
type IndexNotFoundError = model.IndexNotFoundError

// EncodingNotFoundError indicates that an encoding scope has never been written.
type EncodingNotFoundError = model.EncodingNotFoundError

// UnsupportedDimensionError indicates an unsupported logical dimension.
type UnsupportedDimensionError = model.UnsupportedDimensionError

// ValidationError indicates invalid store input.
type ValidationError = model.ValidationError
