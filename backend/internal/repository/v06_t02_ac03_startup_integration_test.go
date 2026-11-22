//go:build integration

package repository

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// AC03: wait for the actual initial rebuild, not periodic or outbox writes.
// Elapsed time and key count describe this fixture; they are not staging thresholds.
func TestV06AC03StartupRebuildPublishesGatewayBuckets(t *testing.T) {
	ctx := t.Context()
	client, db := isolatedSuiteDB(t)
	rdb := testRedis(t)
	cache := NewSchedulerCache(rdb)
	repo := newAccountRepositoryWithSQL(client, db, nil)
	gateway := []string{
		service.PlatformAnthropic, service.PlatformOpenAI, service.PlatformGemini, service.PlatformAntigravity,
		service.PlatformGrok, service.PlatformKimi, service.PlatformZhipu, service.PlatformDeepSeek,
	}
	const perPlatform = 2
	for _, p := range append(gateway, service.PlatformSeedace, service.PlatformOllama) {
		for i := range perPlatform {
			require.NoError(t, repo.Create(ctx, &service.Account{
				Name: fmt.Sprintf("startup-%s-%d", p, i), Platform: p, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			}), "seed %s", p)
		}
	}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	// Passing no outbox repository leaves only the startup rebuild worker.
	svc := service.NewSchedulerSnapshotService(cache, nil, repo, NewGroupRepository(client, db), cfg)
	start := time.Now()
	svc.Start()
	svc.Stop()
	elapsed := time.Since(start)

	buckets, err := cache.ListBuckets(ctx)
	require.NoError(t, err)
	for _, b := range buckets {
		require.Contains(t, gateway, b.Platform, "unexpected indexed bucket %s", b.String())
	}
	for _, p := range gateway {
		for _, mode := range []string{service.SchedulerModeSingle, service.SchedulerModeForced} {
			b := service.SchedulerBucket{Platform: p, Mode: mode}
			require.Contains(t, buckets, b)
			accounts, hit, err := cache.GetSnapshot(ctx, b)
			require.NoError(t, err)
			require.True(t, hit, b.String())
			require.Len(t, accounts, perPlatform, b.String())
			for _, account := range accounts {
				require.Equal(t, p, account.Platform, b.String())
			}
		}
	}
	for _, p := range []string{service.PlatformSeedace, service.PlatformOllama} {
		for _, mode := range []string{service.SchedulerModeSingle, service.SchedulerModeForced} {
			b := service.SchedulerBucket{Platform: p, Mode: mode}
			exists, err := rdb.Exists(ctx, schedulerBucketKey(schedulerActivePrefix, b)).Result()
			require.NoError(t, err)
			require.Zero(t, exists, b.String())
		}
	}

	keys := make(map[string]struct{})
	it := rdb.Scan(ctx, 0, "*", 500).Iterator() // testRedis prefixes MATCH to this test's namespace.
	for it.Next(ctx) {
		keys[it.Val()] = struct{}{}
	}
	require.NoError(t, it.Err())
	require.GreaterOrEqual(t, len(keys), len(buckets))
	t.Logf("startup rebuild: accounts=%d buckets=%d redis_keys=%d elapsed=%s", perPlatform*(len(gateway)+2), len(buckets), len(keys), elapsed)
}
