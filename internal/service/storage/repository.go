package storage

import (
	"context"
	"encoding/json"
	"errors"
	"iter"

	"github.com/jackc/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Repository wraps a Postgres database as a document repository
type Repository struct {
	pg *pgxpool.Pool
}

// RepositoryWithPool creates a new Repository using the given pgxpool.Pool.
func RepositoryWithPool(pg *pgxpool.Pool) *Repository {
	return &Repository{pg: pg}
}

// DeleteOptions holds options for delete operations.
type DeleteOptions struct {
	// DryRun when true, performs a dry-run that only counts what would be deleted
	DryRun bool
}

// DeleteStatus represents the outcome of a deletion operation.
type DeleteStatus int

const (
	// DeleteStatusDeleted indicates the resource was successfully deleted.
	DeleteStatusDeleted DeleteStatus = iota + 1
	// DeleteStatusDryRun indicates a dry-run was performed (no actual deletion).
	DeleteStatusDryRun
	// DeleteStatusNotFound indicates the resource was not found.
	DeleteStatusNotFound
)

// DeleteResult holds the result of a delete operation.
type DeleteResult struct {
	Status         DeleteStatus
	StreamsDeleted int64
	EventsDeleted  int64
}

// DeleteDomain deletes a domain and all its dependent data.
// Returns the delete result with status and counts.
func (r *Repository) DeleteDomain(ctx context.Context, domain string, opts DeleteOptions) (*DeleteResult, error) {
	ctx, span := tracer.Start(ctx, "repository.DeleteDomain", trace.WithAttributes(
		attribute.String("domain", domain),
		attribute.Bool("dry_run", opts.DryRun),
	))
	defer span.End()

	if opts.DryRun {
		return r.dryRunDeleteDomain(ctx, domain)
	}
	return r.executeDeleteDomain(ctx, domain)
}

func (r *Repository) dryRunDeleteDomain(ctx context.Context, domain string) (*DeleteResult, error) {
	// Count streams in the domain
	var streamCount int64
	err := r.pg.QueryRow(ctx,
		`SELECT COUNT(*) FROM events_stream WHERE app = $1`, domain).Scan(&streamCount)
	if err != nil {
		return nil, &OperationError{Operation: "count streams for dry-run", Underlying: err}
	}

	// Count events in the domain's streams
	var eventCount int64
	err = r.pg.QueryRow(ctx, `
		SELECT COUNT(*) FROM events
		WHERE stream_id IN (SELECT id FROM events_stream WHERE app = $1)
	`, domain).Scan(&eventCount)
	if err != nil {
		return nil, &OperationError{Operation: "count events for dry-run", Underlying: err}
	}

	if streamCount == 0 {
		return &DeleteResult{
			Status:         DeleteStatusNotFound,
			StreamsDeleted: 0,
			EventsDeleted:  0,
		}, nil
	}

	return &DeleteResult{
		Status:         DeleteStatusDryRun,
		StreamsDeleted: streamCount,
		EventsDeleted:  eventCount,
	}, nil
}

func (r *Repository) executeDeleteDomain(ctx context.Context, domain string) (*DeleteResult, error) {
	// Use a CTE to atomically count and delete: count events per stream, then delete streams.
	// Returns: streams_deleted, events_deleted
	query := `
		WITH deleted_streams AS (
			DELETE FROM events_stream WHERE app = $1
			RETURNING id
		),
		event_counts AS (
			SELECT COUNT(*) as events_deleted
			FROM events
			WHERE stream_id IN (SELECT id FROM deleted_streams)
		),
		stream_count AS (
			SELECT COUNT(*) as streams_deleted FROM deleted_streams
		)
		SELECT s.streams_deleted, COALESCE(e.events_deleted, 0) as events_deleted
		FROM stream_count s
		CROSS JOIN event_counts e
	`

	var streamsDeleted, eventsDeleted int64
	err := r.pg.QueryRow(ctx, query, domain).Scan(&streamsDeleted, &eventsDeleted)
	if err != nil {
		return nil, &OperationError{Operation: "delete domain with count", Underlying: err}
	}

	if streamsDeleted == 0 {
		return &DeleteResult{
			Status:         DeleteStatusNotFound,
			StreamsDeleted: 0,
			EventsDeleted:  0,
		}, nil
	}

	return &DeleteResult{
		Status:         DeleteStatusDeleted,
		StreamsDeleted: streamsDeleted,
		EventsDeleted:  eventsDeleted,
	}, nil
}

// DeleteStream deletes a single stream and all its dependent data.
// Returns the delete result with status and event count.
func (r *Repository) DeleteStream(ctx context.Context, domain, stream string, opts DeleteOptions) (*DeleteResult, error) {
	ctx, span := tracer.Start(ctx, "repository.DeleteStream", trace.WithAttributes(
		attribute.String("domain", domain),
		attribute.String("stream", stream),
		attribute.Bool("dry_run", opts.DryRun),
	))
	defer span.End()

	if opts.DryRun {
		return r.dryRunDeleteStream(ctx, domain, stream)
	}
	return r.executeDeleteStream(ctx, domain, stream)
}

func (r *Repository) dryRunDeleteStream(ctx context.Context, domain, stream string) (*DeleteResult, error) {
	// Count events in the stream
	var eventCount int64
	err := r.pg.QueryRow(ctx, `
		SELECT COUNT(*) FROM events
		WHERE stream_id = (SELECT id FROM events_stream WHERE app = $1 AND stream = $2)
	`, domain, stream).Scan(&eventCount)
	if err != nil {
		return nil, &OperationError{Operation: "count events for stream dry-run", Underlying: err}
	}

	// Check if stream exists
	var streamExists bool
	err = r.pg.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM events_stream WHERE app = $1 AND stream = $2)`,
		domain, stream).Scan(&streamExists)
	if err != nil {
		return nil, &OperationError{Operation: "check stream exists for dry-run", Underlying: err}
	}

	if !streamExists {
		return &DeleteResult{
			Status:         DeleteStatusNotFound,
			StreamsDeleted: 0,
			EventsDeleted:  0,
		}, nil
	}

	return &DeleteResult{
		Status:         DeleteStatusDryRun,
		StreamsDeleted: 1,
		EventsDeleted:  eventCount,
	}, nil
}

func (r *Repository) executeDeleteStream(ctx context.Context, domain, stream string) (*DeleteResult, error) {
	// Use a CTE to atomically count and delete
	query := `
		WITH deleted_stream AS (
			DELETE FROM events_stream WHERE app = $1 AND stream = $2
			RETURNING id
		),
		event_count AS (
			SELECT COUNT(*) as events_deleted
			FROM events
			WHERE stream_id IN (SELECT id FROM deleted_stream)
		),
		stream_count AS (
			SELECT COUNT(*) as streams_deleted FROM deleted_stream
		)
		SELECT s.streams_deleted, COALESCE(e.events_deleted, 0) as events_deleted
		FROM stream_count s
		CROSS JOIN event_count e
	`

	var streamsDeleted, eventsDeleted int64
	err := r.pg.QueryRow(ctx, query, domain, stream).Scan(&streamsDeleted, &eventsDeleted)
	if err != nil {
		return nil, &OperationError{Operation: "delete stream with count", Underlying: err}
	}

	if streamsDeleted == 0 {
		return &DeleteResult{
			Status:         DeleteStatusNotFound,
			StreamsDeleted: 0,
			EventsDeleted:  0,
		}, nil
	}

	return &DeleteResult{
		Status:         DeleteStatusDeleted,
		StreamsDeleted: streamsDeleted,
		EventsDeleted:  eventsDeleted,
	}, nil
}

// Operation represents a query operation.
type Operation interface {
	append(q *SQLQuery)
	UpdateAfterID(id int64)
}

// OperationResult represents the result of a query operation.
type OperationResult struct {
	Op int
	// Envelope contains the {ID,When}.  NOTE: No other fields are filled in
	Envelope v1.Envelope
	Event    json.RawMessage
}

// Stream returns an iterator over the query results. It builds and executes the
// SQL query eagerly, then yields rows lazily via the returned iterator. This
// eliminates goroutine/channel coordination and makes deadlocks impossible.
func (r *Repository) Stream(ctx context.Context, ops []Operation) iter.Seq2[OperationResult, error] {
	if len(ops) == 0 {
		return func(yield func(OperationResult, error) bool) {
			yield(OperationResult{}, errors.New("no target operations"))
		}
	}

	query := &SQLQuery{}
	query.append("SELECT o.id, o.when_occurred, o.op, o.event, o.kind FROM (")
	first := true
	for _, op := range ops {
		if first {
			first = false
		} else {
			query.append("UNION ALL")
		}
		op.append(query)
	}
	query.append(") as o ORDER BY o.when_occurred ASC")

	queryCtx, span := tracer.Start(ctx, "query")
	span.SetAttributes(attribute.String("dml", query.DML))
	rows, err := r.pg.Query(queryCtx, query.DML, query.Args...)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "query failed")
		span.End()
		return func(yield func(OperationResult, error) bool) {
			yield(OperationResult{}, err)
		}
	}
	span.End()

	return func(yield func(OperationResult, error) bool) {
		defer rows.Close()
		index := 0
		for rows.Next() {
			var out OperationResult
			var when pgtype.Timestamptz
			if err := rows.Scan(&out.Envelope.ID, &when, &out.Op, &out.Event, &out.Envelope.Kind); err != nil {
				scanSpan := trace.SpanFromContext(ctx)
				scanSpan.SetStatus(codes.Error, "failed to scan")
				scanSpan.RecordError(err, trace.WithAttributes(attribute.Int("row", index)))
				yield(OperationResult{}, err)
				return
			}
			out.Envelope.When = v1.FormatEnvelopeWhen(when.Time)
			if !yield(out, nil) {
				return
			}
			index++
		}
	}
}
