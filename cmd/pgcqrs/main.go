package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	v1 "github.com/meschbach/pgcqrs/pkg/v1"
	"github.com/meschbach/pgcqrs/pkg/v1/grpcadmin"
	"github.com/spf13/cobra"
)

func configureStream(ctx context.Context, host, app, stream string) (*v1.Stream, error) {
	cfg := v1.Config{
		TransportType: v1.TransportTypeHTTP,
		ServiceURL:    host,
	}
	sys, err := cfg.SystemFromConfig()
	if err != nil {
		return nil, err
	}

	s, err := sys.Stream(ctx, app, stream)
	if err != nil {
		return nil, err
	}

	return s, nil
}

// adminClient is the subset of grpcadmin.AdminClient the CLI depends on.
type adminClient interface {
	DeleteDomain(ctx context.Context, domain string, dryRun bool) (*grpcadmin.DeleteDomainResult, error)
	DeleteStream(ctx context.Context, domain, stream string, dryRun bool) (*grpcadmin.DeleteStreamResult, error)
	Close() error
}

type adminClientFactory func(grpcHost string) (adminClient, error)

func newAdminClient(grpcHost string) (adminClient, error) {
	return grpcadmin.NewAdminClient(grpcadmin.AdminClientConfig{
		GRPCHost: grpcHost,
	})
}

func newRootCommand(adminFactory adminClientFactory) *cobra.Command {
	var host string
	var grpcHost string
	var app string
	var stream string
	var kind string
	var dryRun bool
	var force bool

	queryAll := &cobra.Command{
		Use:   "all",
		Short: "retrieves all documents",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			targetStream, err := configureStream(cmd.Context(), host, app, stream)
			if err != nil {
				return err
			}

			envelopes, err := targetStream.All(ctx)
			if err != nil {
				return err
			}
			if len(envelopes) == 0 {
				fmt.Printf("No records on %s %s\n", app, stream)
				return nil
			}
			for _, e := range envelopes {
				var out json.RawMessage
				if err := targetStream.Get(ctx, e.ID, &out); err != nil {
					return err
				}
				fmt.Printf("%d(%s, %s): %s\n", e.ID, e.Kind, e.When, string(out))
			}
			return nil
		},
	}

	queryKind := &cobra.Command{
		Use:   "kind",
		Short: "retrieves documents related to a specific kind",
		RunE: func(cmd *cobra.Command, args []string) error {
			stream, err := configureStream(cmd.Context(), host, app, stream)
			if err != nil {
				return err
			}
			q := stream.Query()
			onKind := q.WithKind(kind)
			if len(args) > 0 {
				onKind = onKind.MatchDocument(args[0])
			}
			onKind.On(func(ctx context.Context, e v1.Envelope, rawJSON json.RawMessage) error {
				fmt.Printf("%d(%s, %s): %s\n", e.ID, e.Kind, e.When, string(rawJSON))
				return nil
			})
			if err := q.Stream(cmd.Context()); err != nil {
				return err
			}
			return nil
		},
	}

	query := &cobra.Command{
		Use:   "query",
		Short: "issues a query against an application and stream",
	}
	query.PersistentFlags().StringVarP(&app, "app", "a", os.Getenv("PGCQRS_APP"), "Application name to query")
	query.PersistentFlags().StringVarP(&stream, "stream", "s", os.Getenv("PGCQRS_STREAM"), "Stream to query")
	query.PersistentFlags().StringVarP(&kind, "kind", "k", "", "Kind to query")
	query.AddCommand(queryAll)
	query.AddCommand(queryKind)

	streamsList := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cfg := v1.Config{
				TransportType: v1.TransportTypeHTTP,
				ServiceURL:    host,
			}
			sys, err := cfg.SystemFromConfig()
			if err != nil {
				return err
			}

			pairs, err := sys.ListStreams(ctx)
			if err != nil {
				return err
			}
			for _, domain := range pairs {
				fmt.Printf("%#v\n", domain)
			}
			return nil
		},
	}

	streamsDelete := &cobra.Command{
		Use:   "delete <domain> <stream>",
		Short: "Delete a stream and all its dependent data",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			domain := args[0]
			streamName := args[1]

			admin, err := adminFactory(grpcHost)
			if err != nil {
				return err
			}
			defer admin.Close()

			if !dryRun && !force {
				fmt.Fprintf(cmd.OutOrStdout(), "Delete stream '%s/%s'? (yes/no): ", domain, streamName)
				var response string
				_, _ = fmt.Fscanln(cmd.InOrStdin(), &response)
				if response != "yes" {
					fmt.Fprintln(cmd.OutOrStdout(), "Cancelled.")
					return nil
				}
			}

			resp, err := admin.DeleteStream(ctx, domain, streamName, dryRun)
			if err != nil {
				return err
			}

			switch resp.Status {
			case grpcadmin.DeleteStatusDeleted:
				fmt.Fprintf(cmd.OutOrStdout(), "Deleted stream '%s/%s' (%d events).\n", domain, streamName, resp.EventsDeleted)
			case grpcadmin.DeleteStatusDryRun:
				fmt.Fprintf(cmd.OutOrStdout(), "Would delete stream '%s/%s' (%d events).\n", domain, streamName, resp.EventsDeleted)
			case grpcadmin.DeleteStatusNotFound:
				fmt.Fprintf(cmd.OutOrStdout(), "Stream '%s/%s' not found.\n", domain, streamName)
			}
			return nil
		},
	}
	streamsDelete.Flags().BoolVar(&dryRun, "dry-run", false, "Preview what would be deleted without executing")
	streamsDelete.Flags().BoolVar(&force, "force", false, "Skip confirmation prompt")

	streams := &cobra.Command{Use: "streams"}
	streams.AddCommand(streamsList)
	streams.AddCommand(streamsDelete)

	appsList := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "Lists all apps or domains accessible within the host",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cfg := v1.Config{
				TransportType: v1.TransportTypeHTTP,
				ServiceURL:    host,
			}
			sys, err := cfg.SystemFromConfig()
			if err != nil {
				return err
			}

			domains, err := sys.ListDomains(ctx)
			if err != nil {
				return err
			}
			for _, domain := range domains {
				fmt.Printf("%s\n", domain)
			}
			return nil
		},
	}

	appsDelete := &cobra.Command{
		Use:   "delete <domain>",
		Short: "Delete a domain and all its dependent data",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			domain := args[0]

			admin, err := adminFactory(grpcHost)
			if err != nil {
				return err
			}
			defer admin.Close()

			resp, err := admin.DeleteDomain(ctx, domain, dryRun)
			if err != nil {
				return err
			}

			switch resp.Status {
			case grpcadmin.DeleteStatusDeleted:
				fmt.Fprintf(cmd.OutOrStdout(), "Deleted domain '%s' (%d streams, %d events).\n", domain, resp.StreamsDeleted, resp.EventsDeleted)
			case grpcadmin.DeleteStatusDryRun:
				fmt.Fprintf(cmd.OutOrStdout(), "Would delete domain '%s' (%d streams, %d events).\n", domain, resp.StreamsDeleted, resp.EventsDeleted)
			case grpcadmin.DeleteStatusNotFound:
				fmt.Fprintf(cmd.OutOrStdout(), "Domain '%s' not found.\n", domain)
			}
			return nil
		},
	}
	appsDelete.Flags().BoolVar(&dryRun, "dry-run", false, "Preview what would be deleted without executing")

	apps := &cobra.Command{
		Use:     "apps",
		Aliases: []string{"domains"},
		Short:   "Operations on apps or domains.",
	}
	apps.AddCommand(appsList)
	apps.AddCommand(appsDelete)

	root := &cobra.Command{
		Use:           "pgcqrs",
		Short:         "CLI command line client",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVarP(&host, "host", "u", "http://localhost:9000", "Host to connect to (HTTP)")
	root.PersistentFlags().StringVar(&grpcHost, "grpc-host", "localhost:26001", "gRPC host to connect to for admin operations")
	root.AddCommand(query)
	root.AddCommand(apps)
	root.AddCommand(streams)

	return root
}

func main() {
	root := newRootCommand(newAdminClient)
	if err := root.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Encoutnered error while servicing request: %s\n", err.Error())
		os.Exit(-1)
	}
}
