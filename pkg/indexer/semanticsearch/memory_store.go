package semanticsearch

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"sync"
)

// memoryEncodingKey is one logical encoding scope inside a consumer.
type memoryEncodingKey struct {
	encoder   string
	dimension int
}

// memoryDocumentKey identifies one current vector: (consumer, encoding, key).
type memoryDocumentKey struct {
	consumer string
	encoding memoryEncodingKey
	key      string
}

// memoryDocument is one current vector and its producing event.
type memoryDocument struct {
	eventID  int64
	text     string
	metadata map[string]any
	vector   []float32
}

// memoryIndex is the state of one deterministic consumer name.
type memoryIndex struct {
	position  int64
	encodings map[string]int
	documents map[memoryDocumentKey]memoryDocument
}

func newMemoryIndex() *memoryIndex {
	return &memoryIndex{
		encodings: make(map[string]int),
		documents: make(map[memoryDocumentKey]memoryDocument),
	}
}

// stagedUpsert is a validated write held until the whole event can commit.
type stagedUpsert struct {
	key      memoryDocumentKey
	encoding Encoding
	document memoryDocument
}

// stagedDelete is a validated delete held until the whole event can commit.
type stagedDelete struct {
	key      memoryDocumentKey
	encoding Encoding
}

type stagedMutations struct {
	upserts []stagedUpsert
	deletes []stagedDelete
}

// MemoryStore is a concurrency-safe in-memory [Store]. It follows the same
// current-state model as [PostgresStore]: one vector per (index, encoding,
// key), atomic per-event applies, immediate deletes, and a monotonic position.
type MemoryStore struct {
	mu      sync.RWMutex
	indexes map[string]*memoryIndex
}

// NewMemoryStore creates an empty in-memory Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{indexes: make(map[string]*memoryIndex)}
}

// Apply validates every mutation before taking the write lock, then commits
// all mutations and the position together. An invalid mutation leaves the
// store untouched; an empty batch still records the position.
func (m *MemoryStore) Apply(ctx context.Context, index Index, eventID int64, mutations *Mutations) (problem error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.memoryStore.apply")
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		}
		span.End()
		metricsSet().recordOperation(ctx, "apply", index, nil, problem)
	}()

	consumer := ConsumerNameParts(index)
	staged, err := stageMutations(consumer, eventID, mutations)
	if err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.indexes[consumer]
	if err := checkMemoryEncodings(state, staged.upserts); err != nil {
		return err
	}
	if state == nil {
		state = newMemoryIndex()
		m.indexes[consumer] = state
	}
	commitMemoryMutations(ctx, state, index, staged)
	if eventID > state.position {
		state.position = eventID
	}
	return nil
}

// stageMutations validates and pads every mutation before any state changes.
func stageMutations(consumer string, eventID int64, mutations *Mutations) (stagedMutations, error) {
	var staged stagedMutations
	if mutations == nil {
		return staged, nil
	}
	for _, upsert := range mutations.Upserts {
		padded, err := ValidateVector(upsert.Encoding, upsert.Vector)
		if err != nil {
			return stagedMutations{}, fmt.Errorf("upsert %q: %w", upsert.Key, err)
		}
		metadata, err := normalizeMetadata(upsert.Metadata)
		if err != nil {
			return stagedMutations{}, fmt.Errorf("upsert %q: %w", upsert.Key, err)
		}
		staged.upserts = append(staged.upserts, stagedUpsert{
			key: memoryDocumentKey{
				consumer: consumer,
				encoding: memoryEncodingKey{encoder: upsert.Encoding.Encoder, dimension: upsert.Encoding.Dimension},
				key:      upsert.Key,
			},
			encoding: upsert.Encoding,
			document: memoryDocument{eventID: eventID, text: upsert.Text, metadata: metadata, vector: padded},
		})
	}
	for _, deletion := range mutations.Deletes {
		if err := validateDeleteEncoding(deletion.Encoding); err != nil {
			return stagedMutations{}, fmt.Errorf("delete %q: %w", deletion.Key, err)
		}
		staged.deletes = append(staged.deletes, stagedDelete{
			key: memoryDocumentKey{
				consumer: consumer,
				encoding: memoryEncodingKey{encoder: deletion.Encoding.Encoder, dimension: deletion.Encoding.Dimension},
				key:      deletion.Key,
			},
			encoding: deletion.Encoding,
		})
	}
	return staged, nil
}

// checkMemoryEncodings rejects a second logical dimension for an encoder that
// already has a scope, before any part of the event is committed.
func checkMemoryEncodings(state *memoryIndex, upserts []stagedUpsert) error {
	if state == nil {
		return nil
	}
	for i := range upserts {
		encoding := upserts[i].encoding
		if recorded, ok := state.encodings[encoding.Encoder]; ok && recorded != encoding.Dimension {
			return &ValidationError{Message: fmt.Sprintf(
				"encoding %q was written with dimension %d, cannot write dimension %d",
				encoding.Encoder, recorded, encoding.Dimension)}
		}
	}
	return nil
}

// commitMemoryMutations applies the staged event under the store write lock.
func commitMemoryMutations(ctx context.Context, state *memoryIndex, index Index, staged stagedMutations) {
	for i := range staged.upserts {
		upsert := &staged.upserts[i]
		state.encodings[upsert.encoding.Encoder] = upsert.encoding.Dimension
		state.documents[upsert.key] = upsert.document
		metricsSet().recordMutation(ctx, index, upsert.encoding, "upsert")
	}
	for i := range staged.deletes {
		deletion := &staged.deletes[i]
		delete(state.documents, deletion.key)
		metricsSet().recordMutation(ctx, index, deletion.encoding, "delete")
	}
}

// Search ranks the current vectors of one encoding scope by cosine similarity.
func (m *MemoryStore) Search(ctx context.Context, index Index, encoding Encoding, query []float32, topK int, minScore float32, predicates map[string]any) (results []SearchResult, problem error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.memoryStore.search")
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		}
		span.End()
		metricsSet().recordOperation(ctx, "search", index, &encoding, problem)
	}()

	padded, err := ValidateVector(encoding, query)
	if err != nil {
		return nil, err
	}

	consumer := ConsumerNameParts(index)
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.indexes[consumer]
	if state == nil {
		return nil, &IndexNotFoundError{Index: index}
	}
	recorded, ok := state.encodings[encoding.Encoder]
	if !ok {
		return nil, &EncodingNotFoundError{Index: index, Encoding: encoding}
	}
	if recorded != encoding.Dimension {
		return nil, &ValidationError{Message: fmt.Sprintf(
			"encoding %q was written with dimension %d, query uses dimension %d",
			encoding.Encoder, recorded, encoding.Dimension)}
	}
	return collectMemoryResults(state, consumer, encoding, padded, topK, minScore, predicates), nil
}

// collectMemoryResults scans one encoding scope while the read lock is held.
func collectMemoryResults(state *memoryIndex, consumer string, encoding Encoding, query []float32, topK int, minScore float32, predicates map[string]any) []SearchResult {
	scope := memoryEncodingKey{encoder: encoding.Encoder, dimension: encoding.Dimension}
	results := make([]SearchResult, 0)
	for key, document := range state.documents {
		result, ok := memoryResultFor(scope, key, document, consumer, query, minScore, predicates)
		if ok {
			results = append(results, result)
		}
	}
	sort.Slice(results, func(i, j int) bool { return lessSearchResult(results[i], results[j]) })
	limit := topK
	if limit <= 0 {
		limit = defaultTopK
	}
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

// memoryResultFor converts one matching document into a search result.
func memoryResultFor(scope memoryEncodingKey, key memoryDocumentKey, document memoryDocument, consumer string, query []float32, minScore float32, predicates map[string]any) (SearchResult, bool) {
	if key.consumer != consumer || key.encoding != scope {
		return SearchResult{}, false
	}
	score := cosineSimilarity(query, document.vector)
	if minScore > 0 && score < minScore {
		return SearchResult{}, false
	}
	if !metadataContains(predicates, document.metadata) {
		return SearchResult{}, false
	}
	return SearchResult{
		EventID:  document.eventID,
		Key:      key.key,
		Text:     document.text,
		Metadata: copyMetadata(document.metadata),
		Score:    score,
	}, true
}

// lessSearchResult ranks higher scores first, then earlier events and keys.
func lessSearchResult(a, b SearchResult) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.EventID != b.EventID {
		return a.EventID < b.EventID
	}
	return a.Key < b.Key
}

// Position reports the consumer's last applied event ID.
func (m *MemoryStore) Position(ctx context.Context, index Index) (position int64, problem error) {
	ctx, span := tracer.Start(ctx, "semanticsearch.memoryStore.position")
	defer func() {
		if problem != nil {
			span.RecordError(problem)
		}
		span.End()
		metricsSet().recordOperation(ctx, "position", index, nil, problem)
	}()

	consumer := ConsumerNameParts(index)
	m.mu.RLock()
	state, ok := m.indexes[consumer]
	if ok {
		position = state.position
	}
	m.mu.RUnlock()
	if !ok {
		problem = &IndexNotFoundError{Index: index}
	}
	return position, problem
}

// cosineSimilarity computes cosine similarity; higher means more similar.
// Equal zero padding on both sides leaves the result unchanged.
func cosineSimilarity(a, b []float32) float32 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		normA += float64(a[i]) * float64(a[i])
		normB += float64(b[i]) * float64(b[i])
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return float32(dot / (math.Sqrt(normA) * math.Sqrt(normB)))
}

// normalizeMetadata round-trips metadata through JSON so stored values have
// JSONB-equivalent types and callers cannot mutate the store through a map.
func normalizeMetadata(metadata map[string]any) (map[string]any, error) {
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return nil, &ValidationError{Message: fmt.Sprintf("metadata is not JSON-serializable: %v", err)}
	}
	var value any
	if err := json.Unmarshal(encoded, &value); err != nil {
		return nil, &ValidationError{Message: fmt.Sprintf("metadata is not valid JSON: %v", err)}
	}
	if value == nil {
		return map[string]any{}, nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, &ValidationError{Message: "metadata must be a JSON object"}
	}
	return object, nil
}

// copyMetadata clones a stored metadata object for a search result.
func copyMetadata(metadata map[string]any) map[string]any {
	copied, err := normalizeMetadata(metadata)
	if err != nil {
		return map[string]any{}
	}
	return copied
}

// metadataContains implements JSONB containment: every predicate key must be
// present and its value must be contained in the stored value.
func metadataContains(predicates, metadata map[string]any) bool {
	if len(predicates) == 0 {
		return true
	}
	for key, want := range predicates {
		got, ok := metadata[key]
		if !ok || !jsonContainsValue(want, got) {
			return false
		}
	}
	return true
}

// jsonContainsValue normalizes both values through JSON, then recurses through
// objects and arrays with JSONB containment semantics.
func jsonContainsValue(want, got any) bool {
	wantValue, err := normalizeJSONValue(want)
	if err != nil {
		return false
	}
	gotValue, err := normalizeJSONValue(got)
	if err != nil {
		return false
	}
	return containsNormalized(wantValue, gotValue)
}

// normalizeJSONValue round-trips one value through encoding/json.
func normalizeJSONValue(value any) (any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

// containsNormalized recursively checks containment of normalized JSON values.
func containsNormalized(want, got any) bool {
	switch wantValue := want.(type) {
	case map[string]any:
		return objectContains(wantValue, got)
	case []any:
		return arrayContains(wantValue, got)
	default:
		return reflect.DeepEqual(want, got)
	}
}

// objectContains checks that every wanted field is contained in the stored object.
func objectContains(want map[string]any, got any) bool {
	gotObject, ok := got.(map[string]any)
	if !ok {
		return false
	}
	for key, wantField := range want {
		gotField, ok := gotObject[key]
		if !ok || !containsNormalized(wantField, gotField) {
			return false
		}
	}
	return true
}

// arrayContains checks that every wanted element is contained by a stored element.
func arrayContains(want []any, got any) bool {
	gotArray, ok := got.([]any)
	if !ok {
		return false
	}
	for _, wantElement := range want {
		if !containsArrayElement(gotArray, wantElement) {
			return false
		}
	}
	return true
}

// containsArrayElement reports whether any stored array element contains want.
func containsArrayElement(gotArray []any, want any) bool {
	for _, gotElement := range gotArray {
		if containsNormalized(want, gotElement) {
			return true
		}
	}
	return false
}
