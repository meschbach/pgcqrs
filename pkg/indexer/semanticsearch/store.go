package semanticsearch

import "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/model"

// Index identifies one semantic-search index.
type Index = model.Index

// ConsumerName derives the deterministic consumer name for an index.
func ConsumerName(domain, stream, name string) string {
	return model.ConsumerName(domain, stream, name)
}

// ConsumerNameParts derives the deterministic consumer name from an Index.
func ConsumerNameParts(index Index) string {
	return model.ConsumerNameParts(index)
}

// Encoding is the logical (encoder name, dimension) scope of a vector.
type Encoding = model.Encoding

// Upsert stores one key's current vector under an encoding.
type Upsert = model.Upsert

// Delete removes one key from an encoding scope.
type Delete = model.Delete

// Mutations is one event's vector changes.
type Mutations = model.Mutations

// SearchResult is one similarity match.
type SearchResult = model.SearchResult

// Store provides vector storage for semantic-search indexes.
type Store = model.Store
