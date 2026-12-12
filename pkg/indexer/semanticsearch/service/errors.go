package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// errors.go does error-to-gRPC-status translation. Request validation rules and vector error
// types live elsewhere; this file only maps errors to codes.

// ValidationFailure describes an invalid service request.
type ValidationFailure struct {
	// Message describes why the request is invalid.
	Message string
}

// Error returns the validation message.
func (e *ValidationFailure) Error() string { return e.Message }

func validationFailure(format string, args ...any) error {
	return &ValidationFailure{Message: fmt.Sprintf(format, args...)}
}

// ErrorStatus translates service and store errors into gRPC status errors. Already-classified
// statuses pass through; unclassified errors become Internal.
func ErrorStatus(err error) error {
	if err == nil {
		return nil
	}
	if current, ok := status.FromError(err); ok && current.Code() != codes.Unknown {
		return err
	}
	if code, ok := classifiedCode(err); ok {
		return status.Error(code, err.Error())
	}
	return status.Error(codes.Internal, err.Error())
}

func classifiedCode(err error) (codes.Code, bool) {
	if code, ok := validationCode(err); ok {
		return code, true
	}
	var indexMissing *vector.IndexNotFoundError
	if errors.As(err, &indexMissing) {
		return codes.NotFound, true
	}
	var encodingMissing *vector.EncodingNotFoundError
	if errors.As(err, &encodingMissing) {
		return codes.NotFound, true
	}
	if errors.Is(err, context.Canceled) {
		return codes.Canceled, true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return codes.DeadlineExceeded, true
	}
	return codes.Unknown, false
}

func validationCode(err error) (codes.Code, bool) {
	var invalid *vector.ValidationError
	if errors.As(err, &invalid) {
		return codes.InvalidArgument, true
	}
	var unsupported *vector.UnsupportedDimensionError
	if errors.As(err, &unsupported) {
		return codes.InvalidArgument, true
	}
	var requestInvalid *ValidationFailure
	if errors.As(err, &requestInvalid) {
		return codes.InvalidArgument, true
	}
	return codes.Unknown, false
}
