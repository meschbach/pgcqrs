package service

import (
	"context"

	storage2 "github.com/meschbach/pgcqrs/internal/service/storage"
	"github.com/meschbach/pgcqrs/pkg/ipc"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	grpcodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// grpcAdmin implements the ipc.AdminServer interface
type grpcAdmin struct {
	ipc.UnimplementedAdminServer
	core *storage2.Repository
}

// grpcStatusFromErr maps storage-layer errors to standard gRPC status codes per
// design decision 10. Business-logic outcomes (DELETED/DRY_RUN/NOT_FOUND) are
// returned in the response status; infrastructure errors become gRPC codes.
func grpcStatusFromErr(err error) error {
	if err == nil {
		return nil
	}
	return status.Error(grpcodes.Internal, err.Error())
}

// DeleteDomain handles the DeleteDomain RPC
func (g *grpcAdmin) DeleteDomain(ctx context.Context, in *ipc.DeleteDomainRequest) (*ipc.DeleteDomainResponse, error) {
	ctx, span := tracer.Start(ctx, "grpcAdmin.DeleteDomain", trace.WithAttributes(
		attribute.String("domain", in.Domain),
		attribute.Bool("dry_run", in.DryRun),
	))
	defer span.End()

	opts := storage2.DeleteOptions{
		DryRun: in.DryRun,
	}

	result, err := g.core.DeleteDomain(ctx, in.Domain, opts)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "delete domain failed")
		return nil, grpcStatusFromErr(err)
	}

	return &ipc.DeleteDomainResponse{
		Status:         ipc.DeleteStatus(int32(result.Status)), //nolint:gosec // status values are small constants
		StreamsDeleted: result.StreamsDeleted,
		EventsDeleted:  result.EventsDeleted,
	}, nil
}

// DeleteStream handles the DeleteStream RPC
func (g *grpcAdmin) DeleteStream(ctx context.Context, in *ipc.DeleteStreamRequest) (*ipc.DeleteStreamResponse, error) {
	ctx, span := tracer.Start(ctx, "grpcAdmin.DeleteStream", trace.WithAttributes(
		attribute.String("domain", in.Domain),
		attribute.String("stream", in.Stream),
		attribute.Bool("dry_run", in.DryRun),
	))
	defer span.End()

	opts := storage2.DeleteOptions{
		DryRun: in.DryRun,
	}

	result, err := g.core.DeleteStream(ctx, in.Domain, in.Stream, opts)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "delete stream failed")
		return nil, grpcStatusFromErr(err)
	}

	return &ipc.DeleteStreamResponse{
		Status:        ipc.DeleteStatus(int32(result.Status)), //nolint:gosec // status values are small constants
		EventsDeleted: result.EventsDeleted,
	}, nil
}
