package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNotifierRegistryWakesWaiters(t *testing.T) {
	t.Parallel()

	registry := NewNotifierRegistry()
	index := testIndex("notify")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	reached := make(chan bool, 1)
	failures := make(chan error, 1)
	go func() {
		ok, err := registry.WaitForVersion(ctx, index, 9)
		failures <- err
		reached <- ok
	}()
	registry.Notify(index, 9)

	require.NoError(t, <-failures)
	assert.True(t, <-reached)
}

func TestNotifierRegistryDetectsAlreadySatisfiedVersion(t *testing.T) {
	t.Parallel()

	registry := NewNotifierRegistry()
	index := testIndex("satisfied")
	registry.Notify(index, 4)

	reached, err := registry.WaitForVersion(t.Context(), index, 4)
	require.NoError(t, err)
	assert.True(t, reached)
}

func TestNotifierRegistryTimeout(t *testing.T) {
	t.Parallel()

	registry := NewNotifierRegistry()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	reached, err := registry.WaitForVersion(ctx, testIndex("timeout"), 1)
	assert.False(t, reached)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestNotifierRegistryIsIndexScoped(t *testing.T) {
	t.Parallel()

	registry := NewNotifierRegistry()
	registry.Notify(testIndex("first"), 5)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	reached, err := registry.WaitForVersion(ctx, testIndex("second"), 1)
	assert.False(t, reached)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	reached, err = registry.WaitForVersion(t.Context(), testIndex("first"), 5)
	require.NoError(t, err)
	assert.True(t, reached)
}

func TestNotifierRegistryKeepsHighestVersion(t *testing.T) {
	t.Parallel()

	registry := NewNotifierRegistry()
	index := testIndex("highest")
	registry.Notify(index, 8)
	registry.Notify(index, 4)

	reached, err := registry.WaitForVersion(t.Context(), index, 8)
	require.NoError(t, err)
	assert.True(t, reached)
}
