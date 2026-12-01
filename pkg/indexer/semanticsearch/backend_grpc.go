package semanticsearch

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"google.golang.org/grpc"
)

// backend_grpc.go does the gRPC backend and its status translation. It must not own the connection
// or validate input; connection lifecycle belongs to v1 and wire field mapping lives in grpc_wire.go.

// grpcBackend executes semantic-search operations through generated store and
// query clients. It owns wire shaping and gRPC status translation. The gRPC
// connection is owned by the v1.System subsystem, so this backend has no Close.
type grpcBackend struct {
	store semanticsearchpb.SemanticSearchStoreClient
	query semanticsearchpb.SemanticSearchQueryClient
}

// newGRPCBackend binds generated clients to a system-owned connection.
func newGRPCBackend(conn *grpc.ClientConn) *grpcBackend {
	return &grpcBackend{
		store: semanticsearchpb.NewSemanticSearchStoreClient(conn),
		query: semanticsearchpb.NewSemanticSearchQueryClient(conn),
	}
}

// Apply shapes one outcome into ApplyMutations; the service commits mutations
// and position atomically.
func (b *grpcBackend) Apply(ctx context.Context, index vector.Index, eventID int64, outcome applyOutcome) error {
	request, err := applyRequest(index, eventID, outcome)
	if err != nil {
		return err
	}
	_, err = b.store.ApplyMutations(ctx, request)
	if err != nil {
		return translateError(ctx, err, index, vector.Encoding{})
	}
	return nil
}

// Search builds the wire request and parses typed results; version waits are
// expressed as wire fields and served by the service.
func (b *grpcBackend) Search(
	ctx context.Context, index vector.Index, encoding vector.Encoding, query []float32, cfg searchConfig,
) (*SearchResults, error) {
	request, err := buildSearchRequest(index, encoding, query, cfg)
	if err != nil {
		return nil, err
	}
	response, err := b.query.Search(ctx, request)
	if err != nil {
		return nil, translateError(ctx, err, index, encoding)
	}
	return parseSearchResponse(response, encoding)
}

func buildSearchRequest(
	index vector.Index,
	encoding vector.Encoding,
	query []float32,
	cfg searchConfig,
) (*semanticsearchpb.SearchRequest, error) {
	wireEncodingValue, err := wireEncoding(encoding)
	if err != nil {
		return nil, err
	}
	predicates, err := marshalObject(cfg.predicates, "predicates_json")
	if err != nil {
		return nil, err
	}
	topK, err := wireTopK(cfg.topK)
	if err != nil {
		return nil, err
	}
	request := &semanticsearchpb.SearchRequest{
		Scope:          wireScope(index),
		Encoding:       wireEncodingValue,
		QueryVector:    query,
		TopK:           topK,
		PredicatesJson: predicates,
		AfterVersion:   cfg.after,
	}
	if cfg.minScore != 0 {
		request.MinScore = &cfg.minScore
	}
	if cfg.hasUntil {
		request.UntilVersion = cfg.until
		request.TimeoutMs = cfg.timeout.Milliseconds()
		request.AfterVersion = 0
	}
	return request, nil
}

func wireTopK(topK int) (int32, error) {
	if topK < 0 || topK > math.MaxInt32 {
		return 0, &vector.ValidationError{Message: fmt.Sprintf("invalid top_k %d", topK)}
	}
	return int32(topK), nil
}

func parseSearchResponse(response *semanticsearchpb.SearchResponse, requested vector.Encoding) (*SearchResults, error) {
	if response == nil {
		return nil, errors.New("semantic search returned an empty response")
	}
	status, err := wireStatus(response.GetStatus())
	if err != nil {
		return nil, err
	}
	results := make([]vector.SearchResult, 0, len(response.GetResults()))
	for _, row := range response.GetResults() {
		metadata, err := unmarshalObject(row.GetMetadataJson(), "metadata_json")
		if err != nil {
			return nil, err
		}
		results = append(results, vector.SearchResult{
			EventID:  row.GetEventId(),
			Key:      row.GetKey(),
			Text:     row.GetText(),
			Metadata: metadata,
			Score:    row.GetScore(),
		})
	}
	encodingOut := requested
	if response.GetEncoding() != nil {
		encodingOut = domainEncoding(response.GetEncoding())
	}
	return &SearchResults{
		Results:            results,
		Status:             status,
		LastIndexedEventID: response.GetLastIndexedEventId(),
		Encoding:           encodingOut,
	}, nil
}

// Version reports the service's last indexed event ID.
func (b *grpcBackend) Version(ctx context.Context, index vector.Index) (int64, error) {
	response, err := b.query.Version(ctx, &semanticsearchpb.VersionRequest{Scope: wireScope(index)})
	if err != nil {
		return 0, translateError(ctx, err, index, vector.Encoding{})
	}
	return response.GetLastIndexedEventId(), nil
}

func applyRequest(
	index vector.Index,
	eventID int64,
	outcome applyOutcome,
) (*semanticsearchpb.ApplyMutationsRequest, error) {
	if err := outcome.validate(); err != nil {
		return nil, err
	}
	request := &semanticsearchpb.ApplyMutationsRequest{Scope: wireScope(index), EventId: eventID}
	if outcome.skip {
		request.Outcome = &semanticsearchpb.ApplyMutationsRequest_Skip{Skip: &semanticsearchpb.Skip{Reason: outcome.reason}}
		return request, nil
	}
	mutations, err := wireMutations(outcome.mutations)
	if err != nil {
		return nil, err
	}
	request.Outcome = &semanticsearchpb.ApplyMutationsRequest_Mutations{Mutations: mutations}
	return request, nil
}

func wireMutations(mutations *vector.Mutations) (*semanticsearchpb.EmbeddingMutations, error) {
	out := &semanticsearchpb.EmbeddingMutations{}
	if mutations == nil {
		return out, nil
	}
	for _, upsert := range mutations.Upserts {
		encoding, err := wireEncoding(upsert.Encoding)
		if err != nil {
			return nil, err
		}
		metadata, err := marshalObject(upsert.Metadata, "metadata_json")
		if err != nil {
			return nil, err
		}
		out.Upserts = append(out.Upserts, &semanticsearchpb.Upsert{
			Key:          upsert.Key,
			Encoding:     encoding,
			Vector:       upsert.Vector,
			Text:         upsert.Text,
			MetadataJson: metadata,
		})
	}
	for _, deletion := range mutations.Deletes {
		encoding, err := wireEncoding(deletion.Encoding)
		if err != nil {
			return nil, err
		}
		out.Deletes = append(out.Deletes, &semanticsearchpb.Delete{Key: deletion.Key, Encoding: encoding})
	}
	return out, nil
}
