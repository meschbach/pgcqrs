package v1

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/meschbach/pgcqrs/pkg/ipc"
	"google.golang.org/grpc"
)

// SetPositionResult contains the result of a SetPosition operation.
type SetPositionResult struct {
	PreviousEventID *int64
	CurrentEventID  int64
}

// ViewConnectivity describes how a Transport exposes view projections. Exactly
// one of the backends is set: Memory indicates projections are served in-process
// by the transport; a non-nil GRPC connection points at the remote gRPC
// services.
type ViewConnectivity struct {
	// GRPC is the remote connection backing the ViewProjectionStore and
	// ViewProjectionConsumer services. Non-nil for remote transports.
	GRPC *grpc.ClientConn
	// Memory indicates projections are served in-process by the transport.
	Memory bool
}

// ViewFeature is implemented by transports that can back view projections.
// The accessor only returns v1-level types so the interface can live in pkg/v1
// without importing downstream projection packages.
type ViewFeature interface {
	ViewConnectivity() ViewConnectivity
}

// LockConnectivity describes how a Transport exposes consumer locks for
// indexer pumps. Exactly one of the backends is set: Memory indicates locks
// are served in-process by the transport; a non-nil GRPC connection points at
// the remote lock service. A transport exposing neither cannot back a pump.
type LockConnectivity struct {
	// GRPC is the remote connection backing the consumer lock service.
	// Non-nil for remote transports.
	GRPC *grpc.ClientConn
	// Memory indicates locks are served in-process by the transport.
	Memory bool
}

// LockWireFeature is implemented by transports that can back indexer pumps
// needing consumer locks. The accessor only returns v1-level types so the
// interface can live in pkg/v1 without importing the indexer foundation.
type LockWireFeature interface {
	LockConnectivity() LockConnectivity
}

// SemanticSearchConnectivity describes how a Transport exposes semantic-search
// store and query services. Memory is only a capability marker; the vector
// backend is supplied explicitly by the client. A non-nil GRPC connection
// points at the co-hosted pgcqrs listener by default.
type SemanticSearchConnectivity struct {
	GRPC   *grpc.ClientConn
	Memory bool
}

// SemanticSearchFeature is implemented by transports that can expose
// semantic-search services. The override endpoint is resolved before this
// feature is consulted, so an override can serve query-only HTTP hosts.
type SemanticSearchFeature interface {
	SemanticSearchConnectivity() SemanticSearchConnectivity
}

// SemanticSearchServiceURL reports the client endpoint override for a dedicated
// semantic-search service. It is distinct from the service's vector-store URL.
func SemanticSearchServiceURL() string {
	return os.Getenv("PGCQRS_SEMANTIC_SEARCH_SERVICE_URL")
}

// Transport defines the interface for different communication mechanisms (e.g. memory, HTTP, gRPC).
type Transport interface {
	EnsureStream(ctx context.Context, domain string, stream string) error
	Submit(ctx context.Context, domain, stream, kind string, event interface{}, opts ...Option) (*Submitted, error)
	GetEvent(ctx context.Context, domain, stream string, id int64, event interface{}) error
	AllEnvelopes(ctx context.Context, domain, stream string) ([]Envelope, error)

	// Query performs a query against the specified domain and stream, using the provided WireQuery for constraints and
	// outputs the result.  This is a historic call site conforming to v1 query semantics.
	Query(ctx context.Context, domain, stream string, query WireQuery, out *WireQueryResult) error
	QueryBatch(ctx context.Context, domain, stream string, query WireQuery, out *WireBatchResults) error
	QueryBatchR2(ctx context.Context, domain, stream string, batch *WireBatchR2Request, out *WireBatchR2Result) error
	Meta(ctx context.Context) (WireMetaV1, error)
	Watch(ctx context.Context, query *ipc.QueryIn) (WatchInternal, error)

	SetPosition(ctx context.Context, domain, stream, consumer string, eventID int64) (*SetPositionResult, error)
	GetPosition(ctx context.Context, domain, stream, consumer string) (int64, bool, error)
	ListConsumers(ctx context.Context, domain, stream string) ([]string, error)
	DeletePosition(ctx context.Context, domain, stream, consumer string) error

	TryAcquire(ctx context.Context, domain, stream, consumer, holder string, ttl time.Duration) (*LockResult, error)
	Release(ctx context.Context, domain, stream, consumer, holder string) error
	GetLock(ctx context.Context, domain, stream, consumer string) (*LockState, bool, error)
	ListLocks(ctx context.Context, domain, stream string) ([]LockState, error)
	HeartbeatWithPosition(ctx context.Context, domain, stream, consumer, holder string, position int64) error
	OnLockRelease(fn func(context.Context, LockReleasedEvent) error) func()
	Close() error
}

// StreamTransport defines methods for basic stream operations.
type StreamTransport interface {
	QueryBatchR2(ctx context.Context, batch *WireBatchR2Request) (*WireBatchR2Result, error)
	//todo: relocate
	Watch(ctx context.Context, query *ipc.QueryIn) (WatchInternal, error)
}

// WireQuery defines the constraints for a stream query.
type WireQuery struct {
	KindConstraint []KindConstraint
	AfterID        *int64
}

// WireQueryResult contains the results of a stream query.
type WireQueryResult struct {
	// Filtered indicates the result has been filtered according to the specified matchers in the query.  If not then the
	// client is responsible for filtering.
	Filtered    bool `json:"filtered"`
	SubsetMatch bool `json:"subsetMatch,omitempty"`
	Matching    []Envelope
}

// KindConstraint describes matching a specific kind of entity.
type KindConstraint struct {
	Kind string          `json:"kind"`
	Eq   []WireMatcherV1 `json:"$eq,omitempty"`
	// MatchSubset is the JSON structure we must match in order to return the target kind
	MatchSubset json.RawMessage `json:"$sub,omitempty"`
}

// WireMatcherV1 describes a query to perform.
type WireMatcherV1 struct {
	// Property represents a path to the JSON property to be tested.
	Property []string `json:"key"`
	// Value represents acceptable values.  At this time only a single value is supported.
	Value []string `json:"in"`
}

// WireMetaV1 represents top-level metadata about the CQRS system.
type WireMetaV1 struct {
	Domains []WireMetaDomainV1 `json:"domains"`
}

// WireMetaDomainV1 represents metadata about a specific domain.
type WireMetaDomainV1 struct {
	Name    string   `json:"name"`
	Streams []string `json:"streams"`
}
