package semanticsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"

	"github.com/meschbach/pgcqrs/pkg/indexer"
	semanticsearchpb "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/grpc"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Status reports whether a search satisfied its version constraints.
type Status int

const (
	// StatusOK means no version constraint is outstanding.
	StatusOK Status = iota
	// StatusStale means an After constraint is behind the index position.
	StatusStale
	// StatusTimeout means an UntilIndexed wait expired before its target.
	StatusTimeout
)

// String returns a readable status name.
func (s Status) String() string {
	switch s {
	case StatusOK:
		return "OK"
	case StatusStale:
		return "Stale"
	case StatusTimeout:
		return "Timeout"
	default:
		return fmt.Sprintf("Status(%d)", int(s))
	}
}

// SearchResults is the domain-facing shape of one vector search.
type SearchResults struct {
	Results            []SearchResult
	Status             Status
	LastIndexedEventID int64
	Encoding           Encoding
}

// WorkerClient is the lifecycle handle returned by WithWorker. It owns the
// pump and runs the BYO projection callback synchronously with store applies.
type WorkerClient interface {
	Apply(ctx context.Context, eventID int64, mutations *Mutations) error
	Skip(ctx context.Context, eventID int64, reason string) error
	WaitForState(ctx context.Context, target indexer.PumpState) error
	State() indexer.PumpState
	Close() error
	LastError() error
	Errors() <-chan error
}

// QueryClient issues vector searches and version reads for one index.
type QueryClient interface {
	Search(ctx context.Context, encoding Encoding, query []float32, opts ...SearchOption) (*SearchResults, error)
	Version(ctx context.Context) (int64, error)
	Close() error
}

// envLock guards reads of the endpoint override so tests can pin the process
// environment while parallel clients are being constructed.
var envLock sync.Mutex

type backendKind int

const (
	backendGRPC backendKind = iota
	backendMemory
)

type resolvedBackend struct {
	kind      backendKind
	conn      *grpc.ClientConn
	ownedConn *grpc.ClientConn
	store     Store
}

// resolveBackend applies the override before any other resolution so query-only
// hosts can use an HTTP pgcqrs transport with a dedicated endpoint. An explicit
// WithMemory store is then authoritative; transport features are consulted only
// when neither an endpoint override nor an explicit store was supplied.
func resolveBackend(sys *v1.System, store Store) (resolvedBackend, error) {
	if sys == nil || sys.Transport == nil {
		return resolvedBackend{}, errors.New("semantic search requires a pgcqrs system transport")
	}
	envLock.Lock()
	override := v1.SemanticSearchServiceURL()
	envLock.Unlock()
	if override != "" {
		conn, err := v1.DialGRPC(override)
		if err != nil {
			return resolvedBackend{}, fmt.Errorf("dial semantic search service: %w", err)
		}
		return resolvedBackend{kind: backendGRPC, conn: conn, ownedConn: conn}, nil
	}
	if store != nil {
		return resolvedBackend{kind: backendMemory, store: store}, nil
	}
	return resolveTransport(sys.Transport, store)
}

func resolveTransport(transport v1.Transport, store Store) (resolvedBackend, error) {
	feature, ok := transport.(v1.SemanticSearchFeature)
	if !ok {
		return resolvedBackend{}, fmt.Errorf(
			"transport %T has no semantic-search connectivity; set PGCQRS_SEMANTIC_SEARCH_SERVICE_URL or supply WithMemory", transport)
	}
	connectivity := feature.SemanticSearchConnectivity()
	switch {
	case connectivity.GRPC != nil:
		return resolvedBackend{kind: backendGRPC, conn: connectivity.GRPC}, nil
	case connectivity.Memory:
		if store == nil {
			return resolvedBackend{}, errors.New("memory semantic search requires WithMemory(store): the transport only advertises in-process connectivity")
		}
		return resolvedBackend{kind: backendMemory, store: store}, nil
	default:
		return resolvedBackend{}, fmt.Errorf("transport %T exposes no semantic-search backend (grpc or memory)", transport)
	}
}

// close releases only a connection the client dialed itself.
func (b resolvedBackend) close() error {
	if b.ownedConn == nil {
		return nil
	}
	return b.ownedConn.Close()
}

func wireScope(index Index) *semanticsearchpb.IndexScope {
	return &semanticsearchpb.IndexScope{
		Domain: index.Domain,
		Stream: index.Stream,
		Index:  index.Name,
	}
}

func wireEncoding(encoding Encoding) (*semanticsearchpb.Encoding, error) {
	if encoding.Dimension <= 0 || encoding.Dimension > math.MaxUint32 {
		return nil, &ValidationError{Message: fmt.Sprintf("invalid encoding dimension %d", encoding.Dimension)}
	}
	return &semanticsearchpb.Encoding{Encoder: encoding.Encoder, Dimension: uint32(encoding.Dimension)}, nil
}

func domainEncoding(encoding *semanticsearchpb.Encoding) Encoding {
	if encoding == nil {
		return Encoding{}
	}
	return Encoding{Encoder: encoding.GetEncoder(), Dimension: int(encoding.GetDimension())}
}

func marshalObject(value map[string]any, field string) ([]byte, error) {
	if value == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, &ValidationError{Message: fmt.Sprintf("%s could not be encoded as JSON: %v", field, err)}
	}
	return encoded, nil
}

func unmarshalObject(raw []byte, field string) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, &ValidationError{Message: fmt.Sprintf("%s is not a JSON object: %v", field, err)}
	}
	return value, nil
}

func wireStatus(statusCode semanticsearchpb.SearchStatus) (Status, error) {
	switch statusCode {
	case semanticsearchpb.SearchStatus_SEARCH_STATUS_OK:
		return StatusOK, nil
	case semanticsearchpb.SearchStatus_SEARCH_STATUS_STALE:
		return StatusStale, nil
	case semanticsearchpb.SearchStatus_SEARCH_STATUS_TIMEOUT:
		return StatusTimeout, nil
	default:
		return StatusOK, fmt.Errorf("unknown semantic-search status %d", int(statusCode))
	}
}

// translateError maps transport errors onto context errors and domain error
// types while keeping the remote message readable.
func translateError(ctx context.Context, err error, index Index, encoding Encoding) error {
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return errors.Join(ctxErr, err)
	}
	st, ok := status.FromError(err)
	if !ok {
		return fmt.Errorf("semantic search: %w", err)
	}
	return translateStatusError(st, index, encoding)
}

func translateStatusError(st *status.Status, index Index, encoding Encoding) error {
	if st.Code() == codes.OK {
		return nil
	}
	message := st.Message()
	if st.Code() == codes.Canceled {
		return fmt.Errorf("%w: %s", context.Canceled, message)
	}
	if st.Code() == codes.DeadlineExceeded {
		return fmt.Errorf("%w: %s", context.DeadlineExceeded, message)
	}
	if st.Code() == codes.NotFound {
		return notFoundError(message, index, encoding)
	}
	if st.Code() == codes.InvalidArgument {
		return invalidArgumentError(message, encoding)
	}
	return fmt.Errorf("semantic search: %s", message)
}

func notFoundError(message string, index Index, encoding Encoding) error {
	if strings.Contains(message, "encoding") && encoding.Dimension > 0 {
		return &EncodingNotFoundError{Index: index, Encoding: encoding}
	}
	if strings.Contains(message, "index not found") {
		return &IndexNotFoundError{Index: index}
	}
	return fmt.Errorf("semantic search: %s", message)
}

func invalidArgumentError(message string, encoding Encoding) error {
	if strings.Contains(message, "unsupported") && encoding.Dimension > 0 {
		return &UnsupportedDimensionError{Dimension: encoding.Dimension}
	}
	return &ValidationError{Message: message}
}
