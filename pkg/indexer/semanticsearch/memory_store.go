package semanticsearch

import "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/model"

// MemoryStore is a concurrency-safe in-memory Store.
type MemoryStore = model.MemoryStore

// NewMemoryStore creates an empty in-memory Store.
func NewMemoryStore() *MemoryStore {
	return model.NewMemoryStore()
}

func normalizeMetadata(metadata map[string]any) (map[string]any, error) {
	return model.NormalizeMetadata(metadata)
}

func metadataContains(predicates, metadata map[string]any) bool {
	return model.MetadataContains(predicates, metadata)
}
