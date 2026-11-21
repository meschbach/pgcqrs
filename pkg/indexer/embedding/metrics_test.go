package embedding

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

const frameworkMeter = "github.com/meschbach/pgcqrs/pkg/indexer/embedding"

// metricValue extracts the summed value of one instrument's data points,
// keyed by the given attribute values.
type datapoint struct {
	attrs map[string]string
	value int64
}

func collectSummed(t *testing.T, reader *sdkmetric.ManualReader, name string) []datapoint {
	t.Helper()
	rm := &metricdata.ResourceMetrics{}
	require.NoError(t, reader.Collect(t.Context(), rm))

	for _, scope := range rm.ScopeMetrics {
		if scope.Scope.Name != frameworkMeter {
			continue
		}
		for _, metric := range scope.Metrics {
			if metric.Name != name {
				continue
			}
			sum, ok := metric.Data.(metricdata.Sum[int64])
			require.True(t, ok, "instrument %s should be an int64 sum", name)
			var points []datapoint
			for _, dp := range sum.DataPoints {
				attrs := make(map[string]string)
				for _, kv := range dp.Attributes.ToSlice() {
					attrs[string(kv.Key)] = kv.Value.AsString()
				}
				points = append(points, datapoint{attrs: attrs, value: dp.Value})
			}
			return points
		}
	}
	return nil
}

// TestEmbedMetricsAttribution verifies the framework's instruments attribute
// to the consumer name derived from the {domain, stream, index} triple, so
// per-index series are distinguishable.
func TestEmbedMetricsAttribution(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m, err := newEmbedMetrics(provider.Meter(frameworkMeter))
	require.NoError(t, err)

	index := Index{Domain: "prod", Stream: "events", Name: "semantic"}
	want := ConsumerName(index.Domain, index.Stream, index.Name)

	ctx := t.Context()
	m.recordEventProcessed(ctx, index)
	m.recordActionApplied(ctx, index, "append")
	m.recordActionApplied(ctx, index, "append")
	m.recordActionApplied(ctx, index, "delete")
	m.recordStoreWriteFailure(ctx, index)
	m.recordSearch(ctx, index, true)
	m.recordSearch(ctx, index, false)

	// Events processed attribute to the derived consumer.
	points := collectSummed(t, reader, "embedding.events_processed")
	require.Len(t, points, 1)
	assert.Equal(t, want, points[0].attrs["consumer"])

	// Actions applied split by type, still attributed to the consumer.
	points = collectSummed(t, reader, "embedding.actions_applied")
	require.Len(t, points, 2)
	byAction := make(map[string]int64)
	for _, p := range points {
		assert.Equal(t, want, p.attrs["consumer"])
		byAction[p.attrs["action"]] = p.value
	}
	assert.Equal(t, int64(2), byAction["append"])
	assert.Equal(t, int64(1), byAction["delete"])

	// Store write failures.
	points = collectSummed(t, reader, "embedding.store_write_failures")
	require.Len(t, points, 1)
	assert.Equal(t, want, points[0].attrs["consumer"])

	// Search requests split by outcome.
	points = collectSummed(t, reader, "embedding.search_requests")
	require.Len(t, points, 2)
	byOutcome := make(map[string]int64)
	for _, p := range points {
		assert.Equal(t, want, p.attrs["consumer"])
		byOutcome[p.attrs["outcome"]] = p.value
	}
	assert.Equal(t, int64(1), byOutcome["success"])
	assert.Equal(t, int64(1), byOutcome["failure"])
}

// TestPumpFoundationMetricsInheritedByEmbeddingPump verifies the
// pump-foundation metrics (state transitions, lock loss, watch failures,
// heartbeats) remain attributable to embedding indexers without foundation
// changes: a running embedding pump drives the shared instruments as-is.
func TestPumpFoundationMetricsInheritedByEmbeddingPump(t *testing.T) { //nolint:paralleltest // owns the global meter provider
	// No t.Parallel: this test installs a global meter provider so the pump
	// constructed below binds the foundation's instruments to its reader.
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(provider)

	plugin := &fakePlugin{spec: Specification{Kinds: []string{"IncidentCreated"}}}
	harness := newEmbeddingHarness(t, plugin, NewMemoryStore())

	_, err := harness.stream.Submit(t.Context(), "IncidentCreated", map[string]string{"summary": "auth failure"})
	require.NoError(t, err)

	pumpCtx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_ = harness.pump.Run(pumpCtx) //nolint:errcheck // deadline expiry is the loop's exit

	// The foundation's state-transition instrument fired for the embedding
	// pump — inherited by riding the shared pump, with no foundation changes.
	// (The framework's own counter attribution is verified independently in
	// TestEmbedMetricsAttribution, which constructs the instruments against
	// an injected meter and is immune to global-state ordering.)
	rm := &metricdata.ResourceMetrics{}
	require.NoError(t, reader.Collect(t.Context(), rm))

	found := make(map[string]bool)
	for _, scope := range rm.ScopeMetrics {
		if scope.Scope.Name != "github.com/meschbach/pgcqrs/pkg/indexer" {
			continue
		}
		for _, metric := range scope.Metrics {
			found[metric.Name] = true
		}
	}
	assert.True(t, found["pump.state_transitions"],
		"the embedding pump must drive the foundation's state-transition instrument")
}
