//go:build unit

package repository

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// TestOpenAIAPIKeyHealthRealRedisRegression runs only against a Redis the caller
// owns, named by T51_REAL_REDIS_ADDR (host:port on loopback). It is skipped when unset.
func TestOpenAIAPIKeyHealthRealRedisRegression(t *testing.T) {
	addr := os.Getenv("T51_REAL_REDIS_ADDR")
	if addr == "" {
		t.Skip("T51_REAL_REDIS_ADDR not set; real Redis gate not run")
	}
	ctx := context.Background()
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Ping(ctx).Err())

	store, ok := NewTempUnschedCache(client).(service.OpenAIAPIKeyHealthCache)
	require.True(t, ok)

	newAccount := func(t *testing.T) (int64, string) {
		id := time.Now().UnixNano()
		key := "openai_apikey_health:{" + strconv.FormatInt(id, 10) + "}:failures"
		t.Cleanup(func() {
			_ = client.Del(ctx, key, key+":sequence").Err()
		})
		return id, key
	}

	t.Run("threshold trips on the Nth failure and deletes the window", func(t *testing.T) {
		id, key := newAccount(t)
		for attempt := int64(1); attempt <= 2; attempt++ {
			count, tripped, err := store.RecordOpenAIAPIKeyHealthFailure(ctx, id, 1, 3)
			require.NoError(t, err)
			require.Equal(t, attempt, count)
			require.False(t, tripped)
		}
		count, tripped, err := store.RecordOpenAIAPIKeyHealthFailure(ctx, id, 1, 3)
		require.NoError(t, err)
		require.Equal(t, int64(3), count)
		require.True(t, tripped)
		exists, err := client.Exists(ctx, key).Result()
		require.NoError(t, err)
		require.Equal(t, int64(0), exists, "trip must delete the window so stale entries cannot re-fire")
	})

	t.Run("window trims entries older than the rolling window", func(t *testing.T) {
		id, key := newAccount(t)
		old := time.Now().Add(-2 * time.Minute).UnixMilli()
		require.NoError(t, client.ZAdd(ctx, key, redis.Z{Score: float64(old), Member: "old-1"}, redis.Z{Score: float64(old + 1), Member: "old-2"}).Err())
		count, tripped, err := store.RecordOpenAIAPIKeyHealthFailure(ctx, id, 1, 3)
		require.NoError(t, err)
		require.Equal(t, int64(1), count, "two entries older than 1 minute must be trimmed")
		require.False(t, tripped)
	})

	t.Run("no success reset: earlier failures still count after no-op success", func(t *testing.T) {
		id, key := newAccount(t)
		_, _, err := store.RecordOpenAIAPIKeyHealthFailure(ctx, id, 1, 3)
		require.NoError(t, err)
		_, _, err = store.RecordOpenAIAPIKeyHealthFailure(ctx, id, 1, 3)
		require.NoError(t, err)
		// A success path makes no repository call, so the window must be unchanged.
		card, err := client.ZCard(ctx, key).Result()
		require.NoError(t, err)
		require.Equal(t, int64(2), card)
		count, tripped, err := store.RecordOpenAIAPIKeyHealthFailure(ctx, id, 1, 3)
		require.NoError(t, err)
		require.Equal(t, int64(3), count)
		require.True(t, tripped)
	})
}
