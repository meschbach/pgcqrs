package semanticsearch

import (
	"errors"
	"strconv"
	"testing"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type clientMetricPoint struct {
	attrs map[string]string
	value int64
}

func collectClientCounter(t *testing.T, reader *sdkmetric.ManualReader, name string) []clientMetricPoint {
	t.Helper()
	resource := &metricdata.ResourceMetrics{}
	require.NoError(t, reader.Collect(t.Context(), resource))

	var points []clientMetricPoint
	for _, scope := range resource.ScopeMetrics {
		if scope.Scope.Name != instrumentationName {
			continue
		}
		for _, metric := range scope.Metrics {
			if metric.Name != name {
				continue
			}
			sum, ok := metric.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, dataPoint := range sum.DataPoints {
				attrs := make(map[string]string)
				for _, kv := range dataPoint.Attributes.ToSlice() {
					if kv.Key == "dimension" {
						attrs[string(kv.Key)] = strconv.FormatInt(kv.Value.AsInt64(), 10)
						continue
					}
					attrs[string(kv.Key)] = kv.Value.AsString()
				}
				points = append(points, clientMetricPoint{attrs: attrs, value: dataPoint.Value})
			}
		}
	}
	return points
}

func TestClientMetricsUsePackageScope(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch", instrumentationName)
	assert.NotEqual(t, vector.MeterName, instrumentationName)
}

func TestClientMetricsAttribution(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	previous := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(previous) })

	index := testIndex("client-metrics")
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}
	recordClientOperation(t.Context(), "probe", index, &encoding, nil)
	recordClientOperation(t.Context(), "probe", index, &encoding, errors.New("boom"))

	points := collectClientCounter(t, reader, clientCounterName)
	byOutcome := make(map[string]clientMetricPoint)
	for _, point := range points {
		if point.attrs["operation"] != "probe" || point.attrs["consumer"] != vector.ConsumerNameParts(index) {
			continue
		}
		assert.Equal(t, index.Domain, point.attrs["index.domain"])
		assert.Equal(t, index.Stream, point.attrs["index.stream"])
		assert.Equal(t, index.Name, point.attrs["index.name"])
		assert.Equal(t, "fnv1a", point.attrs["encoding"])
		assert.Equal(t, "3", point.attrs["dimension"])
		byOutcome[point.attrs["outcome"]] = point
	}
	require.Len(t, byOutcome, 2)
	require.Contains(t, byOutcome, "success")
	require.Contains(t, byOutcome, "failure")
	assert.Equal(t, int64(1), byOutcome["success"].value)
	assert.Equal(t, int64(1), byOutcome["failure"].value)
}

func TestClientSpans(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	index := testIndex("client-spans")
	encoding := vector.Encoding{Encoder: "fnv1a", Dimension: 3}
	ctx, span := startClientSpan(t.Context(), "probe", index, &encoding)
	finishClientSpan(span, errors.New("probe failed"))
	span.End()
	require.NotNil(t, ctx)

	_, failed := startClientSpan(t.Context(), "failed-probe", index, nil)
	finishClientSpan(failed, errors.New("failed"))
	failed.End()

	spans := exporter.GetSpans()
	byName := make(map[string]tracetest.SpanStub)
	for _, recorded := range spans {
		byName[recorded.Name] = recorded
	}
	require.Contains(t, byName, "semanticsearch.client.probe")
	require.Contains(t, byName, "semanticsearch.client.failed-probe")

	probe := byName["semanticsearch.client.probe"]
	assert.Equal(t, codes.Error, probe.Status.Code)
	attributes := make(map[string]string)
	for _, kv := range probe.Attributes {
		if kv.Key == "dimension" {
			attributes[string(kv.Key)] = strconv.FormatInt(kv.Value.AsInt64(), 10)
			continue
		}
		attributes[string(kv.Key)] = kv.Value.AsString()
	}
	assert.Equal(t, vector.ConsumerNameParts(index), attributes["consumer"])
	assert.Equal(t, "probe", attributes["operation"])
	assert.Equal(t, "fnv1a", attributes["encoding"])
	assert.Equal(t, "3", attributes["dimension"])

	failedSpan := byName["semanticsearch.client.failed-probe"]
	assert.Equal(t, codes.Error, failedSpan.Status.Code)
}
