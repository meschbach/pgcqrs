package semanticsearch

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
)

// client_options.go does functional options and their validation. It must not resolve a backend or
// start a pump; those stay in backend.go, query.go, and worker.go.

// WorkerOption configures a worker created by WithWorker.
type WorkerOption interface {
	applyWorker(*workerConfig)
}

// QueryOption configures a query client created by WithQuery.
type QueryOption interface {
	applyQuery(*queryConfig)
}

// ClientOption is accepted by both WithWorker and WithQuery for shared
// settings such as the memory backend and the observability holder label.
type ClientOption interface {
	WorkerOption
	QueryOption
}

type workerConfig struct {
	handlers []kindHandler
	holder   string
	store    VectorStore
	ttl      time.Duration
}

// kindHandler binds one declared event kind to the callback that projects it.
type kindHandler struct {
	kind    string
	handler EventHandler
}

type queryConfig struct {
	holder string
	store  VectorStore
}

type clientOptionFunc func(*workerConfig, *queryConfig)

func (f clientOptionFunc) applyWorker(c *workerConfig) { f(c, nil) }
func (f clientOptionFunc) applyQuery(c *queryConfig)   { f(nil, c) }

// WithMemory overrides the system-configured vector backend. Memory systems
// auto-configure an in-memory backend shared by their worker and query clients.
func WithMemory(store VectorStore) ClientOption {
	return clientOptionFunc(func(worker *workerConfig, query *queryConfig) {
		if worker != nil {
			worker.store = store
		}
		if query != nil {
			query.store = store
		}
	})
}

// WithHolder sets an observability label for whoever holds the consumer lock.
// It never changes the deterministic consumer name, lock partition, or stored
// position. Defaults to the consumer name derived from the index.
func WithHolder(name string) ClientOption {
	return clientOptionFunc(func(worker *workerConfig, query *queryConfig) {
		if worker != nil {
			worker.holder = name
		}
		if query != nil {
			query.holder = name
		}
	})
}

// OnKind declares one event kind and installs the typed projection callback that projects it. The
// raw payload is decoded into T before the callback runs, so handlers work with domain types rather
// than JSON. The callback receives one event at a time and returns mutations (nil or empty means
// Skip); the pump advances only after the resulting store apply succeeds. The same callback may be
// registered for several kinds, but a kind may be registered only once. Events of undeclared kinds
// stay invisible to the index and never advance its position. Use [OnRawKind] for payloads that
// cannot be represented by one Go type.
func OnKind[T any](
	kind string,
	handler func(ctx context.Context, envelope v1.Envelope, event *T) (*vector.Mutations, error),
) WorkerOption {
	return workerOptionFunc(func(c *workerConfig) {
		if handler == nil {
			c.handlers = append(c.handlers, kindHandler{kind: kind})
			return
		}
		c.handlers = append(c.handlers, kindHandler{
			kind: kind,
			handler: func(ctx context.Context, envelope v1.Envelope, rawJSON json.RawMessage) (*vector.Mutations, error) {
				var event T
				if err := json.Unmarshal(rawJSON, &event); err != nil {
					return nil, fmt.Errorf("decode %q event: %w", kind, err)
				}
				return handler(ctx, envelope, &event)
			},
		})
	})
}

// OnRawKind declares one event kind and installs a callback that receives the raw JSON payload.
// Prefer [OnKind] so projections consume domain types; use this when one kind carries payloads that
// cannot be modeled by a single Go type.
func OnRawKind(kind string, handler EventHandler) WorkerOption {
	return workerOptionFunc(func(c *workerConfig) {
		c.handlers = append(c.handlers, kindHandler{kind: kind, handler: handler})
	})
}

// WithTTL overrides the consumer-lock TTL used by the worker's pump.
func WithTTL(ttl time.Duration) WorkerOption {
	return workerOptionFunc(func(c *workerConfig) { c.ttl = ttl })
}

// kindHandlers is the validated registration set: kinds sorted for a stable query2 request and
// each kind's callback.
type kindHandlers struct {
	kinds    []string
	handlers map[string]EventHandler
}

// validated returns the registration set after rejecting missing, empty, nil, and duplicate
// entries. Kind order is normalized so the query2 request does not depend on option order.
func (c workerConfig) validated() (*kindHandlers, error) {
	if len(c.handlers) == 0 {
		return nil, &vector.ValidationError{Message: "worker requires at least one OnKind registration"}
	}
	set := &kindHandlers{handlers: make(map[string]EventHandler, len(c.handlers))}
	for _, registration := range c.handlers {
		if err := set.add(registration); err != nil {
			return nil, err
		}
	}
	set.kinds = make([]string, 0, len(set.handlers))
	for kind := range set.handlers {
		set.kinds = append(set.kinds, kind)
	}
	sort.Strings(set.kinds)
	return set, nil
}

func (s *kindHandlers) add(registration kindHandler) error {
	if registration.kind == "" {
		return &vector.ValidationError{Message: "worker event kind must not be empty"}
	}
	if registration.handler == nil {
		return &vector.ValidationError{
			Message: fmt.Sprintf("worker handler for kind %q must not be nil", registration.kind),
		}
	}
	if _, exists := s.handlers[registration.kind]; exists {
		return &vector.ValidationError{
			Message: fmt.Sprintf("worker kind %q registered more than once", registration.kind),
		}
	}
	s.handlers[registration.kind] = registration.handler
	return nil
}

type workerOptionFunc func(*workerConfig)

func (f workerOptionFunc) applyWorker(c *workerConfig) { f(c) }

// SearchOption shapes one query client Search call.
type SearchOption interface {
	applySearch(*searchConfig)
}

type searchOptionFunc func(*searchConfig)

func (f searchOptionFunc) applySearch(c *searchConfig) { f(c) }

type searchConfig struct {
	topK        int
	minScore    float32
	hasMinScore bool
	predicates  map[string]any
	after       int64
	until       int64
	hasUntil    bool
	timeout     time.Duration
}

// validate rejects negative limits and wait budgets before a request is sent.
func (c searchConfig) validate() error {
	if c.topK < 0 {
		return &vector.ValidationError{Message: "top_k must be non-negative"}
	}
	if c.timeout < 0 {
		return &vector.ValidationError{Message: "until-indexed timeout must be non-negative"}
	}
	return nil
}

// TopK limits the number of returned results. Zero selects the service default.
func TopK(count int) SearchOption {
	return searchOptionFunc(func(c *searchConfig) { c.topK = count })
}

// MinScore excludes results whose cosine similarity is below score. Supplying
// it (including score 0) applies a threshold; omitting it applies no filter.
func MinScore(score float32) SearchOption {
	return searchOptionFunc(func(c *searchConfig) { c.minScore = score; c.hasMinScore = true })
}

// Predicates adds a JSON-object containment filter over result metadata.
func Predicates(predicates map[string]any) SearchOption {
	return searchOptionFunc(func(c *searchConfig) { c.predicates = predicates })
}

// After reports Stale when the index has not reached eventID, without waiting.
// It is ignored when UntilIndexed is also supplied.
func After(eventID int64) SearchOption {
	return searchOptionFunc(func(c *searchConfig) { c.after = eventID })
}

// UntilIndexed waits server-side until the index reaches eventID or timeout
// elapses. A zero timeout disables waiting; an unsatisfied target reports
// Timeout. It takes precedence over After.
func UntilIndexed(eventID int64, timeout time.Duration) SearchOption {
	return searchOptionFunc(func(c *searchConfig) {
		c.until = eventID
		c.timeout = timeout
		c.hasUntil = true
	})
}
