package service

import (
	"context"
	"sync"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// observability.go does the service tracer, request counters, and metric attributes. Exporter
// setup and the parent package's client metrics are out of scope.

const tracerName = "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/service"

var tracer = otel.Tracer(tracerName)

type serviceMetrics struct {
	applies  metric.Int64Counter
	searches metric.Int64Counter
	versions metric.Int64Counter
}

func newServiceMetrics(meter metric.Meter) (*serviceMetrics, error) {
	m := &serviceMetrics{}
	var err error
	m.applies, err = meter.Int64Counter("semantic_search.service.applies",
		metric.WithDescription("Semantic-search store apply requests served"),
		metric.WithUnit("{request}"))
	if err != nil {
		return nil, err
	}
	m.searches, err = meter.Int64Counter("semantic_search.service.searches",
		metric.WithDescription("Semantic-search query requests served"),
		metric.WithUnit("{request}"))
	if err != nil {
		return nil, err
	}
	m.versions, err = meter.Int64Counter("semantic_search.service.versions",
		metric.WithDescription("Semantic-search version requests served"),
		metric.WithUnit("{request}"))
	if err != nil {
		return nil, err
	}
	return m, nil
}

var observed = struct {
	once sync.Once
	set  *serviceMetrics
}{}

func serviceMetricsSet() *serviceMetrics {
	observed.once.Do(func() {
		m, err := newServiceMetrics(otel.Meter(tracerName))
		if err != nil {
			panic(err)
		}
		observed.set = m
	})
	return observed.set
}

func indexAttributes(index vector.Index) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("consumer", consumerName(index)),
		attribute.String("domain", index.Domain),
		attribute.String("stream", index.Stream),
		attribute.String("index", index.Name),
	}
}

func encodingAttributes(encoding vector.Encoding) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("encoding", encoding.Encoder),
		attribute.Int("dimension", encoding.Dimension),
	}
}

func (m *serviceMetrics) recordApply(ctx context.Context, index vector.Index, outcome string) {
	attributes := append(indexAttributes(index), attribute.String("outcome", outcome))
	m.applies.Add(ctx, 1, metric.WithAttributes(attributes...))
}

func (m *serviceMetrics) recordSearch(
	ctx context.Context,
	index vector.Index,
	encoding vector.Encoding,
	status string,
) {
	attributes := append(indexAttributes(index), encodingAttributes(encoding)...)
	attributes = append(attributes, attribute.String("outcome", status))
	m.searches.Add(ctx, 1, metric.WithAttributes(attributes...))
}

func (m *serviceMetrics) recordVersion(ctx context.Context, index vector.Index, outcome string) {
	attributes := append(indexAttributes(index), attribute.String("outcome", outcome))
	m.versions.Add(ctx, 1, metric.WithAttributes(attributes...))
}
