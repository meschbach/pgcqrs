package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch"
	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"go.opentelemetry.io/otel/attribute"
)

// StoreHandler implements SemanticSearchStore.ApplyMutations over a
// semanticsearch.Store. The pump owns the consumer lock and event ordering;
// this handler only commits mutations and their position atomically.
type StoreHandler struct {
	store     semanticsearch.Store
	notifiers *NotifierRegistry

	semanticsearchgrpc.UnimplementedSemanticSearchStoreServer
}

// NewStoreHandler creates a store handler over store. An optional registry
// shares version notifications with a query handler; without one both handlers
// use the process-wide default registry.
func NewStoreHandler(store semanticsearch.Store, registries ...*NotifierRegistry) *StoreHandler {
	return &StoreHandler{store: store, notifiers: selectedRegistry(registries)}
}

// ApplyMutations commits one event's mutations and position, then notifies
// version waiters. Replays are applied without an event-ID dedup guard.
func (h *StoreHandler) ApplyMutations(ctx context.Context, req *semanticsearchgrpc.ApplyMutationsRequest) (*semanticsearchgrpc.ApplyMutationsResponse, error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.store.apply_mutations")
	defer span.End()

	index, err := indexFromScope(req.GetScope())
	if err != nil {
		span.RecordError(err)
		serviceMetricsSet().recordApply(ctx, index, "invalid")
		return nil, ErrorStatus(err)
	}
	mutations, outcome, err := mutationsFromRequest(req)
	if err != nil {
		span.RecordError(err)
		serviceMetricsSet().recordApply(ctx, index, "invalid")
		return nil, ErrorStatus(err)
	}

	span.SetAttributes(indexAttributes(index)...)
	span.SetAttributes(attribute.String("outcome", outcome), attribute.Int64("event_id", req.GetEventId()))

	if err := h.store.Apply(ctx, index, req.GetEventId(), mutations); err != nil {
		span.RecordError(err)
		serviceMetricsSet().recordApply(ctx, index, "failure")
		return nil, ErrorStatus(err)
	}
	h.notifiers.Notify(index, req.GetEventId())

	position, err := h.store.Position(ctx, index)
	if err != nil {
		span.RecordError(err)
		serviceMetricsSet().recordApply(ctx, index, "failure")
		return nil, ErrorStatus(err)
	}
	serviceMetricsSet().recordApply(ctx, index, "ok")
	return &semanticsearchgrpc.ApplyMutationsResponse{LastIndexedEventId: position}, nil
}

func mutationsFromRequest(req *semanticsearchgrpc.ApplyMutationsRequest) (mutations *semanticsearch.Mutations, kind string, err error) {
	switch outcome := req.GetOutcome().(type) {
	case *semanticsearchgrpc.ApplyMutationsRequest_Mutations:
		mutations, err = convertMutations(outcome.Mutations)
		return mutations, "mutations", err
	case *semanticsearchgrpc.ApplyMutationsRequest_Skip:
		return &semanticsearch.Mutations{}, "skip", nil
	default:
		return nil, "invalid", validationFailure("apply requires a mutations or skip outcome")
	}
}

func convertMutations(req *semanticsearchgrpc.EmbeddingMutations) (*semanticsearch.Mutations, error) {
	if req == nil {
		return nil, validationFailure("mutations payload is required")
	}
	upserts, err := convertUpserts(req.GetUpserts())
	if err != nil {
		return nil, err
	}
	deletes, err := convertDeletes(req.GetDeletes())
	if err != nil {
		return nil, err
	}
	return &semanticsearch.Mutations{Upserts: upserts, Deletes: deletes}, nil
}

func convertUpserts(req []*semanticsearchgrpc.Upsert) ([]semanticsearch.Upsert, error) {
	out := make([]semanticsearch.Upsert, 0, len(req))
	for i, upsert := range req {
		if upsert.GetKey() == "" {
			return nil, validationFailure("upsert %d requires a key", i)
		}
		encoding, err := encodingFromWire(upsert.GetEncoding())
		if err != nil {
			return nil, fmt.Errorf("upsert %d: %w", i, err)
		}
		metadata, err := decodeJSONObject(upsert.GetMetadataJson(), "metadata_json")
		if err != nil {
			return nil, fmt.Errorf("upsert %d: %w", i, err)
		}
		out = append(out, semanticsearch.Upsert{
			Key:      upsert.GetKey(),
			Encoding: encoding,
			Vector:   upsert.GetVector(),
			Text:     upsert.GetText(),
			Metadata: metadata,
		})
	}
	return out, nil
}

func convertDeletes(req []*semanticsearchgrpc.Delete) ([]semanticsearch.Delete, error) {
	out := make([]semanticsearch.Delete, 0, len(req))
	for i, deletion := range req {
		if deletion.GetKey() == "" {
			return nil, validationFailure("delete %d requires a key", i)
		}
		encoding, err := encodingFromWire(deletion.GetEncoding())
		if err != nil {
			return nil, fmt.Errorf("delete %d: %w", i, err)
		}
		out = append(out, semanticsearch.Delete{Key: deletion.GetKey(), Encoding: encoding})
	}
	return out, nil
}

func indexFromScope(scope *semanticsearchgrpc.IndexScope) (semanticsearch.Index, error) {
	if scope == nil {
		return semanticsearch.Index{}, validationFailure("index scope is required")
	}
	if strings.TrimSpace(scope.GetDomain()) == "" {
		return semanticsearch.Index{}, validationFailure("index scope requires a domain")
	}
	if strings.TrimSpace(scope.GetStream()) == "" {
		return semanticsearch.Index{}, validationFailure("index scope requires a stream")
	}
	if strings.TrimSpace(scope.GetIndex()) == "" {
		return semanticsearch.Index{}, validationFailure("index scope requires an index name")
	}
	return semanticsearch.Index{Domain: scope.GetDomain(), Stream: scope.GetStream(), Name: scope.GetIndex()}, nil
}

func encodingFromWire(encoding *semanticsearchgrpc.Encoding) (semanticsearch.Encoding, error) {
	if encoding == nil {
		return semanticsearch.Encoding{}, validationFailure("encoding is required")
	}
	if strings.TrimSpace(encoding.GetEncoder()) == "" {
		return semanticsearch.Encoding{}, validationFailure("encoding requires an encoder name")
	}
	if encoding.GetDimension() == 0 {
		return semanticsearch.Encoding{}, validationFailure("encoding dimension must be positive")
	}
	return semanticsearch.Encoding{Encoder: encoding.GetEncoder(), Dimension: int(encoding.GetDimension())}, nil
}

func decodeJSONObject(raw []byte, field string) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, validationFailure("%s must be a JSON object: %v", field, err)
	}
	if object == nil {
		return nil, validationFailure("%s must be a JSON object", field)
	}
	return object, nil
}

var _ semanticsearchgrpc.SemanticSearchStoreServer = (*StoreHandler)(nil)
