package model

import "go.opentelemetry.io/otel"

const tracerName = "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"

var tracer = otel.Tracer(tracerName)
