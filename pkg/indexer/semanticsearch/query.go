package semanticsearch

import (
	"context"
	"errors"
	"fmt"
	"math"

	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// QueryClient is the read side of one index: vector search plus version reads.
type queryClient struct {
	index   Index
	backend backend
}

// WithQuery creates a query client for one index. It uses the system's
// semantic-search subsystem unless an explicit WithMemory backend is supplied.
// No pgcqrs database credentials are required.
func WithQuery(_ context.Context, sys *v1.System, index Index, opts ...QueryOption) (QueryClient, error) {
	cfg := queryConfig{holder: ConsumerNameParts(index)}
	for _, opt := range opts {
		if opt != nil {
			opt.applyQuery(&cfg)
		}
	}
	backend, err := resolveBackend(sys, cfg.store)
	if err != nil {
		return nil, err
	}
	return &queryClient{index: index, backend: backend}, nil
}

// Search issues a vector-only search with typed results and status. TopK,
// MinScore, Predicates, After and UntilIndexed shape the request; an invalid
// limit or wait budget is rejected before any RPC.
func (c *queryClient) Search(ctx context.Context, encoding Encoding, query []float32, opts ...SearchOption) (results *SearchResults, err error) {
	cfg := searchConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt.applySearch(&cfg)
		}
	}
	ctx, span := startClientSpan(ctx, "search", c.index, &encoding)
	defer func() {
		finishClientSpan(span, err)
		recordClientOperation(ctx, "search", c.index, &encoding, err)
		span.End()
	}()
	if validationErr := cfg.validate(); validationErr != nil {
		err = validationErr
		return nil, err
	}
	results, err = c.backend.Search(ctx, c.index, encoding, query, cfg)
	return results, err
}

func buildSearchRequest(index Index, encoding Encoding, query []float32, cfg searchConfig) (*semanticsearchpb.SearchRequest, error) {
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
		return 0, &ValidationError{Message: fmt.Sprintf("invalid top_k %d", topK)}
	}
	return int32(topK), nil
}

func parseSearchResponse(response *semanticsearchpb.SearchResponse, requested Encoding) (*SearchResults, error) {
	if response == nil {
		return nil, errors.New("semantic search returned an empty response")
	}
	status, err := wireStatus(response.GetStatus())
	if err != nil {
		return nil, err
	}
	results := make([]SearchResult, 0, len(response.GetResults()))
	for _, row := range response.GetResults() {
		metadata, err := unmarshalObject(row.GetMetadataJson(), "metadata_json")
		if err != nil {
			return nil, err
		}
		results = append(results, SearchResult{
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

// Version reports the last indexed event ID for the index's declared interest.
func (c *queryClient) Version(ctx context.Context) (version int64, err error) {
	ctx, span := startClientSpan(ctx, "version", c.index, nil)
	defer func() {
		finishClientSpan(span, err)
		recordClientOperation(ctx, "version", c.index, nil, err)
		span.End()
	}()
	version, err = c.backend.Version(ctx, c.index)
	return version, err
}

func (c *queryClient) Close() error {
	return nil
}

var _ QueryClient = (*queryClient)(nil)
