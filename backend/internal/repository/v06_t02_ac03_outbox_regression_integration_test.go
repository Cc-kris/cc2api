//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// TestV06T02AC03OutboxAccountEventPublishesOnlyGatewayBuckets seeds accounts on
// gateway and non-gateway platforms, lets the outbox account-change events be
// consumed by the production snapshot service, and checks the resulting buckets.
//
// Before the guard in bucketsForPlatform, seedace and ollama buckets become
// ready through the account-change path. After the guard they stay absent.
// Gateway platforms, including the anthropic mixed bucket, must still publish.
func TestV06T02AC03OutboxAccountEventPublishesOnlyGatewayBuckets(t *testing.T) {
	ctx := context.Background()
	client, sqlDB := isolatedSuiteDB(t)
	rdb := testRedis(t)
	cache := NewSchedulerCache(rdb)
	accountRepo := newAccountRepositoryWithSQL(client, sqlDB, nil)
	outboxRepo := NewSchedulerOutboxRepository(sqlDB)
	groupRepo := NewGroupRepository(client, sqlDB)

	platforms := []string{
		service.PlatformAnthropic, service.PlatformKimi, service.PlatformSeedace, service.PlatformOllama,
	}
	for _, p := range platforms {
		acc := &service.Account{
			Name:        fmt.Sprintf("v06t02-outbox-%s", p),
			Platform:    p,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 3,
			Priority:    1,
			Credentials: map[string]any{},
			Extra:       map[string]any{},
		}
		require.NoError(t, accountRepo.Create(ctx, acc), "create %s account", p)
	}

	var pending int64
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox").Scan(&pending))
	require.Equal(t, int64(len(platforms)), pending, "one account-change outbox event per created account")

	cfg := &config.Config{
		RunMode: config.RunModeStandard,
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxPollIntervalSeconds:  3600,
				FullRebuildIntervalSeconds: 0,
				DbFallbackEnabled:          true,
			},
		},
	}
	svc := service.NewSchedulerSnapshotService(cache, outboxRepo, accountRepo, groupRepo, cfg)
	start := time.Now()
	svc.Start()
	t.Cleanup(svc.Stop)

	// Event consumed: the outbox watermark advances to the newest seeded event
	// only after every event in the batch was handled. Row deletion is not used
	// as the signal because consumed rows younger than 10 seconds are kept.
	var maxID int64
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT MAX(id) FROM scheduler_outbox").Scan(&maxID))
	require.Eventually(t, func() bool {
		wm, err := cache.GetOutboxWatermark(ctx)
		return err == nil && wm >= maxID
	}, 60*time.Second, 50*time.Millisecond, "outbox events were not consumed")
	t.Logf("OBSERVATION outbox consumed and kimi/anthropic buckets settled after %s", time.Since(start))

	// Positive control: gateway platforms publish single and forced buckets, and
	// each returned account belongs to the bucket's platform.
	for _, p := range []string{service.PlatformKimi, service.PlatformAnthropic} {
		for _, mode := range []string{service.SchedulerModeSingle, service.SchedulerModeForced} {
			bucket := service.SchedulerBucket{GroupID: 0, Platform: p, Mode: mode}
			accounts, ok, err := cache.GetSnapshot(ctx, bucket)
			require.NoError(t, err)
			require.True(t, ok, "gateway bucket must be ready: platform=%s mode=%s", p, mode)
			require.Len(t, accounts, 1, "platform=%s mode=%s", p, mode)
			require.Equal(t, p, accounts[0].Platform, "account platform must match bucket platform=%s mode=%s", p, mode)
		}
	}
	// Mixed mode is retained for anthropic.
	mixedBucket := service.SchedulerBucket{GroupID: 0, Platform: service.PlatformAnthropic, Mode: service.SchedulerModeMixed}
	mixed, ok, err := cache.GetSnapshot(ctx, mixedBucket)
	require.NoError(t, err)
	require.True(t, ok, "anthropic mixed bucket must be ready")
	require.Len(t, mixed, 1)
	require.Equal(t, service.PlatformAnthropic, mixed[0].Platform, "anthropic mixed account platform")

	// Check the actual index too: ready=false alone doesn't show a bucket is absent.
	buckets, err := cache.ListBuckets(ctx)
	require.NoError(t, err)
	kimi := service.SchedulerBucket{GroupID: 0, Platform: service.PlatformKimi, Mode: service.SchedulerModeSingle}
	require.Contains(t, buckets, kimi, "positive control for the namespaced index")
	for _, bucket := range buckets {
		require.NotContains(t, []string{service.PlatformSeedace, service.PlatformOllama}, bucket.Platform, "non-gateway bucket must not be indexed: %s", bucket.String())
	}
	for _, p := range []string{service.PlatformSeedace, service.PlatformOllama} {
		for _, mode := range []string{service.SchedulerModeSingle, service.SchedulerModeForced} {
			bucket := service.SchedulerBucket{GroupID: 0, Platform: p, Mode: mode}
			_, ok, err := cache.GetSnapshot(ctx, bucket)
			require.NoError(t, err)
			require.False(t, ok, "non-gateway bucket must not be ready: %s", bucket.String())
			active, err := rdb.Exists(ctx, schedulerBucketKey(schedulerActivePrefix, bucket)).Result()
			require.NoError(t, err)
			require.Zero(t, active, "non-gateway active pointer must not exist: %s", bucket.String())
		}
	}
}
