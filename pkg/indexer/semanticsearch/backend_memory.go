package semanticsearch

import (
	"context"
	"errors"
	"time"
)

// memoryBackend executes semantic-search operations against a shared in-process
// Store. It owns framework-side version waits because no service notifier exists.
// The Store is owned by the system or an explicit WithMemory option.
type memoryBackend struct {
	store Store
}

// Apply normalizes skip and empty outcomes so the store advances position.
func (b *memoryBackend) Apply(ctx context.Context, index Index, eventID int64, outcome applyOutcome) error {
	mutations := outcome.mutations
	if outcome.skip || mutations == nil {
		mutations = &Mutations{}
	}
	return b.store.Apply(ctx, index, eventID, mutations)
}

// Search resolves version status locally before querying the shared store.
func (b *memoryBackend) Search(
	ctx context.Context, index Index, encoding Encoding, query []float32, cfg searchConfig,
) (*SearchResults, error) {
	position, missing, err := memoryPosition(ctx, b.store, index)
	if err != nil {
		return nil, translateError(ctx, err, index, encoding)
	}
	if missing && noVersionConstraint(cfg) {
		return nil, &IndexNotFoundError{Index: index}
	}
	status, position, err := memorySearchStatus(ctx, b.store, index, position, cfg)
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
	results, err := b.store.Search(ctx, index, encoding, query, cfg.topK, cfg.minScore, cfg.predicates)
	if err != nil {
		return nil, translateError(ctx, err, index, encoding)
	}
	return &SearchResults{Results: results, Status: status, LastIndexedEventID: position, Encoding: encoding}, nil
}

// Version reports the shared store's current position.
func (b *memoryBackend) Version(ctx context.Context, index Index) (int64, error) {
	version, _, err := memoryPosition(ctx, b.store, index)
	if err != nil {
		return 0, translateError(ctx, err, index, Encoding{})
	}
	return version, nil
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
