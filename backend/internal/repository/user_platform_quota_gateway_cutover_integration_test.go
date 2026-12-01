//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQuotaJournalRollbackGatewayDirectWriteAC70(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, db := isolatedSuiteDB(t)
	rdb := testRedis(t)
	cache := &billingCache{rdb: rdb}
	repo := NewUserPlatformQuotaRepository(client)
	quotas := NewUserPlatformQuotaServiceAdapter(repo)
	users := NewUserRepository(client, db)
	user := mustCreateUser(t, client, &service.User{Email: "quota-cutover@fixture.invalid", Balance: 100})
	account := mustCreateAccount(t, client, &service.Account{Name: "fixture", Platform: service.PlatformAnthropic})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "fixture-cutover", Name: "quota-cutover"})
	platform := service.PlatformAnthropic
	limit := 0.05
	require.NoError(t, repo.BulkInsertInitial(ctx, []UserPlatformQuotaRecord{{UserID: user.ID, Platform: platform, DailyLimitUSD: &limit}}))

	buildGateway := func(enabled bool) (*service.GatewayService, *service.BillingCacheService, *service.UserPlatformQuotaUsageFlusher) {
		cfg := &config.Config{RunMode: config.RunModeStandard}
		cfg.Default.RateMultiplier = 1
		cfg.Billing.UserPlatformQuotaCacheTTLSeconds = 3600
		cfg.Billing.UserPlatformQuotaFlusherEnabled = enabled
		cfg.Billing.UserPlatformQuotaFlushIntervalMs = int(time.Hour / time.Millisecond)
		billingCache := service.NewBillingCacheService(cache, users, nil, nil, nil, nil, cfg, quotas)
		t.Cleanup(billingCache.Stop)
		gateway := service.NewGatewayService(nil, nil, NewUsageLogRepository(client, db), NewUsageBillingRepository(client, db),
			users, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, billingCache, nil, nil,
			service.NewDeferredService(nil, nil, time.Minute), nil, nil, nil, nil, nil, nil, nil, nil, nil, quotas)
		flusher := service.NewUserPlatformQuotaUsageFlusher(cfg, cache, quotas)
		flusher.Start()
		t.Cleanup(flusher.Stop)
		return gateway, billingCache, flusher
	}
	record := func(gateway *service.GatewayService, requestID string) {
		t.Helper()
		require.NoError(t, gateway.RecordUsage(ctx, &service.RecordUsageInput{
			APIKey: key, User: user, Account: account, QuotaPlatform: platform,
			Result: &service.ForwardResult{RequestID: requestID, Model: "claude-sonnet-4", Usage: service.ClaudeUsage{InputTokens: 10_000}},
		}))
	}
	journalLen := func(want int64) {
		t.Helper()
		got, err := rdb.XLen(ctx, quotaJournalKey).Result()
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	cursor := func() [2]int64 {
		t.Helper()
		var value [2]int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT last_ms, last_seq FROM user_platform_quota_journal_cursor WHERE singleton`).Scan(&value[0], &value[1]))
		return value
	}

	enabledGateway, enabledCache, flusher := buildGateway(true)
	require.NoError(t, enabledCache.CheckBillingEligibility(ctx, user, key, nil, nil, platform))
	record(enabledGateway, "journal-before-cutover")
	journalLen(1)
	flusher.Stop()
	journalLen(0)
	before := cursor()
	require.Positive(t, before[0])
	row, err := repo.GetByUserPlatform(ctx, user.ID, platform)
	require.NoError(t, err)
	require.InDelta(t, 0.03, row.DailyUsageUSD, 1e-9)

	directGateway, directCache, _ := buildGateway(false)
	require.NoError(t, directCache.CheckBillingEligibility(ctx, user, key, nil, nil, platform))
	record(directGateway, "direct-after-cutover")
	projected, hit, err := cache.GetUserPlatformQuotaCache(ctx, user.ID, platform)
	require.NoError(t, err)
	require.True(t, hit)
	require.InDelta(t, 0.06, projected.DailyUsageUSD, 1e-9)
	require.ErrorIs(t, directCache.CheckBillingEligibility(ctx, user, key, nil, nil, platform), service.ErrUserPlatformDailyQuotaExhausted)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		row, err := repo.GetByUserPlatform(ctx, user.ID, platform)
		if assert.NoError(c, err) && assert.NotNil(c, row) {
			assert.InDelta(c, 0.06, row.DailyUsageUSD, 1e-9)
			assert.InDelta(c, 0.06, row.WeeklyUsageUSD, 1e-9)
			assert.InDelta(c, 0.06, row.MonthlyUsageUSD, 1e-9)
		}
	}, 3*time.Second, 10*time.Millisecond)
	journalLen(0)
	require.Equal(t, before, cursor())
	require.NoError(t, cache.DeleteUserPlatformQuotaCache(ctx, user.ID, platform))
	require.ErrorIs(t, directCache.CheckBillingEligibility(ctx, user, key, nil, nil, platform), service.ErrUserPlatformDailyQuotaExhausted)
}
