//go:build unit

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func newUpstreamCostSchedulerCache(t *testing.T) *schedulerCache {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache, ok := NewSchedulerCache(rdb).(*schedulerCache)
	require.True(t, ok)
	return cache
}

func TestSchedulerCacheUpstreamCostMultiplierRoundTrip(t *testing.T) {
	ctx := context.Background()
	cache := newUpstreamCostSchedulerCache(t)
	m := decimal.RequireFromString("0.25")
	account := service.Account{ID: 9101, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, UpstreamCostMultiplier: &m}

	require.NoError(t, cache.SetAccount(ctx, &account))
	got, err := cache.GetAccount(ctx, 9101)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.NotNil(t, got.UpstreamCostMultiplier)
	require.True(t, got.UpstreamCostMultiplier.Equal(m))

	// The metadata payload must carry the same value through marshal -> unmarshal.
	_, meta, err := marshalSchedulerCacheAccount(account)
	require.NoError(t, err)
	decodedMeta, err := decodeCachedAccount(meta)
	require.NoError(t, err)
	require.NotNil(t, decodedMeta.UpstreamCostMultiplier)
	require.True(t, decodedMeta.UpstreamCostMultiplier.Equal(m))
}

func TestSchedulerCacheUpstreamCostMultiplierNilDistinctFromZero(t *testing.T) {
	ctx := context.Background()
	cache := newUpstreamCostSchedulerCache(t)
	zero := decimal.Zero

	require.NoError(t, cache.SetAccount(ctx, &service.Account{ID: 9201, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey}))
	require.NoError(t, cache.SetAccount(ctx, &service.Account{ID: 9202, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, UpstreamCostMultiplier: &zero}))

	nilAcc, err := cache.GetAccount(ctx, 9201)
	require.NoError(t, err)
	require.NotNil(t, nilAcc)
	require.Nil(t, nilAcc.UpstreamCostMultiplier)

	zeroAcc, err := cache.GetAccount(ctx, 9202)
	require.NoError(t, err)
	require.NotNil(t, zeroAcc)
	require.NotNil(t, zeroAcc.UpstreamCostMultiplier)
	require.True(t, zeroAcc.UpstreamCostMultiplier.IsZero())

	// Metadata payloads must keep the same distinction.
	_, nilMeta, err := marshalSchedulerCacheAccount(service.Account{ID: 9201})
	require.NoError(t, err)
	decodedNil, err := decodeCachedAccount(nilMeta)
	require.NoError(t, err)
	require.Nil(t, decodedNil.UpstreamCostMultiplier)
}

func TestSchedulerCacheUpstreamCostMultiplierUpdatedOnRebuild(t *testing.T) {
	ctx := context.Background()
	cache := newUpstreamCostSchedulerCache(t)
	first := decimal.RequireFromString("0.25")
	second := decimal.RequireFromString("0.40")

	require.NoError(t, cache.SetAccount(ctx, &service.Account{ID: 9301, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, UpstreamCostMultiplier: &first}))
	before, err := cache.GetAccount(ctx, 9301)
	require.NoError(t, err)
	require.NotNil(t, before)
	require.True(t, before.UpstreamCostMultiplier.Equal(first))

	require.NoError(t, cache.SetAccount(ctx, &service.Account{ID: 9301, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, UpstreamCostMultiplier: &second}))
	after, err := cache.GetAccount(ctx, 9301)
	require.NoError(t, err)
	require.NotNil(t, after)
	require.NotNil(t, after.UpstreamCostMultiplier)
	require.True(t, after.UpstreamCostMultiplier.Equal(second))
}
