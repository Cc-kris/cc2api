package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// TestOpenAIAPIKeyHealthCacheTripsAndSuccessResetsWindow exercises the rolling-window
// recorder plus the AC103 success reset against an in-memory Redis: three failures in
// the window trip the breaker, and a success reset restarts the count from zero.
func TestOpenAIAPIKeyHealthCacheTripsAndSuccessResetsWindow(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store, ok := NewTempUnschedCache(client).(service.OpenAIAPIKeyHealthCache)
	require.True(t, ok)

	ctx := context.Background()
	for attempt := 1; attempt <= 2; attempt++ {
		count, tripped, err := store.RecordOpenAIAPIKeyHealthFailure(ctx, 42, 1, 3)
		require.NoError(t, err)
		require.EqualValues(t, attempt, count)
		require.False(t, tripped)
	}
	require.NoError(t, store.ResetOpenAIAPIKeyHealthFailures(ctx, 42))

	for attempt := 1; attempt <= 3; attempt++ {
		count, tripped, err := store.RecordOpenAIAPIKeyHealthFailure(ctx, 42, 1, 3)
		require.NoError(t, err)
		require.EqualValues(t, attempt, count)
		require.Equal(t, attempt == 3, tripped)
	}
}

// TestOpenAIAPIKeyHealthResetWithoutWindowIsNoError asserts resetting a window that was
// never populated is a no-op success, so a fresh success cannot fail the hot path.
func TestOpenAIAPIKeyHealthResetWithoutWindowIsNoError(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store, ok := NewTempUnschedCache(client).(service.OpenAIAPIKeyHealthCache)
	require.True(t, ok)

	require.NoError(t, store.ResetOpenAIAPIKeyHealthFailures(context.Background(), 99))
}
