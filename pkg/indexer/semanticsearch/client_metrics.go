package semanticsearch

import (
	"context"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// client_metrics.go does client spans and the client operations counter. It must not own
// providers, exporters, or instruments; every instrument resolves from the current meter.

const clientCounterName = "semanticsearch.client.operations"

// startClientSpan begins a client operation span attributed to the index and,
// when present, the logical encoding scope.
func startClientSpan(
	ctx context.Context,
	operation string,
	index vector.Index,
	encoding *vector.Encoding,
) (context.Context, trace.Span) {
	attributes := append(vector.IndexAttributes(index), attribute.String("operation", operation))
	if encoding != nil {
		attributes = append(attributes, vector.EncodingAttributes(*encoding)...)
	}
	return otel.Tracer("github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch").Start(
		ctx,
		"semanticsearch.client."+operation,
		trace.WithAttributes(attributes...),
	)
}

// finishClientSpan records a failure on the span when the operation failed.
func finishClientSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
}

// recordClientOperation counts one client operation with its outcome. The
// instrument is resolved from the current provider so test readers and
// production exporters observe the same series.
func recordClientOperation(
	ctx context.Context,
	operation string,
	index vector.Index,
	encoding *vector.Encoding,
	err error,
) {
	counter, counterErr := otel.Meter(meterName).Int64Counter(clientCounterName,
		metric.WithDescription("Semantic-search client callback, apply, search, and version outcomes"),
		metric.WithUnit("{operation}"))
	if counterErr != nil {
		return
	}
	outcome := "success"
	if err != nil {
		outcome = "failure"
	}
	attributes := append(vector.IndexAttributes(index),
		attribute.String("operation", operation),
		attribute.String("outcome", outcome))
	if encoding != nil {
		attributes = append(attributes, vector.EncodingAttributes(*encoding)...)
	}
	counter.Add(ctx, 1, metric.WithAttributes(attributes...))
}
