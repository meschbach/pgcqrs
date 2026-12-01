package vector

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// metrics.go defines store operation and mutation instruments. It does not implement storage or
// client-facing options.

// MeterName identifies the semantic-search store meter.
const MeterName = "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

// StoreMetrics instruments the vector store's own path. Every series is
// attributed to the deterministic consumer name and index scope; search and
// per-mutation series additionally carry the encoding name and dimension.
type StoreMetrics struct {
	operations metric.Int64Counter
	mutations  metric.Int64Counter
}

// NewStoreMetrics registers the instruments against a meter.
func NewStoreMetrics(meter metric.Meter) (*StoreMetrics, error) {
	m := &StoreMetrics{}
	var err error
	m.operations, err = meter.Int64Counter("semanticsearch.operations",
		metric.WithDescription("Vector store apply, search, position, and migrate outcomes"),
		metric.WithUnit("{operation}"))
	if err != nil {
		return nil, err
	}
	m.mutations, err = meter.Int64Counter("semanticsearch.mutations",
		metric.WithDescription("Vector mutations staged by the store"),
		metric.WithUnit("{mutation}"))
	if err != nil {
		return nil, err
	}
	return m, nil
}

var boundMetrics = struct {
	once sync.Once
	set  *StoreMetrics
}{}

// MetricsSet returns the process-wide instrument set.
func MetricsSet() *StoreMetrics {
	boundMetrics.once.Do(func() {
		m, err := NewStoreMetrics(otel.Meter(MeterName))
		if err != nil {
			panic(err)
		}
		boundMetrics.set = m
	})
	return boundMetrics.set
}

// IndexAttributes identifies the consumer and its index scope.
func IndexAttributes(index Index) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("consumer", ConsumerNameParts(index)),
		attribute.String("index.domain", index.Domain),
		attribute.String("index.stream", index.Stream),
		attribute.String("index.name", index.Name),
	}
}

// EncodingAttributes identifies a logical encoding scope.
func EncodingAttributes(encoding Encoding) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("encoding", encoding.Encoder),
		attribute.Int("dimension", encoding.Dimension),
	}
}

// RecordOperation records one store operation's outcome.
func (m *StoreMetrics) RecordOperation(
	ctx context.Context,
	operation string,
	index Index,
	encoding *Encoding,
	err error,
) {
	outcome := "success"
	if err != nil {
		outcome = "failure"
	}
	attributes := append(IndexAttributes(index),
		attribute.String("operation", operation),
		attribute.String("outcome", outcome))
	if encoding != nil {
		attributes = append(attributes, EncodingAttributes(*encoding)...)
	}
	m.operations.Add(ctx, 1, metric.WithAttributes(attributes...))
}

// RecordMutation records one staged upsert or delete with its encoding.
func (m *StoreMetrics) RecordMutation(ctx context.Context, index Index, encoding Encoding, kind string) {
	attributes := append(IndexAttributes(index), EncodingAttributes(encoding)...)
	attributes = append(attributes, attribute.String("mutation", kind))
	m.mutations.Add(ctx, 1, metric.WithAttributes(attributes...))
}
