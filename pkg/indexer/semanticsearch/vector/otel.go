package vector

import "go.opentelemetry.io/otel"

// otel.go provides the package tracer. It does not define spans, metrics, or store behavior.

const tracerName = "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

var tracer = otel.Tracer(tracerName)
