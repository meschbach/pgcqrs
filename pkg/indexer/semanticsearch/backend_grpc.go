package semanticsearch

import (
	"context"

	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"google.golang.org/grpc"
)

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
func (b *grpcBackend) Apply(ctx context.Context, index Index, eventID int64, outcome applyOutcome) error {
	request, err := applyRequest(index, eventID, outcome)
	if err != nil {
		return err
	}
	_, err = b.store.ApplyMutations(ctx, request)
	return err
}

// Search builds the wire request and parses typed results; version waits are
// expressed as wire fields and served by the service.
func (b *grpcBackend) Search(
	ctx context.Context, index Index, encoding Encoding, query []float32, cfg searchConfig,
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

// Version reports the service's last indexed event ID.
func (b *grpcBackend) Version(ctx context.Context, index Index) (int64, error) {
	response, err := b.query.Version(ctx, &semanticsearchpb.VersionRequest{Scope: wireScope(index)})
	if err != nil {
		return 0, translateError(ctx, err, index, Encoding{})
	}
	return response.GetLastIndexedEventId(), nil
}

func applyRequest(index Index, eventID int64, outcome applyOutcome) (*semanticsearchpb.ApplyMutationsRequest, error) {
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

func wireMutations(mutations *Mutations) (*semanticsearchpb.EmbeddingMutations, error) {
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
