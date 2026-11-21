package embedding

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"
)

// memoryKey identifies one current-embedding slot: the (index, encoder,
// identity) grain the single-current-embedding model enforces.
type memoryKey struct {
	index    Index
	encoder  string
	identity string
}

// memoryDocument is one stored embedding in MemoryStore.
type memoryDocument struct {
	eventID  int64
	text     string
	metadata map[string]interface{}
	vector   []float32
}

// MemoryStore is an in-memory Store for unit tests. It follows the same
// current-state model as the PostgreSQL store: one current embedding per
// (index, encoder, identity), latest-wins writes, immediate deletes, and a
// per-index position recording every processed event.
type MemoryStore struct {
	mu        sync.RWMutex
	docs      map[memoryKey]*memoryDocument
	positions map[Index]int64
	indexes   map[Index]bool
	encoders  map[Index]map[string]bool
}

// NewMemoryStore creates an empty in-memory Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		docs:      make(map[memoryKey]*memoryDocument),
		positions: make(map[Index]int64),
		indexes:   make(map[Index]bool),
		encoders:  make(map[Index]map[string]bool),
	}
}

// ApplyEvent applies the event's actions under the store lock, mirroring the
// PostgreSQL store's per-event atomicity: the event's mutations are staged
// first and committed together with the position advance, so a failing action
// applies nothing from the event.
func (m *MemoryStore) ApplyEvent(_ context.Context, index Index, eventID int64, actions []EmbedAction) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	staged, encodersSeen, err := stageActions(index, eventID, actions)
	if err != nil {
		return err
	}

	// Commit pass: the indexes row appears on the first processed event — even
	// when it produced no actions — mirroring the positions FK requirement.
	m.indexes[index] = true
	if m.encoders[index] == nil {
		m.encoders[index] = make(map[string]bool)
	}
	for encoder := range encodersSeen {
		m.encoders[index][encoder] = true
	}
	for _, mutation := range staged {
		if mutation.set {
			m.docs[mutation.key] = mutation.document
		} else {
			delete(m.docs, mutation.key)
		}
	}

	// Monotonic guard: the position only advances.
	if eventID > m.positions[index] {
		m.positions[index] = eventID
	}
	return nil
}

// stagedMutation is one action translated to a set or delete of a current
// embedding, applied only once every action of the event has staged.
type stagedMutation struct {
	key      memoryKey
	set      bool
	document *memoryDocument
}

// stageActions translates every action up front so an unknown action type
// fails the whole event before any mutation lands.
func stageActions(index Index, eventID int64, actions []EmbedAction) ([]stagedMutation, map[string]bool, error) {
	staged := make([]stagedMutation, 0, len(actions))
	encodersSeen := make(map[string]bool)
	for _, action := range actions {
		key := memoryKey{index: index, encoder: actionEncoder(action), identity: actionIdentity(action)}
		var mutation stagedMutation
		switch a := action.(type) {
		case AppendEmbedding:
			mutation = stagedMutation{key: key, set: true, document: &memoryDocument{eventID: eventID, text: a.Text, metadata: a.Metadata, vector: a.Vector}}
			encodersSeen[a.Encoder] = true
		case ReplaceEmbeddings:
			mutation = stagedMutation{key: key, set: true, document: &memoryDocument{eventID: eventID, text: a.Text, metadata: a.Metadata, vector: a.Vector}}
			encodersSeen[a.Encoder] = true
		case DeleteEmbeddings:
			mutation = stagedMutation{key: key, set: false}
		default:
			return nil, nil, fmt.Errorf("unknown embed action type %T", action)
		}
		staged = append(staged, mutation)
	}
	return staged, encodersSeen, nil
}

// validateScope holds the search-target checks shared by ResolveScope and
// Search: the dimension needs a table, the index must have been written, and
// the encoder must be registered for it — the same pure-lookup contract as
// the PostgreSQL store.
func (m *MemoryStore) validateScope(index Index, encoder string, dimension int) error {
	if _, err := tableForDimension(dimension); err != nil {
		return err
	}
	if !m.indexes[index] {
		return &IndexNotFoundError{Index: index}
	}
	if !m.encoders[index][encoder] {
		return &EncoderNotRegisteredError{Index: index, Encoder: encoder}
	}
	return nil
}

// ResolveScope validates a search target without embedding, mirroring the
// PostgreSQL store's pure-lookup gate: unknown targets are errors, never
// implicit registrations.
func (m *MemoryStore) ResolveScope(_ context.Context, index Index, encoder string, dimension int) error {
	return m.validateScope(index, encoder, dimension)
}

// Search ranks the index/encoder scope by cosine similarity to the query,
// most-similar-first, honoring minScore and subset-matching predicates like
// the PostgreSQL store. Unsupported dimensions fail with the same
// schema-constraint error the physical store surfaces.
func (m *MemoryStore) Search(_ context.Context, index Index, encoder string, dimension int, query []float32, topK int, minScore float32, predicates map[string]interface{}) ([]SearchResult, error) {
	if err := m.validateScope(index, encoder, dimension); err != nil {
		return nil, err
	}

	if topK <= 0 {
		topK = 10
	}

	results := m.collectMatching(index, encoder, query, minScore, predicates)
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score == results[j].Score {
			return results[i].EventID < results[j].EventID
		}
		return results[i].Score > results[j].Score
	})
	if len(results) > topK {
		results = results[:topK]
	}
	return results, nil
}

// collectMatching scans the stored documents under the (index, encoder)
// scope, keeping those matching the similarity threshold and predicates.
func (m *MemoryStore) collectMatching(index Index, encoder string, query []float32, minScore float32, predicates map[string]interface{}) []SearchResult {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var results []SearchResult
	for key, doc := range m.docs {
		if key.index != index || key.encoder != encoder {
			continue
		}
		score := cosineSimilarity(query, doc.vector)
		if minScore > 0 && score < minScore {
			continue
		}
		if !metadataSubset(predicates, doc.metadata) {
			continue
		}
		results = append(results, SearchResult{
			EventID:  doc.eventID,
			Identity: key.identity,
			Text:     doc.text,
			Metadata: doc.metadata,
			Score:    score,
		})
	}
	return results
}

// Position reports the index's last processed event ID.
func (m *MemoryStore) Position(_ context.Context, index Index) (int64, error) {
	if !m.indexes[index] {
		return 0, &IndexNotFoundError{Index: index}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.positions[index], nil
}

func actionEncoder(action EmbedAction) string {
	switch a := action.(type) {
	case AppendEmbedding:
		return a.Encoder
	case ReplaceEmbeddings:
		return a.Encoder
	case DeleteEmbeddings:
		return a.Encoder
	default:
		return ""
	}
}

func actionIdentity(action EmbedAction) string {
	switch a := action.(type) {
	case AppendEmbedding:
		return a.Identity
	case ReplaceEmbeddings:
		return a.Identity
	case DeleteEmbeddings:
		return a.Identity
	default:
		return ""
	}
}

// cosineSimilarity computes the cosine similarity of two equal-length vectors:
// a similarity where higher is more similar, matching the PostgreSQL store's
// score = 1 - cosine distance.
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

// metadataSubset reports whether every predicate entry is present and equal in
// the stored metadata — the JSONB containment analog.
func metadataSubset(predicates, metadata map[string]interface{}) bool {
	for k, want := range predicates {
		got, ok := metadata[k]
		if !ok || fmt.Sprint(got) != fmt.Sprint(want) {
			return false
		}
	}
	return true
}
