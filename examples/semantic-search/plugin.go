package main

import (
	"context"

	"github.com/meschbach/pgcqrs/pkg/indexer/embedding"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// IncidentCreated is the first event for an incident.
type IncidentCreated struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Detail  string `json:"detail"`
}

// IncidentUpdated merges new summary or detail text into an incident.
type IncidentUpdated struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Detail  string `json:"detail"`
}

// IncidentResolved retires an incident from the index.
type IncidentResolved struct {
	ID string `json:"id"`
}

// newIncidentPlugin builds the incident projection: one typed handler per
// event kind, one query encoder per encoder name. The projection state is the
// captured incidents map — the pump delivers events one at a time, in stream
// order, so it needs no lock; replay from the consumer position rebuilds it.
func newIncidentPlugin() embedding.Plugin {
	incidents := make(map[string]IncidentCreated)

	return embedding.NewPlugin(
		embedding.WithDomains(domain),
		embedding.OnKind("IncidentCreated", func(_ context.Context, _ v1.Envelope, created *IncidentCreated) ([]embedding.EmbedAction, error) {
			incidents[created.ID] = *created

			// Two encoders, two dimensions, one event: the framework writes
			// each action to the dimension table matching the vector length.
			return []embedding.EmbedAction{
				embedding.AppendEmbedding{
					Encoder:  summaryEncoder,
					Identity: created.ID,
					Vector:   embedText(created.Summary, summaryDimension),
					Text:     created.Summary,
					Metadata: map[string]interface{}{"kind": "incident"},
				},
				embedding.AppendEmbedding{
					Encoder:  detailEncoder,
					Identity: created.ID,
					Vector:   embedText(created.Summary+" "+created.Detail, detailDimension),
					Text:     created.Detail,
					Metadata: map[string]interface{}{"kind": "incident"},
				},
			}, nil
		}),
		embedding.OnKind("IncidentUpdated", func(_ context.Context, _ v1.Envelope, updated *IncidentUpdated) ([]embedding.EmbedAction, error) {
			current := incidents[updated.ID]
			if updated.Summary != "" {
				current.Summary = updated.Summary
			}
			if updated.Detail != "" {
				current.Detail = updated.Detail
			}
			incidents[updated.ID] = current

			// Replace converges with Append under the single-current-embedding
			// model, scoped per encoder.
			return []embedding.EmbedAction{
				embedding.ReplaceEmbeddings{
					Encoder:  summaryEncoder,
					Identity: updated.ID,
					Vector:   embedText(current.Summary, summaryDimension),
					Text:     current.Summary,
					Metadata: map[string]interface{}{"kind": "incident"},
				},
				embedding.ReplaceEmbeddings{
					Encoder:  detailEncoder,
					Identity: updated.ID,
					Vector:   embedText(current.Summary+" "+current.Detail, detailDimension),
					Text:     current.Detail,
					Metadata: map[string]interface{}{"kind": "incident"},
				},
			}, nil
		}),
		embedding.OnKind("IncidentResolved", func(_ context.Context, _ v1.Envelope, resolved *IncidentResolved) ([]embedding.EmbedAction, error) {
			delete(incidents, resolved.ID)

			// Identity-wide removal composes from one delete per encoder the
			// plugin uses.
			return []embedding.EmbedAction{
				embedding.DeleteEmbeddings{Encoder: summaryEncoder, Identity: resolved.ID},
				embedding.DeleteEmbeddings{Encoder: detailEncoder, Identity: resolved.ID},
			}, nil
		}),
		embedding.OnEncoder(summaryEncoder, func(_ context.Context, query string) ([]float32, error) {
			return embedText(query, summaryDimension), nil
		}),
		embedding.OnEncoder(detailEncoder, func(_ context.Context, query string) ([]float32, error) {
			return embedText(query, detailDimension), nil
		}),
	)
}
