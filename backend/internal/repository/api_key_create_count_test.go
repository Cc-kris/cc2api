package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyCacheIncrementCreateCountUsesFixedWindow(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = client.Close() }()
	cache := NewAPIKeyCache(client)
	ctx := context.Background()
	key := apiKeyCreateCountKey(7)

	count, err := cache.IncrementCreateCount(ctx, 7, time.Hour)
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	require.Equal(t, time.Hour, server.TTL(key))

	// 后续创建不得延长窗口，否则持续创建会让计数永不过期。
	server.FastForward(40 * time.Minute)
	count, err = cache.IncrementCreateCount(ctx, 7, time.Hour)
	require.NoError(t, err)
	require.Equal(t, int64(2), count)
	require.Equal(t, 20*time.Minute, server.TTL(key))

	// 其他用户独立计数。
	count, err = cache.IncrementCreateCount(ctx, 8, time.Hour)
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	// 窗口到期后重新计数。
	server.FastForward(21 * time.Minute)
	count, err = cache.IncrementCreateCount(ctx, 7, time.Hour)
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
}

func TestAPIKeyCacheIncrementCreateCountReturnsRedisError(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = client.Close() }()
	cache := NewAPIKeyCache(client)
	server.Close()

	_, err := cache.IncrementCreateCount(context.Background(), 7, time.Hour)
	require.Error(t, err)
}

func TestAPIKeyRepositoryCountByUserIDExcludesDeleted(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "count-active-only@test.com")
	otherUser := mustCreateAPIKeyRepoUser(t, ctx, client, "count-other-user@test.com")

	k1 := &service.APIKey{UserID: user.ID, Key: "sk-count-active-1", Name: "K1", Status: service.StatusActive}
	k2 := &service.APIKey{UserID: user.ID, Key: "sk-count-active-2", Name: "K2", Status: service.StatusActive}
	kOther := &service.APIKey{UserID: otherUser.ID, Key: "sk-count-other-1", Name: "K3", Status: service.StatusActive}
	require.NoError(t, repo.Create(ctx, k1))
	require.NoError(t, repo.Create(ctx, k2))
	require.NoError(t, repo.Create(ctx, kOther))

	count, err := repo.CountByUserID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, int64(2), count)

	require.NoError(t, repo.Delete(ctx, k1.ID))

	count, err = repo.CountByUserID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
}
