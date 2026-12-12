package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	"go.opentelemetry.io/otel/attribute"
)

// store_handler.go does the SemanticSearchStore RPC surface and wire-to-vector conversion. Consumer
// locking, event ordering, and event-ID deduplication belong to the pump and store, not here.

// Store is the storage contract required by the gRPC store handler.
type Store interface {
	// Apply atomically commits one event's mutations and position. Nil or empty mutations still
	// advance position.
	Apply(ctx context.Context, index vector.Index, eventID int64, mutations *vector.Mutations) error
	// Position reports the last committed event ID, or vector.IndexNotFoundError for an unwritten
	// index.
	Position(ctx context.Context, index vector.Index) (int64, error)
}

// StoreHandler implements SemanticSearchStore.ApplyMutations over a Store. It delegates atomic
// mutation and position commits to Store.Apply, then reports the resulting position. The pump owns
// the consumer lock and event ordering.
type StoreHandler struct {
	store     Store
	notifiers *NotifierRegistry

	semanticsearchgrpc.UnimplementedSemanticSearchStoreServer
}

// NewStoreHandler creates a store handler over store. Omit the registry to use the process-wide
// default, or pass the same registry to both handlers so version waits observe local applies.
func NewStoreHandler(store Store, registries ...*NotifierRegistry) *StoreHandler {
	return &StoreHandler{store: store, notifiers: selectedRegistry(registries)}
}

// ApplyMutations commits one event's mutations and position, notifies version waiters, and returns
// the resulting position. Replays are applied without an event-ID dedup guard.
func (h *StoreHandler) ApplyMutations(
	ctx context.Context,
	req *semanticsearchgrpc.ApplyMutationsRequest,
) (*semanticsearchgrpc.ApplyMutationsResponse, error) {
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

func mutationsFromRequest(
	req *semanticsearchgrpc.ApplyMutationsRequest,
) (mutations *vector.Mutations, kind string, err error) {
	switch outcome := req.GetOutcome().(type) {
	case *semanticsearchgrpc.ApplyMutationsRequest_Mutations:
		mutations, err = convertMutations(outcome.Mutations)
		return mutations, "mutations", err
	case *semanticsearchgrpc.ApplyMutationsRequest_Skip:
		return &vector.Mutations{}, "skip", nil
	default:
		return nil, "invalid", validationFailure("apply requires a mutations or skip outcome")
	}
}

func convertMutations(req *semanticsearchgrpc.EmbeddingMutations) (*vector.Mutations, error) {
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
	return &vector.Mutations{Upserts: upserts, Deletes: deletes}, nil
}

func convertUpserts(req []*semanticsearchgrpc.Upsert) ([]vector.Upsert, error) {
	out := make([]vector.Upsert, 0, len(req))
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
		out = append(out, vector.Upsert{
			Key:      upsert.GetKey(),
			Encoding: encoding,
			Vector:   upsert.GetVector(),
			Text:     upsert.GetText(),
			Metadata: metadata,
		})
	}
	return out, nil
}

func convertDeletes(req []*semanticsearchgrpc.Delete) ([]vector.Delete, error) {
	out := make([]vector.Delete, 0, len(req))
	for i, deletion := range req {
		if deletion.GetKey() == "" {
			return nil, validationFailure("delete %d requires a key", i)
		}
		encoding, err := encodingFromWire(deletion.GetEncoding())
		if err != nil {
			return nil, fmt.Errorf("delete %d: %w", i, err)
		}
		out = append(out, vector.Delete{Key: deletion.GetKey(), Encoding: encoding})
	}
	return out, nil
}

func indexFromScope(scope *semanticsearchgrpc.IndexScope) (vector.Index, error) {
	if scope == nil {
		return vector.Index{}, validationFailure("index scope is required")
	}
	if strings.TrimSpace(scope.GetDomain()) == "" {
		return vector.Index{}, validationFailure("index scope requires a domain")
	}
	if strings.TrimSpace(scope.GetStream()) == "" {
		return vector.Index{}, validationFailure("index scope requires a stream")
	}
	if strings.TrimSpace(scope.GetIndex()) == "" {
		return vector.Index{}, validationFailure("index scope requires an index name")
	}
	return vector.Index{Domain: scope.GetDomain(), Stream: scope.GetStream(), Name: scope.GetIndex()}, nil
}

func encodingFromWire(encoding *semanticsearchgrpc.Encoding) (vector.Encoding, error) {
	if encoding == nil {
		return vector.Encoding{}, validationFailure("encoding is required")
	}
	if strings.TrimSpace(encoding.GetEncoder()) == "" {
		return vector.Encoding{}, validationFailure("encoding requires an encoder name")
	}
	if encoding.GetDimension() == 0 {
		return vector.Encoding{}, validationFailure("encoding dimension must be positive")
	}
	return vector.Encoding{Encoder: encoding.GetEncoder(), Dimension: int(encoding.GetDimension())}, nil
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
