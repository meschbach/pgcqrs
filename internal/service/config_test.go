package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

func TestOpsListenerConfigDefaultsAndEnvOverrides(t *testing.T) {
	// Intentionally sequential: environment mutation across parallel tests
	// would race; the paralleltest linter is suppressed above.
	cfg := &Config{}
	cfg.LoadDefaults()
	require.NotNil(t, cfg.OpsListener)
	assert.Equal(t, "127.0.0.1:9002", cfg.OpsListener.Address)
	require.NotNil(t, cfg.OpsListener.Enabled)
	assert.True(t, *cfg.OpsListener.Enabled)

	t.Setenv("PGCQRS_OPS_LISTENER_ADDRESS", "0.0.0.0:9003")
	t.Setenv("PGCQRS_OPS_LISTENER_ENABLED", "false")

	cfg2 := &Config{}
	cfg2.LoadDefaults()
	require.NotNil(t, cfg2.OpsListener)
	assert.Equal(t, "0.0.0.0:9003", cfg2.OpsListener.Address)
	require.NotNil(t, cfg2.OpsListener.Enabled)
	assert.False(t, *cfg2.OpsListener.Enabled)
}

func TestSemanticSearchConfigDefaultsOff(t *testing.T) {
	t.Parallel()

	cfg := &Config{}
	cfg.LoadDefaults()
	assert.False(t, cfg.SemanticSearch.Enabled)
	assert.Empty(t, cfg.SemanticSearch.URL)
	assert.False(t, cfg.SemanticSearch.Activated())
}

func TestSemanticSearchConfigRequiresURL(t *testing.T) {
	t.Parallel()

	cfg := SemanticSearchConfig{Enabled: true}
	assert.False(t, cfg.Activated())
}

func TestSemanticSearchConfigEnvOverridesJSON(t *testing.T) {
	cfg := &Config{}
	require.NoError(t, json.Unmarshal([]byte(`{"semantic-search":{"enabled":false,"url":"json:pass@json:5432/json"}}`), &cfg))
	assert.False(t, cfg.SemanticSearch.Activated())

	t.Setenv("PGCQRS_SEMANTIC_SEARCH_ENABLED", "true")
	t.Setenv("PGCQRS_SEMANTIC_SEARCH_STORE_URL", "env:pass@env:5432/vector?sslmode=disable")
	cfg.SemanticSearch.ApplyEnv()

	assert.True(t, cfg.SemanticSearch.Enabled)
	assert.Equal(t, "env:pass@env:5432/vector?sslmode=disable", cfg.SemanticSearch.URL)
	assert.True(t, cfg.SemanticSearch.Activated())
}

func TestSemanticSearchRuntimeDSN(t *testing.T) {
	t.Parallel()

	cfg := SemanticSearchConfig{URL: "pgcqrs:secret@127.0.0.1:5432/pgcqrs_vector?sslmode=disable"}
	assert.Equal(t, "postgres://pgcqrs:secret@127.0.0.1:5432/pgcqrs_vector?sslmode=disable", cfg.runtimeDSN())
}

func TestGRPCPortRegistersSemanticSearchOnlyWhenActivated(t *testing.T) {
	t.Parallel()

	inactive, err := newGRPCPort(t.Context(), &Config{}, &service{}, nil)
	require.NoError(t, err)
	inactiveServer := grpc.NewServer()
	inactive.registerSemanticSearch(inactiveServer)
	assert.Empty(t, inactiveServer.GetServiceInfo())
	assert.Nil(t, inactive.semanticRuntime)

	active, err := newGRPCPort(t.Context(), &Config{SemanticSearch: SemanticSearchConfig{
		Enabled: true,
		URL:     "pgcqrs:pgcqrs-password@127.0.0.1:5432/pgcqrs_vector?sslmode=disable",
	}}, &service{}, nil)
	require.NoError(t, err)
	activeServer := grpc.NewServer()
	active.registerSemanticSearch(activeServer)
	require.NotNil(t, active.semanticRuntime)
	t.Cleanup(func() { require.NoError(t, active.semanticRuntime.Close()) })

	services := activeServer.GetServiceInfo()
	assert.Contains(t, services, "semanticsearch.v1.SemanticSearchStore")
	assert.Contains(t, services, "semanticsearch.v1.SemanticSearchQuery")
}
