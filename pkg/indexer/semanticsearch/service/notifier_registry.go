package service

import (
	"context"
	"fmt"
	"sync"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
)

// notifier_registry.go does process-local, index-scoped version notification. It does not persist
// versions, share state across service instances, or carry consumer names on the wire.

// consumerName derives the deterministic consumer identity shared by clients
// and services. It is never carried as an RPC field.
func consumerName(index vector.Index) string {
	return fmt.Sprintf("semanticsearch-%s.%s.%s", index.Domain, index.Stream, index.Name)
}

// NotifierRegistry holds process-local version notifiers, one per index
// consumer name. A service instance must be the active instance for an index
// because notifications are not shared across processes.
type NotifierRegistry struct {
	mu        sync.RWMutex
	notifiers map[string]*versionNotifier
}

// NewNotifierRegistry creates an empty registry of index-scoped notifiers.
func NewNotifierRegistry() *NotifierRegistry {
	return &NotifierRegistry{notifiers: make(map[string]*versionNotifier)}
}

var defaultNotifiers = NewNotifierRegistry()

func selectedRegistry(registries []*NotifierRegistry) *NotifierRegistry {
	if len(registries) > 0 && registries[0] != nil {
		return registries[0]
	}
	return defaultNotifiers
}

// WaitForVersion blocks until the index reaches target or ctx ends. It returns
// true when the target has been reached, even if ctx ended at the same time.
func (r *NotifierRegistry) WaitForVersion(ctx context.Context, index vector.Index, target int64) (bool, error) {
	return r.notifier(index).WaitForVersion(ctx, target)
}

// Notify records a committed version and wakes waiters targeting that index.
func (r *NotifierRegistry) Notify(index vector.Index, version int64) {
	r.notifier(index).Notify(version)
}

func (r *NotifierRegistry) notifier(index vector.Index) *versionNotifier {
	key := consumerName(index)
	r.mu.RLock()
	notifier := r.notifiers[key]
	r.mu.RUnlock()
	if notifier != nil {
		return notifier
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if notifier = r.notifiers[key]; notifier == nil {
		notifier = newVersionNotifier()
		r.notifiers[key] = notifier
	}
	return notifier
}

type versionNotifier struct {
	mu          sync.Mutex
	lastVersion int64
	changed     chan struct{}
}

func newVersionNotifier() *versionNotifier {
	return &versionNotifier{lastVersion: -1, changed: make(chan struct{})}
}

func (n *versionNotifier) WaitForVersion(ctx context.Context, target int64) (bool, error) {
	for {
		n.mu.Lock()
		reached := n.lastVersion >= target
		changed := n.changed
		n.mu.Unlock()
		if reached {
			return true, nil
		}

		select {
		case <-changed:
		case <-ctx.Done():
			n.mu.Lock()
			reached = n.lastVersion >= target
			n.mu.Unlock()
			if reached {
				return true, nil
			}
			return false, ctx.Err()
		}
	}
}

func (n *versionNotifier) Notify(version int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if version <= n.lastVersion {
		return
	}
	n.lastVersion = version
	close(n.changed)
	n.changed = make(chan struct{})
}
