package semanticsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// grpc_wire.go does domain-to-wire conversion and status translation. It must not perform RPCs or
// own connections; those call sites live in backend_grpc.go.

func wireScope(index vector.Index) *semanticsearchpb.IndexScope {
	return &semanticsearchpb.IndexScope{
		Domain: index.Domain,
		Stream: index.Stream,
		Index:  index.Name,
	}
}

func wireEncoding(encoding vector.Encoding) (*semanticsearchpb.Encoding, error) {
	if encoding.Dimension <= 0 || encoding.Dimension > math.MaxUint32 {
		return nil, &vector.ValidationError{Message: fmt.Sprintf("invalid encoding dimension %d", encoding.Dimension)}
	}
	return &semanticsearchpb.Encoding{Encoder: encoding.Encoder, Dimension: uint32(encoding.Dimension)}, nil
}

func domainEncoding(encoding *semanticsearchpb.Encoding) vector.Encoding {
	if encoding == nil {
		return vector.Encoding{}
	}
	return vector.Encoding{Encoder: encoding.GetEncoder(), Dimension: int(encoding.GetDimension())}
}

func marshalObject(value map[string]any, field string) ([]byte, error) {
	if value == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, &vector.ValidationError{Message: fmt.Sprintf("%s could not be encoded as JSON: %v", field, err)}
	}
	return encoded, nil
}

func unmarshalObject(raw []byte, field string) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, &vector.ValidationError{Message: fmt.Sprintf("%s is not a JSON object: %v", field, err)}
	}
	return value, nil
}

func wireStatus(statusCode semanticsearchpb.SearchStatus) (Status, error) {
	switch statusCode {
	case semanticsearchpb.SearchStatus_SEARCH_STATUS_OK:
		return StatusOK, nil
	case semanticsearchpb.SearchStatus_SEARCH_STATUS_STALE:
		return StatusStale, nil
	case semanticsearchpb.SearchStatus_SEARCH_STATUS_TIMEOUT:
		return StatusTimeout, nil
	default:
		return StatusOK, fmt.Errorf("unknown semantic-search status %d", int(statusCode))
	}
}

// translateError maps transport errors onto context errors and domain error
// types while keeping the remote message readable.
func translateError(ctx context.Context, err error, index vector.Index, encoding vector.Encoding) error {
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return errors.Join(ctxErr, err)
	}
	st, ok := status.FromError(err)
	if !ok {
		return fmt.Errorf("semantic search: %w", err)
	}
	return translateStatusError(st, index, encoding)
}

func translateStatusError(st *status.Status, index vector.Index, encoding vector.Encoding) error {
	if st.Code() == codes.OK {
		return nil
	}
	message := st.Message()
	if st.Code() == codes.Canceled {
		return fmt.Errorf("%w: %s", context.Canceled, message)
	}
	if st.Code() == codes.DeadlineExceeded {
		return fmt.Errorf("%w: %s", context.DeadlineExceeded, message)
	}
	if st.Code() == codes.NotFound {
		return notFoundError(message, index, encoding)
	}
	if st.Code() == codes.InvalidArgument {
		return invalidArgumentError(message, encoding)
	}
	return fmt.Errorf("semantic search: %s", message)
}

func notFoundError(message string, index vector.Index, encoding vector.Encoding) error {
	if strings.Contains(message, "encoding") && encoding.Dimension > 0 {
		return &vector.EncodingNotFoundError{Index: index, Encoding: encoding}
	}
	if strings.Contains(message, "index not found") {
		return &vector.IndexNotFoundError{Index: index}
	}
	return fmt.Errorf("semantic search: %s", message)
}

func invalidArgumentError(message string, encoding vector.Encoding) error {
	if strings.Contains(message, "unsupported") && encoding.Dimension > 0 {
		return &vector.UnsupportedDimensionError{Dimension: encoding.Dimension}
	}
	return &vector.ValidationError{Message: message}
}
