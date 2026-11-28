package semanticsearch

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"google.golang.org/grpc"
)

// QueryClient is the read side of one index: vector search plus version reads.
type queryClient struct {
	index    Index
	backend  backendKind
	remote   semanticsearchpb.SemanticSearchQueryClient
	store    Store
	owned    *grpc.ClientConn
	closeOne sync.Once
	closeErr error
}

// WithQuery creates a query client for one index. Resolution prefers the
// dedicated semantic-search endpoint, then the transport's gRPC feature or an
// explicit WithMemory backend. No pgcqrs database credentials are required.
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
	client := &queryClient{index: index, backend: backend.kind, store: backend.store, owned: backend.ownedConn}
	if backend.kind == backendGRPC {
		client.remote = semanticsearchpb.NewSemanticSearchQueryClient(backend.conn)
	}
	return client, nil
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
	if c.backend == backendMemory {
		return c.searchMemory(ctx, encoding, query, cfg)
	}
	return c.searchRemote(ctx, encoding, query, cfg)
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

func (c *queryClient) searchRemote(ctx context.Context, encoding Encoding, query []float32, cfg searchConfig) (*SearchResults, error) {
	request, err := buildSearchRequest(c.index, encoding, query, cfg)
	if err != nil {
		return nil, err
	}
	response, err := c.remote.Search(ctx, request)
	if err != nil {
		return nil, translateError(ctx, err, c.index, encoding)
	}
	return parseSearchResponse(response, encoding)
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

func (c *queryClient) searchMemory(ctx context.Context, encoding Encoding, query []float32, cfg searchConfig) (*SearchResults, error) {
	position, missing, err := memoryPosition(ctx, c.store, c.index)
	if err != nil {
		return nil, translateError(ctx, err, c.index, encoding)
	}
	if missing && noVersionConstraint(cfg) {
		return nil, &IndexNotFoundError{Index: c.index}
	}
	status, position, err := memorySearchStatus(ctx, c.store, c.index, position, cfg)
	if err != nil {
		return nil, err
	}
	if deferredMemoryStatus(missing, status) {
		return &SearchResults{
			Results:            []SearchResult{},
			Status:             status,
			LastIndexedEventID: position,
			Encoding:           encoding,
		}, nil
	}
	results, err := c.store.Search(ctx, c.index, encoding, query, cfg.topK, cfg.minScore, cfg.predicates)
	if err != nil {
		return nil, translateError(ctx, err, c.index, encoding)
	}
	return &SearchResults{Results: results, Status: status, LastIndexedEventID: position, Encoding: encoding}, nil
}

func noVersionConstraint(cfg searchConfig) bool {
	return !cfg.hasUntil && cfg.after == 0
}

func deferredMemoryStatus(missing bool, status Status) bool {
	return missing && status != StatusOK
}

func memoryPosition(ctx context.Context, store Store, index Index) (position int64, missing bool, err error) {
	position, err = store.Position(ctx, index)
	var notFound *IndexNotFoundError
	if errors.As(err, &notFound) {
		return 0, true, nil
	}
	return position, false, err
}

func memorySearchStatus(
	ctx context.Context, store Store, index Index, position int64, cfg searchConfig,
) (Status, int64, error) {
	if cfg.hasUntil {
		reached, err := waitForPosition(ctx, store, index, cfg.until, cfg.timeout)
		if err != nil {
			return StatusOK, position, err
		}
		positionAfterWait, err := store.Position(ctx, index)
		if err != nil {
			return StatusOK, position, err
		}
		if !reached {
			return StatusTimeout, positionAfterWait, nil
		}
		return StatusOK, positionAfterWait, nil
	}
	if cfg.after > 0 && position < cfg.after {
		return StatusStale, position, nil
	}
	return StatusOK, position, nil
}

// waitForPosition implements framework-side version waits for in-process
// stores; callers never poll. A zero budget checks the position once.
func waitForPosition(ctx context.Context, store Store, index Index, target int64, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		position, _, err := memoryPosition(ctx, store, index)
		if err != nil {
			return false, err
		}
		if position >= target {
			return true, nil
		}
		if timeout == 0 || !time.Now().Before(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Version reports the last indexed event ID for the index's declared interest.
func (c *queryClient) Version(ctx context.Context) (version int64, err error) {
	ctx, span := startClientSpan(ctx, "version", c.index, nil)
	defer func() {
		finishClientSpan(span, err)
		recordClientOperation(ctx, "version", c.index, nil, err)
		span.End()
	}()
	if c.backend == backendMemory {
		version, _, err = memoryPosition(ctx, c.store, c.index)
	} else {
		var response *semanticsearchpb.VersionResponse
		response, err = c.remote.Version(ctx, &semanticsearchpb.VersionRequest{Scope: wireScope(c.index)})
		if err == nil {
			version = response.GetLastIndexedEventId()
		}
	}
	if err != nil {
		err = translateError(ctx, err, c.index, Encoding{})
	}
	return version, err
}

// Close releases only an endpoint-override connection this client owns. The
// pgcqrs transport connection stays open for its own owner.
func (c *queryClient) Close() error {
	c.closeOne.Do(func() {
		if c.owned != nil {
			c.closeErr = c.owned.Close()
		}
	})
	return c.closeErr
}

var _ QueryClient = (*queryClient)(nil)
