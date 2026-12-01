package semanticsearch

import (
	"time"

	"github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/vector"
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
	kinds   []string
	holder  string
	store   VectorStore
	ttl     time.Duration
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

// WithKinds declares the event kinds the worker projects. Each kind becomes
// one query2.OnKind registration; events of other kinds stay invisible to the
// index and never advance its position.
func WithKinds(kinds ...string) WorkerOption {
	return workerOptionFunc(func(c *workerConfig) { c.kinds = append(c.kinds, kinds...) })
}

// WithTTL overrides the consumer-lock TTL used by the worker's pump.
func WithTTL(ttl time.Duration) WorkerOption {
	return workerOptionFunc(func(c *workerConfig) { c.ttl = ttl })
}

// WithHandler installs the BYO callback for declared-kind events. The callback
// receives one event at a time, returns mutations (nil or empty means Skip),
// and the pump advances only after the resulting store apply succeeds. Without
// a handler every declared-kind event is skipped.
func WithHandler(fn EventHandler) WorkerOption {
	return workerOptionFunc(func(c *workerConfig) { c.handler = fn })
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
	topK       int
	minScore   float32
	predicates map[string]any
	after      int64
	until      int64
	hasUntil   bool
	timeout    time.Duration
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

// MinScore excludes results whose cosine similarity is below score.
func MinScore(score float32) SearchOption {
	return searchOptionFunc(func(c *searchConfig) { c.minScore = score })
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
