package main

import (
	"context"

	"github.com/meschbach/pgcqrs/pkg/indexer/embedding"
	embeddinggrpc "github.com/meschbach/pgcqrs/pkg/indexer/embedding/grpc"
)

// search runs one query against the in-process search service. The service is
// also hostable on any gRPC server for remote clients (see
// embedding.NewSearchService).
func search(ctx context.Context, svc *embedding.SearchService, query, encoder string, dimension int32, minScore float32) *embeddinggrpc.SearchResponse {
	var minScoreArg *float32
	if minScore > 0 {
		minScoreArg = &minScore
	}
	resp, err := svc.Search(ctx, &embeddinggrpc.SearchRequest{
		Domain:    domain,
		Stream:    stream,
		Index:     index,
		Encoder:   encoder,
		Dimension: dimension,
		Query:     query,
		TopK:      3,
		MinScore:  minScoreArg,
	})
	if err != nil {
		panic(err)
	}
	return resp
}
