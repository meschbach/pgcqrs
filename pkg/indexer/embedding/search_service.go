package embedding

import (
	"context"
	"encoding/json"
	"errors"

	embeddinggrpc "github.com/meschbach/pgcqrs/pkg/indexer/embedding/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SearchService implements the embedding gRPC search service: it embeds the
// query text via the host's plugin and searches the vector store, scoped to
// the requested {domain, stream, index} partition and encoder. The host
// embeds it alongside its indexer pump — serving it is optional, and
// indexing never depends on it.
type SearchService struct {
	plugin Plugin
	store  Store

	embeddinggrpc.UnimplementedEmbeddingSearchServer
}

// NewSearchService creates the search service handler over the host's plugin
// and vector store. Register it on the host's gRPC server:
//
//	grpcServer := grpc.NewServer()
//	embeddinggrpc.RegisterEmbeddingSearchServer(grpcServer, embedding.NewSearchService(plugin, store))
func NewSearchService(plugin Plugin, store Store) *SearchService {
	return &SearchService{plugin: plugin, store: store}
}

// Search handles one search request: resolve the index/encoder join first (a
// pure lookup — unknown targets error before any encoder spend), embed the
// query through the plugin, search the dimension table, and report the
// index's last processed event ID.
func (s *SearchService) Search(ctx context.Context, req *embeddinggrpc.SearchRequest) (resp *embeddinggrpc.SearchResponse, problem error) {
	ctx, span := tracer.Start(ctx, "embedding.search.handle")
	defer span.End()

	index := Index{Domain: req.GetDomain(), Stream: req.GetStream(), Name: req.GetIndex()}

	// Fail fast before spending the plugin's encoder: the gate is a pure
	// lookup, and Search re-resolves the scope — the gate is advisory,
	// never authoritative.
	if err := s.store.ResolveScope(ctx, index, req.GetEncoder(), int(req.GetDimension())); err != nil {
		span.RecordError(err)
		return nil, searchErrorStatus(err)
	}

	// The plugin embeds the query text with the requested encoder; the
	// framework keeps no encoder registry of its own.
	vector, err := s.plugin.EmbedQuery(ctx, req.GetQuery(), req.GetEncoder())
	if err != nil {
		span.RecordError(err)
		return nil, status.Errorf(codes.Internal, "embedding query with %q: %v", req.GetEncoder(), err)
	}

	minScore, predicates, err := searchParameters(req)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "predicates must be a JSON object: %v", err)
	}

	results, err := s.store.Search(ctx, index, req.GetEncoder(), int(req.GetDimension()), vector, int(req.GetTopK()), minScore, predicates)
	if err != nil {
		span.RecordError(err)
		return nil, searchErrorStatus(err)
	}

	// Lag reporting: the vector store's per-index position record, uniform
	// with the views framework's store-owned projection version.
	position, err := s.store.Position(ctx, index)
	if err != nil {
		span.RecordError(err)
		return nil, searchErrorStatus(err)
	}

	return buildSearchResponse(results, position, req)
}

// searchParameters translates the wire request's optional filters into the
// store's search parameters: the predicates JSON object and the minimum
// similarity threshold.
func searchParameters(req *embeddinggrpc.SearchRequest) (minScore float32, predicates map[string]interface{}, problem error) {
	predicates, err := decodePredicates(req.GetPredicatesJson())
	if err != nil {
		return 0, nil, err
	}
	if req.MinScore != nil {
		minScore = req.GetMinScore()
	}
	return minScore, predicates, nil
}

// buildSearchResponse assembles the wire response from the store's results
// and the index's lag position.
func buildSearchResponse(results []SearchResult, position int64, req *embeddinggrpc.SearchRequest) (*embeddinggrpc.SearchResponse, error) {
	out := &embeddinggrpc.SearchResponse{
		Results:            make([]*embeddinggrpc.SearchResult, 0, len(results)),
		Encoder:            req.GetEncoder(),
		Dimension:          req.GetDimension(),
		LastIndexedEventId: position,
	}
	for _, result := range results {
		metadataJSON, err := json.Marshal(result.Metadata)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "marshal result metadata: %v", err)
		}
		out.Results = append(out.Results, &embeddinggrpc.SearchResult{
			EventId:      result.EventID,
			Identity:     result.Identity,
			Text:         result.Text,
			MetadataJson: metadataJSON,
			Score:        result.Score,
		})
	}
	return out, nil
}

// searchErrorStatus maps the store's typed errors to clear gRPC statuses:
// a never-written index or an unregistered encoder is NotFound, never an
// implicit registration.
func searchErrorStatus(err error) error {
	var indexMissing *IndexNotFoundError
	if errors.As(err, &indexMissing) {
		return status.Errorf(codes.NotFound, "%s", indexMissing.Error())
	}
	var encoderMissing *EncoderNotRegisteredError
	if errors.As(err, &encoderMissing) {
		return status.Errorf(codes.NotFound, "%s", encoderMissing.Error())
	}
	var unsupported *UnsupportedDimensionError
	if errors.As(err, &unsupported) {
		return status.Errorf(codes.InvalidArgument, "%s", unsupported.Error())
	}
	return status.Errorf(codes.Internal, "vector store search: %v", err)
}

// decodePredicates parses the request's JSON object into the store's
// predicate map. Empty bytes mean no predicates.
func decodePredicates(raw []byte) (map[string]interface{}, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var predicates map[string]interface{}
	if err := json.Unmarshal(raw, &predicates); err != nil {
		return nil, err
	}
	return predicates, nil
}

// compile-time check that the handler satisfies the generated server.
var _ embeddinggrpc.EmbeddingSearchServer = (*SearchService)(nil)
