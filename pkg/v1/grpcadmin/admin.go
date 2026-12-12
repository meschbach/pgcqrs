// Package grpcadmin provides a gRPC-only client for the pgcqrs admin service.
//
// This package is low-level plumbing and is not part of the supported public
// API. It exists so tooling such as the pgcqrs CLI can reach administrative
// RPCs that are not yet exposed through the transport-agnostic v1.System
// interface. Prefer v1.System (and its Transport) wherever a feature is
// available there. This package talks directly to gRPC, cannot be used over
// the memory or HTTP transports, and its API may change without notice.
//
// Usage:
//
//	admin, err := grpcadmin.NewAdminClient(grpcadmin.AdminClientConfig{
//	    GRPCHost: "localhost:26001",
//	})
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer admin.Close()
//
//	result, err := admin.DeleteDomain(ctx, "my-domain", false)
package grpcadmin

import (
	"context"
	"errors"

	"github.com/meschbach/pgcqrs/pkg/ipc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// AdminClient provides a high-level interface for administrative operations.
// It encapsulates the gRPC connection and client creation.
type AdminClient struct {
	conn   *grpc.ClientConn
	client ipc.AdminClient
}

// AdminClientConfig holds configuration for creating an AdminClient.
type AdminClientConfig struct {
	// GRPCHost is the gRPC server address (e.g., "localhost:26001").
	GRPCHost string
}

// NewAdminClient creates a new AdminClient connected to the specified gRPC host.
func NewAdminClient(config AdminClientConfig) (*AdminClient, error) {
	if config.GRPCHost == "" {
		return nil, errors.New("grpc host is required")
	}

	conn, err := grpc.NewClient(config.GRPCHost, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}

	return &AdminClient{
		conn:   conn,
		client: ipc.NewAdminClient(conn),
	}, nil
}

// Close closes the underlying gRPC connection.
func (c *AdminClient) Close() error {
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// DeleteDomain deletes a domain and all its dependent data.
func (c *AdminClient) DeleteDomain(ctx context.Context, domain string, dryRun bool) (*DeleteDomainResult, error) {
	resp, err := c.client.DeleteDomain(ctx, &ipc.DeleteDomainRequest{
		Domain: domain,
		DryRun: dryRun,
	})
	if err != nil {
		return nil, err
	}

	return &DeleteDomainResult{
		Status:         statusFromProto(resp.Status),
		StreamsDeleted: resp.StreamsDeleted,
		EventsDeleted:  resp.EventsDeleted,
	}, nil
}

// DeleteStream deletes a single stream and all its dependent data.
func (c *AdminClient) DeleteStream(ctx context.Context, domain, stream string, dryRun bool) (*DeleteStreamResult, error) {
	resp, err := c.client.DeleteStream(ctx, &ipc.DeleteStreamRequest{
		Domain: domain,
		Stream: stream,
		DryRun: dryRun,
	})
	if err != nil {
		return nil, err
	}

	return &DeleteStreamResult{
		Status:        statusFromProto(resp.Status),
		EventsDeleted: resp.EventsDeleted,
	}, nil
}

// DeleteStatus represents the outcome of a deletion operation.
type DeleteStatus string

const (
	// DeleteStatusDeleted indicates the resource was successfully deleted.
	DeleteStatusDeleted DeleteStatus = "DELETED"
	// DeleteStatusDryRun indicates a dry-run was performed (no actual deletion).
	DeleteStatusDryRun DeleteStatus = "DRY_RUN"
	// DeleteStatusNotFound indicates the resource was not found.
	DeleteStatusNotFound DeleteStatus = "NOT_FOUND"
)

// DeleteDomainResult contains the result of a domain deletion.
type DeleteDomainResult struct {
	Status         DeleteStatus
	StreamsDeleted int64
	EventsDeleted  int64
}

// DeleteStreamResult contains the result of a stream deletion.
type DeleteStreamResult struct {
	Status        DeleteStatus
	EventsDeleted int64
}

// statusFromProto converts proto status to internal status.
func statusFromProto(s ipc.DeleteStatus) DeleteStatus {
	switch s {
	case ipc.DeleteStatus_DELETED:
		return DeleteStatusDeleted
	case ipc.DeleteStatus_DRY_RUN:
		return DeleteStatusDryRun
	case ipc.DeleteStatus_NOT_FOUND:
		return DeleteStatusNotFound
	case ipc.DeleteStatus_DELETE_STATUS_UNSPECIFIED:
		return ""
	default:
		return ""
	}
}
