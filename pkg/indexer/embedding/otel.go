package embedding

import "go.opentelemetry.io/otel"

const tracerName = "github.com/meschbach/pgcqrs/pkg/indexer/embedding"

var tracer = otel.Tracer(tracerName)
