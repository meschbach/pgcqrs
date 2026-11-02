package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/meschbach/pgcqrs/pkg/v1/grpcadmin"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type domainCall struct {
	Domain string
	DryRun bool
}

type streamCall struct {
	Domain string
	Stream string
	DryRun bool
}

type fakeAdmin struct {
	domainResult *grpcadmin.DeleteDomainResult
	streamResult *grpcadmin.DeleteStreamResult
	domainErr    error
	streamErr    error
	closed       bool
	domainCalls  []domainCall
	streamCalls  []streamCall
}

func (f *fakeAdmin) DeleteDomain(_ context.Context, domain string, dryRun bool) (*grpcadmin.DeleteDomainResult, error) {
	f.domainCalls = append(f.domainCalls, domainCall{Domain: domain, DryRun: dryRun})
	return f.domainResult, f.domainErr
}

func (f *fakeAdmin) DeleteStream(_ context.Context, domain, stream string, dryRun bool) (*grpcadmin.DeleteStreamResult, error) {
	f.streamCalls = append(f.streamCalls, streamCall{Domain: domain, Stream: stream, DryRun: dryRun})
	return f.streamResult, f.streamErr
}

func (f *fakeAdmin) Close() error {
	f.closed = true
	return nil
}

func executeRoot(root *cobra.Command, stdin string, args ...string) (string, error) {
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func runCLI(t *testing.T, admin *fakeAdmin, stdin string, args ...string) (string, error) {
	t.Helper()

	root := newRootCommand(func(string) (adminClient, error) { return admin, nil })
	return executeRoot(root, stdin, args...)
}

func TestCLI_AppsDelete_Deleted(t *testing.T) {
	t.Parallel()

	admin := &fakeAdmin{domainResult: &grpcadmin.DeleteDomainResult{
		Status:         grpcadmin.DeleteStatusDeleted,
		StreamsDeleted: 2,
		EventsDeleted:  5,
	}}

	out, err := runCLI(t, admin, "", "apps", "delete", "acme")
	require.NoError(t, err)
	assert.Equal(t, "Deleted domain 'acme' (2 streams, 5 events).\n", out)
	require.Len(t, admin.domainCalls, 1)
	assert.Equal(t, domainCall{Domain: "acme", DryRun: false}, admin.domainCalls[0])
	assert.True(t, admin.closed)
}

func TestCLI_AppsDelete_DryRun(t *testing.T) {
	t.Parallel()

	admin := &fakeAdmin{domainResult: &grpcadmin.DeleteDomainResult{
		Status:         grpcadmin.DeleteStatusDryRun,
		StreamsDeleted: 2,
		EventsDeleted:  5,
	}}

	out, err := runCLI(t, admin, "", "apps", "delete", "acme", "--dry-run")
	require.NoError(t, err)
	assert.Equal(t, "Would delete domain 'acme' (2 streams, 5 events).\n", out)
	require.Len(t, admin.domainCalls, 1)
	assert.True(t, admin.domainCalls[0].DryRun)
}

func TestCLI_AppsDelete_NotFound(t *testing.T) {
	t.Parallel()

	admin := &fakeAdmin{domainResult: &grpcadmin.DeleteDomainResult{Status: grpcadmin.DeleteStatusNotFound}}

	out, err := runCLI(t, admin, "", "apps", "delete", "acme")
	require.NoError(t, err)
	assert.Equal(t, "Domain 'acme' not found.\n", out)
}

func TestCLI_StreamsDelete_ConfirmationYes(t *testing.T) {
	t.Parallel()

	admin := &fakeAdmin{streamResult: &grpcadmin.DeleteStreamResult{
		Status:        grpcadmin.DeleteStatusDeleted,
		EventsDeleted: 3,
	}}

	out, err := runCLI(t, admin, "yes\n", "streams", "delete", "acme", "orders")
	require.NoError(t, err)
	assert.Contains(t, out, "Delete stream 'acme/orders'? (yes/no): ")
	assert.Contains(t, out, "Deleted stream 'acme/orders' (3 events).\n")
	require.Len(t, admin.streamCalls, 1)
	assert.Equal(t, streamCall{Domain: "acme", Stream: "orders", DryRun: false}, admin.streamCalls[0])
}

func TestCLI_StreamsDelete_ConfirmationNo(t *testing.T) {
	t.Parallel()

	admin := &fakeAdmin{}

	out, err := runCLI(t, admin, "no\n", "streams", "delete", "acme", "orders")
	require.NoError(t, err)
	assert.Contains(t, out, "Delete stream 'acme/orders'? (yes/no): ")
	assert.Contains(t, out, "Cancelled.\n")
	assert.Empty(t, admin.streamCalls)
}

func TestCLI_StreamsDelete_Force(t *testing.T) {
	t.Parallel()

	admin := &fakeAdmin{streamResult: &grpcadmin.DeleteStreamResult{
		Status:        grpcadmin.DeleteStatusDeleted,
		EventsDeleted: 3,
	}}

	out, err := runCLI(t, admin, "", "streams", "delete", "acme", "orders", "--force")
	require.NoError(t, err)
	assert.NotContains(t, out, "? (yes/no)")
	assert.Equal(t, "Deleted stream 'acme/orders' (3 events).\n", out)
	require.Len(t, admin.streamCalls, 1)
	assert.False(t, admin.streamCalls[0].DryRun)
}

func TestCLI_StreamsDelete_DryRun(t *testing.T) {
	t.Parallel()

	admin := &fakeAdmin{streamResult: &grpcadmin.DeleteStreamResult{
		Status:        grpcadmin.DeleteStatusDryRun,
		EventsDeleted: 3,
	}}

	out, err := runCLI(t, admin, "", "streams", "delete", "acme", "orders", "--dry-run")
	require.NoError(t, err)
	assert.NotContains(t, out, "? (yes/no)")
	assert.Equal(t, "Would delete stream 'acme/orders' (3 events).\n", out)
	require.Len(t, admin.streamCalls, 1)
	assert.True(t, admin.streamCalls[0].DryRun)
}

func TestCLI_StreamsDelete_NotFound(t *testing.T) {
	t.Parallel()

	admin := &fakeAdmin{streamResult: &grpcadmin.DeleteStreamResult{Status: grpcadmin.DeleteStatusNotFound}}

	out, err := runCLI(t, admin, "yes\n", "streams", "delete", "acme", "orders")
	require.NoError(t, err)
	assert.Contains(t, out, "Stream 'acme/orders' not found.\n")
}

func TestCLI_GrpcHostFlag(t *testing.T) {
	t.Parallel()

	var gotHost string
	root := newRootCommand(func(host string) (adminClient, error) {
		gotHost = host
		return &fakeAdmin{domainResult: &grpcadmin.DeleteDomainResult{Status: grpcadmin.DeleteStatusNotFound}}, nil
	})

	_, err := executeRoot(root, "", "apps", "delete", "acme", "--grpc-host", "example:1234")
	require.NoError(t, err)
	assert.Equal(t, "example:1234", gotHost)
}
