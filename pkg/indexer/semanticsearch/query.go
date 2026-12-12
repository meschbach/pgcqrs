package semanticsearch

import (
	"context"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// query.go does construct and implement the read-side query client. It must not own a connection or
// perform storage work; those belong to the resolved backend.

// queryClient is the read side of one index: vector search plus version reads.
type queryClient struct {
	index   vector.Index
	backend backend
}

// WithQuery creates a query client for one index. It uses the system's
// semantic-search subsystem unless an explicit WithMemory backend is supplied.
// No pgcqrs database credentials are required.
func WithQuery(_ context.Context, sys *v1.System, index vector.Index, opts ...QueryOption) (QueryClient, error) {
	cfg := queryConfig{holder: vector.ConsumerNameParts(index)}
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
func (c *queryClient) Search(
	ctx context.Context,
	encoding vector.Encoding,
	query []float32,
	opts ...SearchOption,
) (results *SearchResults, err error) {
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

// Close releases client resources and returns nil because the backend owns any connection.
func (c *queryClient) Close() error {
	return nil
}

var _ QueryClient = (*queryClient)(nil)
