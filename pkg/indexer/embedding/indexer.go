package embedding

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/meschbach/pgcqrs/pkg/v1/query2"
)

// Indexer adapts a Plugin to the shared indexer pump foundation, the same
// pattern as views.Indexer: Query() builds a query2.Query from the plugin
// specification, and the pump drives the watch. The adapter is constructed per
// partition — it carries its Index (and the domain within it) so the domain
// guard can be evaluated; the framework never spawns pumps across domains
// itself.
type Indexer struct {
	index  Index
	spec   Specification
	plugin Plugin
	store  Store
	stream v1.StreamTransport
}

// NewIndexer creates the embedding Indexer adapter for one index partition.
// The plugin's specification is captured at construction; the returned adapter
// satisfies indexer.Indexer.
func NewIndexer(index Index, plugin Plugin, store Store, stream v1.StreamTransport) *Indexer {
	return &Indexer{
		index:  index,
		spec:   plugin.Specification(),
		plugin: plugin,
		store:  store,
		stream: stream,
	}
}

// Query builds a query2.Query with one handler per kind declared by the plugin
// specification: kind interest selects which events reach the plugin. The pump
// sets After from the lock position and drives the watch loop.
func (i *Indexer) Query() *query2.Query {
	q := query2.NewQuery(i.stream)

	for _, kind := range i.spec.Kinds {
		q.OnKind(kind).Each(i.dispatch)
	}

	return q
}

// dispatch handles one watched event: it guards the partition against the
// plugin's declared domains (guard-skipped events dispatch nothing and write
// nothing to the store — no actions and no position record), hands the event to
// the plugin in stream order, and applies the returned actions to the store in
// one per-event transaction.
//
// Plugin errors propagate wrapped with %w, preserving indexer.HandlerError
// semantics: a recoverable error releases the lock, backs off, and re-acquires
// (the event is re-delivered, never skipped); any other error fails the pump.
func (i *Indexer) dispatch(ctx context.Context, e v1.Envelope, raw json.RawMessage) error {
	ctx, span := tracer.Start(ctx, "embedding.indexer.dispatchEvent")
	defer span.End()

	if !i.domainAllowed() {
		span.AddEvent("domain guard skipped dispatch")
		return nil
	}

	embedMetricsSet().recordEventProcessed(ctx, i.index)

	actions, err := i.plugin.HandleEvent(ctx, Event{Envelope: e, Body: raw})
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("plugin handle event %d: %w", e.ID, err)
	}

	for _, action := range actions {
		embedMetricsSet().recordActionApplied(ctx, i.index, actionType(action))
	}

	if err := i.store.ApplyEvent(ctx, i.index, e.ID, actions); err != nil {
		span.RecordError(err)
		return fmt.Errorf("apply embedding actions for event %d: %w", e.ID, err)
	}
	return nil
}

// domainAllowed evaluates the specification's domain guard: a non-empty
// domain list skips dispatch for partitions outside it; an empty list matches
// every domain the host runs the pump for.
func (i *Indexer) domainAllowed() bool {
	if len(i.spec.Domains) == 0 {
		return true
	}
	return slices.Contains(i.spec.Domains, i.index.Domain)
}

// actionType names an action for metric attribution.
func actionType(action EmbedAction) string {
	switch action.(type) {
	case AppendEmbedding:
		return "append"
	case ReplaceEmbeddings:
		return "replace"
	case DeleteEmbeddings:
		return "delete"
	default:
		return "unknown"
	}
}

// compile-time check that the adapter satisfies the shared foundation.
var _ indexer.Indexer = (*Indexer)(nil)
