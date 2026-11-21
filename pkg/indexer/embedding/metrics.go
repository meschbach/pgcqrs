package embedding

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const meterName = "github.com/meschbach/pgcqrs/pkg/indexer/embedding"

// embedMetrics holds the OpenTelemetry instruments for the embedding
// framework's own path. Pump-foundation metrics (state transitions, lock loss,
// watch failures, heartbeats) are inherited from the shared pump as-is.
//
// Every instrument is attributed to the consumer name derived from the
// {domain, stream, index} triple so per-index series are distinguishable.
type embedMetrics struct {
	eventsProcessed  metric.Int64Counter
	actionsApplied   metric.Int64Counter
	storeWriteFailed metric.Int64Counter
	searchesServed   metric.Int64Counter
}

func newEmbedMetrics(meter metric.Meter) (*embedMetrics, error) {
	m := &embedMetrics{}
	var err error

	m.eventsProcessed, err = meter.Int64Counter(
		"embedding.events_processed",
		metric.WithDescription("Number of events dispatched to an embedding plugin"),
		metric.WithUnit("{event}"),
	)
	if err != nil {
		return nil, err
	}

	m.actionsApplied, err = meter.Int64Counter(
		"embedding.actions_applied",
		metric.WithDescription("Number of embedding actions applied, by action type"),
		metric.WithUnit("{action}"),
	)
	if err != nil {
		return nil, err
	}

	m.storeWriteFailed, err = meter.Int64Counter(
		"embedding.store_write_failures",
		metric.WithDescription("Number of embedding store write failures"),
		metric.WithUnit("{failure}"),
	)
	if err != nil {
		return nil, err
	}

	m.searchesServed, err = meter.Int64Counter(
		"embedding.search_requests",
		metric.WithDescription("Number of embedding search requests served (successes and failures)"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, err
	}

	return m, nil
}

// metered is the process-wide instrument set, bound to the global meter on
// first use. Registration failure is fatal, mirroring the pump foundation: a
// framework without its metrics would be silently unobservable.
var metered = struct {
	once sync.Once
	set  *embedMetrics
}{}

// embedMetricsSet returns the bound instrument set, binding it to the current
// global meter provider on first call. Tests may install a reader-backed
// provider before the first framework activity to observe the instruments.
func embedMetricsSet() *embedMetrics {
	metered.once.Do(func() {
		m, err := newEmbedMetrics(otel.Meter(meterName))
		if err != nil {
			panic(err)
		}
		metered.set = m
	})
	return metered.set
}

// consumerAttribute is the shared attribution key: the consumer name derived
// from the {domain, stream, index} triple.
func consumerAttribute(index Index) attribute.KeyValue {
	return attribute.String("consumer", ConsumerName(index.Domain, index.Stream, index.Name))
}

func (m *embedMetrics) recordEventProcessed(ctx context.Context, index Index) {
	m.eventsProcessed.Add(ctx, 1, metric.WithAttributes(consumerAttribute(index)))
}

func (m *embedMetrics) recordActionApplied(ctx context.Context, index Index, actionType string) {
	m.actionsApplied.Add(ctx, 1, metric.WithAttributes(
		consumerAttribute(index),
		attribute.String("action", actionType),
	))
}

func (m *embedMetrics) recordStoreWriteFailure(ctx context.Context, index Index) {
	m.storeWriteFailed.Add(ctx, 1, metric.WithAttributes(consumerAttribute(index)))
}

func (m *embedMetrics) recordSearch(ctx context.Context, index Index, succeeded bool) {
	outcome := "failure"
	if succeeded {
		outcome = "success"
	}
	m.searchesServed.Add(ctx, 1, metric.WithAttributes(
		consumerAttribute(index),
		attribute.String("outcome", outcome),
	))
}
