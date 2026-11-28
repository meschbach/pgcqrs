package semanticsearch

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const meterName = "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"

// storeMetrics instruments the vector store's own path. Every series is
// attributed to the deterministic consumer name and index scope; search and
// per-mutation series additionally carry the encoding name and dimension.
type storeMetrics struct {
	operations metric.Int64Counter
	mutations  metric.Int64Counter
}

// newStoreMetrics registers the instruments against a meter.
func newStoreMetrics(meter metric.Meter) (*storeMetrics, error) {
	m := &storeMetrics{}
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

// boundMetrics binds the instruments to the global meter on first use.
var boundMetrics = struct {
	once sync.Once
	set  *storeMetrics
}{}

// metricsSet returns the process-wide instrument set.
func metricsSet() *storeMetrics {
	boundMetrics.once.Do(func() {
		m, err := newStoreMetrics(otel.Meter(meterName))
		if err != nil {
			panic(err)
		}
		boundMetrics.set = m
	})
	return boundMetrics.set
}

// indexAttributes identifies the consumer and its index scope.
func indexAttributes(index Index) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("consumer", ConsumerNameParts(index)),
		attribute.String("index.domain", index.Domain),
		attribute.String("index.stream", index.Stream),
		attribute.String("index.name", index.Name),
	}
}

// encodingAttributes identifies a logical encoding scope.
func encodingAttributes(encoding Encoding) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("encoding", encoding.Encoder),
		attribute.Int("dimension", encoding.Dimension),
	}
}

// recordOperation records one store operation's outcome.
func (m *storeMetrics) recordOperation(ctx context.Context, operation string, index Index, encoding *Encoding, err error) {
	outcome := "success"
	if err != nil {
		outcome = "failure"
	}
	attributes := append(indexAttributes(index),
		attribute.String("operation", operation),
		attribute.String("outcome", outcome))
	if encoding != nil {
		attributes = append(attributes, encodingAttributes(*encoding)...)
	}
	m.operations.Add(ctx, 1, metric.WithAttributes(attributes...))
}

// recordMutation records one staged upsert or delete with its encoding.
func (m *storeMetrics) recordMutation(ctx context.Context, index Index, encoding Encoding, kind string) {
	attributes := append(indexAttributes(index), encodingAttributes(encoding)...)
	attributes = append(attributes, attribute.String("mutation", kind))
	m.mutations.Add(ctx, 1, metric.WithAttributes(attributes...))
}
