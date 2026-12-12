package semanticsearch

import (
	"context"
	"errors"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
)

// backend_memory.go does the in-process backend and framework-side position waits. It must not own
// the store or provide service notifications; those belong to the caller and service package.

// memoryBackend executes semantic-search operations against a shared in-process
// VectorStore. It owns framework-side version waits because no service notifier exists.
// until_version waits re-check store.Position internally (10 ms interval);
// callers never poll. This differs from the semantic-search service, which uses
// service.NotifierRegistry; pure in-memory mode has no service. An in-memory
// service runtime still uses service.NotifierRegistry. The VectorStore is owned
// by the system or an explicit WithMemory option.
type memoryBackend struct {
	store VectorStore
}

// Apply normalizes skip and empty outcomes so the store advances position.
func (b *memoryBackend) Apply(ctx context.Context, index vector.Index, eventID int64, outcome applyOutcome) error {
	if err := outcome.validate(); err != nil {
		return err
	}
	mutations := outcome.mutations
	if outcome.skip || mutations == nil {
		mutations = &vector.Mutations{}
	}
	return b.store.Apply(ctx, index, eventID, mutations)
}

// Search resolves version status locally before querying the shared store.
func (b *memoryBackend) Search(
	ctx context.Context, index vector.Index, encoding vector.Encoding, query []float32, cfg searchConfig,
) (*SearchResults, error) {
	// Predicates must be a JSON-object map; reject unserializable values
	// instead of silently returning no match, matching service validation.
	if _, err := vector.NormalizeMetadata(cfg.predicates); err != nil {
		return nil, err
	}
	position, missing, err := memoryPosition(ctx, b.store, index)
	if err != nil {
		return nil, err
	}
	if missing && noVersionConstraint(cfg) {
		return nil, &vector.IndexNotFoundError{Index: index}
	}
	status, position, err := memorySearchStatus(ctx, b.store, index, position, cfg)
	if err != nil {
		return nil, err
	}
	if deferredMemoryStatus(missing, status) {
		return &SearchResults{
			Results:            []vector.SearchResult{},
			Status:             status,
			LastIndexedEventID: position,
			Encoding:           encoding,
		}, nil
	}
	results, err := b.store.Search(ctx, index, encoding, query, cfg.topK, memoryMinScore(cfg), cfg.predicates)
	if err != nil {
		return nil, err
	}
	return &SearchResults{Results: results, Status: status, LastIndexedEventID: position, Encoding: encoding}, nil
}

// Version reports the shared store's current position.
func (b *memoryBackend) Version(ctx context.Context, index vector.Index) (int64, error) {
	version, _, err := memoryPosition(ctx, b.store, index)
	if err != nil {
		return 0, err
	}
	return version, nil
}

func noVersionConstraint(cfg searchConfig) bool {
	return !cfg.hasUntil && cfg.after == 0
}

func deferredMemoryStatus(missing bool, status Status) bool {
	return missing && status != StatusOK
}

func memoryPosition(
	ctx context.Context,
	store VectorStore,
	index vector.Index,
) (position int64, missing bool, err error) {
	position, err = store.Position(ctx, index)
	var notFound *vector.IndexNotFoundError
	if errors.As(err, &notFound) {
		return 0, true, nil
	}
	return position, false, err
}

func memorySearchStatus(
	ctx context.Context, store VectorStore, index vector.Index, position int64, cfg searchConfig,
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
// stores; callers never poll. It internally re-checks store.Position every
// 10 ms until target is reached or timeout elapses (not service.NotifierRegistry).
// A zero budget checks the position once.
func waitForPosition(
	ctx context.Context,
	store VectorStore,
	index vector.Index,
	target int64,
	timeout time.Duration,
) (bool, error) {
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

// memoryMinScore returns the min-score threshold for the in-process store:
// vector.NoMinScore when min-score was not supplied, otherwise the configured value.
func memoryMinScore(cfg searchConfig) float32 {
	if !cfg.hasMinScore {
		return vector.NoMinScore
	}
	return cfg.minScore
}
