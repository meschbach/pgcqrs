package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/meschbach/go-junk-bucket/pkg"
	"github.com/meschbach/go-junk-bucket/pkg/files"
	"github.com/meschbach/go-junk-bucket/pkg/observability"
	"github.com/meschbach/pgcqrs/internal/service"
	semanticsearchservice "github.com/meschbach/pgcqrs/pkg/indexer/semanticsearch/service"
	"github.com/spf13/cobra"
)

type semanticConfigFile struct {
	SemanticSearch service.SemanticSearchConfig `json:"semantic-search"`
}

func main() {
	root := cobra.Command{
		Use:           "semantic-search",
		Short:         "Serves semantic-search store and query gRPC services",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          serve,
	}
	if err := root.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Encountered error while servicing request: %s\n", err.Error())
		os.Exit(-1)
	}
}

func serve(cmd *cobra.Command, _ []string) (problem error) {
	cfg := semanticConfigFile{}
	configFile := pkg.EnvOrDefault("CFG_SEMANTIC_SEARCH", "")
	if configFile == "" {
		configFile = pkg.EnvOrDefault("CFG_PRIMARY", "")
	}
	if configFile != "" {
		if err := files.ParseJSONFile(configFile, &cfg); err != nil {
			return err
		}
	}
	cfg.SemanticSearch.ApplyEnv()
	if cfg.SemanticSearch.URL == "" {
		return errors.New("semantic-search store URL required: set semantic-search.url or PGCQRS_SEMANTIC_SEARCH_STORE_URL")
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	component, err := observability.DefaultConfig("semantic-search").Start(ctx)
	if err != nil {
		return fmt.Errorf("start semantic-search telemetry: %w", err)
	}
	defer func() {
		shutdownCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		problem = errors.Join(problem, component.ShutdownGracefully(shutdownCtx))
	}()

	searchRuntime, err := semanticsearchservice.NewRuntime(ctx, semanticsearchservice.RuntimeConfig{
		StoreURL: "postgres://" + cfg.SemanticSearch.URL,
	})
	if err != nil {
		return err
	}
	defer func() { problem = errors.Join(problem, searchRuntime.Close()) }()

	address := pkg.EnvOrDefault("PGCQRS_SEMANTIC_SEARCH_LISTENER_ADDRESS", "0.0.0.0:9003")
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	fmt.Printf("semantic-search gRPC listening on %s\n", listener.Addr())
	return searchRuntime.Serve(listener)
}
