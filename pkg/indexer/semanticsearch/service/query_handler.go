package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	semanticsearchgrpc "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
	"go.opentelemetry.io/otel/trace"
)

// query_handler.go does the SemanticSearchQuery RPC surface over QueryStore. Ingestion, embedding,
// and vector persistence are out of scope; Search waits depend on NotifierRegistry.

// QueryStore is the storage contract required by the gRPC query handler.
type QueryStore interface {
	// Search returns current vectors in one encoding scope, ordered most-similar-first. Predicates
	// use JSON-object containment and results with score below minScore are excluded; vector.NoMinScore disables.
	Search(
		ctx context.Context,
		index vector.Index,
		encoding vector.Encoding,
		query []float32,
		topK int,
		minScore float32,
		predicates map[string]any,
	) ([]vector.SearchResult, error)
	// Position reports the last committed event ID, or vector.IndexNotFoundError for an unwritten
	// index.
	Position(ctx context.Context, index vector.Index) (int64, error)
}

// QueryHandler implements SemanticSearchQuery.Search and Version over a QueryStore. Search's
// until_version wait uses an index-scoped process-local notifier.
type QueryHandler struct {
	store     QueryStore
	notifiers *NotifierRegistry

	semanticsearchgrpc.UnimplementedSemanticSearchQueryServer
}

// NewQueryHandler creates a query handler over store. Omit the registry to use the process-wide
// default, or pass the same registry to both handlers so version waits observe local applies.
func NewQueryHandler(store QueryStore, registries ...*NotifierRegistry) *QueryHandler {
	return &QueryHandler{store: store, notifiers: selectedRegistry(registries)}
}

// Search validates a vector query, applies metadata containment through the store, and reports
// OK, Stale, or Timeout against the requested version. A missing index with After or UntilIndexed
// returns empty results with Stale or Timeout; otherwise it returns vector.IndexNotFoundError.
func (h *QueryHandler) Search(
	ctx context.Context,
	req *semanticsearchgrpc.SearchRequest,
) (resp *semanticsearchgrpc.SearchResponse, problem error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.query.search")
	defer span.End()

	index := scopeForMetrics(req.GetScope())
	encoding := encodingForMetrics(req.GetEncoding())
	outcome := "failure"
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		} else {
			outcome = statusName(responseStatus(resp))
		}
		serviceMetricsSet().recordSearch(ctx, index, encoding, outcome)
	}()

	problem = h.runSearch(ctx, span, req, index, encoding, &resp)
	return resp, ErrorStatus(problem)
}

func (h *QueryHandler) runSearch(
	ctx context.Context,
	span trace.Span,
	req *semanticsearchgrpc.SearchRequest,
	index vector.Index,
	encoding vector.Encoding,
	resp **semanticsearchgrpc.SearchResponse,
) error {
	predicates, err := prepareSearch(span, req, index, encoding)
	if err != nil {
		return err
	}
	status, results, position, err := h.collectSearch(ctx, req, index, encoding, predicates)
	if err != nil {
		return err
	}
	*resp, err = buildSearchResponse(
		results,
		encoding.Encoder,
		req.GetEncoding().GetDimension(),
		position,
		statusFor(req, position, status),
	)
	return err
}

func prepareSearch(
	span trace.Span,
	req *semanticsearchgrpc.SearchRequest,
	index vector.Index,
	encoding vector.Encoding,
) (map[string]any, error) {
	if err := validateSearchRequest(req); err != nil {
		return nil, err
	}
	predicates, err := decodeJSONObject(req.GetPredicatesJson(), "predicates_json")
	if err != nil {
		return nil, err
	}
	span.SetAttributes(indexAttributes(index)...)
	span.SetAttributes(encodingAttributes(encoding)...)
	return predicates, nil
}

func (h *QueryHandler) collectSearch(
	ctx context.Context,
	req *semanticsearchgrpc.SearchRequest,
	index vector.Index,
	encoding vector.Encoding,
	predicates map[string]any,
) (status semanticsearchgrpc.SearchStatus, results []vector.SearchResult, position int64, err error) {
	position, _, err = storePosition(ctx, h.store, index)
	if err != nil {
		return semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, nil, 0, err
	}
	status, err = h.resolveWait(ctx, index, req, position)
	if err != nil {
		return status, nil, 0, err
	}
	_, missing, err := storePosition(ctx, h.store, index)
	if err != nil {
		return status, nil, 0, err
	}
	if missing {
		return missingSearchOutcome(index, req, status)
	}
	results, err = h.store.Search(
		ctx,
		index,
		encoding,
		req.GetQueryVector(),
		int(req.GetTopK()),
		minScore(req),
		predicates,
	)
	if err != nil {
		return status, nil, 0, err
	}
	position, missing, err = storePosition(ctx, h.store, index)
	if err != nil {
		return status, nil, 0, err
	}
	if missing {
		return status, nil, 0, &vector.IndexNotFoundError{Index: index}
	}
	return status, results, position, nil
}

func missingSearchOutcome(
	index vector.Index, req *semanticsearchgrpc.SearchRequest, status semanticsearchgrpc.SearchStatus,
) (outStatus semanticsearchgrpc.SearchStatus, results []vector.SearchResult, position int64, err error) {
	if status == semanticsearchgrpc.SearchStatus_SEARCH_STATUS_TIMEOUT || staleOnlyRequest(req) {
		return status, []vector.SearchResult{}, 0, nil
	}
	return status, nil, 0, &vector.IndexNotFoundError{Index: index}
}

func staleOnlyRequest(req *semanticsearchgrpc.SearchRequest) bool {
	return req.GetUntilVersion() == 0 && req.GetAfterVersion() > 0
}

func storePosition(
	ctx context.Context,
	store QueryStore,
	index vector.Index,
) (position int64, missing bool, err error) {
	position, err = store.Position(ctx, index)
	var notFound *vector.IndexNotFoundError
	if errors.As(err, &notFound) {
		return 0, true, nil
	}
	return position, false, err
}

func statusFor(
	req *semanticsearchgrpc.SearchRequest,
	position int64,
	status semanticsearchgrpc.SearchStatus,
) semanticsearchgrpc.SearchStatus {
	if status == semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK && req.GetUntilVersion() == 0 &&
		req.GetAfterVersion() > 0 && position < req.GetAfterVersion() {
		return semanticsearchgrpc.SearchStatus_SEARCH_STATUS_STALE
	}
	return status
}

func scopeForMetrics(scope *semanticsearchgrpc.IndexScope) vector.Index {
	index, err := indexFromScope(scope)
	if err != nil {
		return vector.Index{}
	}
	return index
}

func encodingForMetrics(encoding *semanticsearchgrpc.Encoding) vector.Encoding {
	resolved, err := encodingFromWire(encoding)
	if err != nil {
		return vector.Encoding{}
	}
	return resolved
}

// Version reports the last event committed for the requested index scope. A missing index reports
// position zero without an error.
func (h *QueryHandler) Version(
	ctx context.Context,
	req *semanticsearchgrpc.VersionRequest,
) (resp *semanticsearchgrpc.VersionResponse, problem error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.query.version")
	defer span.End()

	index, err := indexFromScope(req.GetScope())
	outcome := "failure"
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		} else {
			outcome = "ok"
		}
		serviceMetricsSet().recordVersion(ctx, index, outcome)
	}()
	if err != nil {
		return nil, ErrorStatus(err)
	}
	span.SetAttributes(indexAttributes(index)...)

	position, _, err := storePosition(ctx, h.store, index)
	if err != nil {
		return nil, ErrorStatus(err)
	}
	return &semanticsearchgrpc.VersionResponse{LastIndexedEventId: position}, nil
}

func validateSearchRequest(req *semanticsearchgrpc.SearchRequest) error {
	if req.GetTopK() < 0 {
		return validationFailure("top_k must be non-negative")
	}
	if req.GetTimeoutMs() < 0 {
		return validationFailure("timeout_ms must be non-negative")
	}
	if len(req.GetQueryVector()) == 0 {
		return validationFailure("query_vector is required")
	}
	if _, err := indexFromScope(req.GetScope()); err != nil {
		return err
	}
	_, err := encodingFromWire(req.GetEncoding())
	return err
}

func minScore(req *semanticsearchgrpc.SearchRequest) float32 {
	if req.MinScore == nil {
		return vector.NoMinScore
	}
	return req.GetMinScore()
}

func (h *QueryHandler) resolveWait(
	ctx context.Context,
	index vector.Index,
	req *semanticsearchgrpc.SearchRequest,
	position int64,
) (semanticsearchgrpc.SearchStatus, error) {
	target := req.GetUntilVersion()
	if target <= 0 {
		return semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, nil
	}
	if position >= target {
		return semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, nil
	}
	reached, err := h.wait(ctx, index, target, req.GetTimeoutMs())
	if err != nil {
		return semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, err
	}
	if !reached {
		return semanticsearchgrpc.SearchStatus_SEARCH_STATUS_TIMEOUT, nil
	}
	return semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK, nil
}

func (h *QueryHandler) wait(ctx context.Context, index vector.Index, target, timeoutMs int64) (bool, error) {
	if timeoutMs == 0 {
		noWait, cancel := context.WithCancel(ctx)
		cancel()
		reached, err := h.notifiers.WaitForVersion(noWait, index, target)
		if err != nil && !errors.Is(err, context.Canceled) {
			return false, err
		}
		return reached, nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	reached, err := h.notifiers.WaitForVersion(waitCtx, index, target)
	if errors.Is(err, context.DeadlineExceeded) {
		return reached, nil
	}
	return reached, err
}

func buildSearchResponse(
	results []vector.SearchResult,
	encoder string,
	dimension uint32,
	position int64,
	status semanticsearchgrpc.SearchStatus,
) (*semanticsearchgrpc.SearchResponse, error) {
	out := &semanticsearchgrpc.SearchResponse{
		Results:            make([]*semanticsearchgrpc.SearchResult, 0, len(results)),
		Encoding:           &semanticsearchgrpc.Encoding{Encoder: encoder, Dimension: dimension},
		LastIndexedEventId: position,
		Status:             status,
	}
	for _, result := range results {
		metadata := result.Metadata
		if metadata == nil {
			metadata = map[string]any{}
		}
		metadataJSON, err := json.Marshal(metadata)
		if err != nil {
			return nil, fmt.Errorf("marshal result metadata: %w", err)
		}
		out.Results = append(out.Results, &semanticsearchgrpc.SearchResult{
			EventId:      result.EventID,
			Key:          result.Key,
			Text:         result.Text,
			MetadataJson: metadataJSON,
			Score:        result.Score,
		})
	}
	return out, nil
}

func responseStatus(resp *semanticsearchgrpc.SearchResponse) semanticsearchgrpc.SearchStatus {
	if resp == nil {
		return semanticsearchgrpc.SearchStatus_SEARCH_STATUS_OK
	}
	return resp.GetStatus()
}

func statusName(status semanticsearchgrpc.SearchStatus) string {
	if name, ok := semanticsearchgrpc.SearchStatus_name[int32(status)]; ok {
		return name
	}
	return fmt.Sprintf("UNKNOWN(%d)", status)
}

var _ semanticsearchgrpc.SemanticSearchQueryServer = (*QueryHandler)(nil)
