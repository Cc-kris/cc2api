//go:build integration

package repository

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Exercise the management mutations and their real cache invalidation while a
// partially committed journal batch is still pending for the same row.
func TestV06AC70AdminResetAndUpsertPreservePendingQuotaJournal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client, db := isolatedSuiteDB(t)
	rdb := testRedis(t)
	cache := &billingCache{rdb: rdb}
	repo := &userPlatformQuotaRepository{client: client}
	quotas := NewUserPlatformQuotaServiceAdapter(repo)
	users := NewUserRepository(client, db)
	user := mustCreateUser(t, client, &service.User{Balance: 100})
	neighbor := mustCreateUser(t, client, &service.User{Balance: 100})
	const platform, sentinelPlatform = service.PlatformAnthropic, service.PlatformGemini
	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlusherEnabled = true
	cfg.Billing.UserPlatformQuotaFlushIntervalMs = int(time.Hour / time.Millisecond)
	cfg.Billing.UserPlatformQuotaFlushBatchSize = 1
	cfg.Billing.UserPlatformQuotaCacheTTLSeconds = 3600
	cfg.Billing.UserPlatformQuotaSentinelTTLSeconds = 60
	billing := service.NewBillingCacheService(cache, users, nil, nil, nil, nil, cfg, quotas)
	t.Cleanup(billing.Stop)
	adminSvc := service.NewAdminService(users, nil, nil, nil, nil, nil, nil, nil, billing, nil, nil, nil, client, nil, nil, nil, nil, nil)
	h := admin.NewUserHandler(adminSvc, nil, quotas, cache, nil, nil, nil)
	router := gin.New()
	router.PUT("/admin/users/:id/platform-quotas", h.UpdateUserPlatformQuotas)
	router.POST("/admin/users/:id/platform-quotas/reset", h.ResetUserPlatformQuotaWindow)
	mutate := func(method, suffix, body string) {
		t.Helper()
		path := fmt.Sprintf("/admin/users/%d/platform-quotas%s", user.ID, suffix)
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	limit := func(value string) {
		t.Helper()
		mutate(http.MethodPut, "", `{"quotas":[{"platform":"anthropic","daily_limit_usd":`+value+`}]}`)
	}
	read := func() *UserPlatformQuotaRecord {
		t.Helper()
		row, err := repo.GetByUserPlatform(ctx, user.ID, platform)
		require.NoError(t, err)
		require.NotNil(t, row)
		return row
	}
	projection := func(userID int64, target string, wantHit bool) *service.UserPlatformQuotaCacheEntry {
		t.Helper()
		entry, hit, err := cache.GetUserPlatformQuotaCache(ctx, userID, target)
		require.NoError(t, err)
		require.Equal(t, wantHit, hit)
		if wantHit {
			require.NotNil(t, entry)
		}
		return entry
	}
	journal := func() []service.QuotaUsageEvent {
		t.Helper()
		events, err := cache.ReadQuotaUsage(ctx, 10)
		require.NoError(t, err)
		return events
	}
	eligibility := func(u *service.User, target string) error {
		return billing.CheckBillingEligibility(ctx, u, nil, nil, nil, target)
	}

	limit("1")
	rowID := read().RowID
	require.NoError(t, eligibility(user, platform))
	require.Equal(t, rowID, projection(user.ID, platform, true).QuotaRowID)
	require.NoError(t, eligibility(user, sentinelPlatform))
	require.NoError(t, eligibility(neighbor, platform))
	require.Nil(t, projection(user.ID, sentinelPlatform, true).DailyLimitUSD)
	require.Nil(t, projection(neighbor.ID, platform, true).DailyLimitUSD)

	const alreadyApplied, notYetApplied, afterReset = 1.5, 0.75, 0.625
	oldAt := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Microsecond)
	for _, cost := range []float64{alreadyApplied, notYetApplied} {
		captured, err := cache.CaptureQuotaUsage(ctx, user.ID, platform, cost, oldAt, time.Hour)
		require.NoError(t, err)
		require.True(t, captured)
	}
	before := journal()
	require.Len(t, before, 2)
	require.Zero(t, read().DailyUsageUSD, "capture has not applied SQL usage")
	require.Equal(t, alreadyApplied+notYetApplied, projection(user.ID, platform, true).DailyUsageUSD)
	// The first batch committed before a worker disappeared, leaving both old
	// events in Redis. The second event is still pending for all windows.
	require.NoError(t, repo.ApplyQuotaUsage(ctx, before[:1]))
	require.Equal(t, alreadyApplied, read().DailyUsageUSD)

	mutate(http.MethodPost, "/reset", `{"platform":"anthropic","window":"daily"}`)
	reset := read()
	require.Equal(t, rowID, reset.RowID)
	require.Zero(t, reset.DailyUsageUSD)
	require.Equal(t, alreadyApplied, reset.WeeklyUsageUSD)
	require.Equal(t, alreadyApplied, reset.MonthlyUsageUSD)
	require.NotNil(t, reset.DailyWindowStart)
	require.True(t, oldAt.Before(*reset.DailyWindowStart))
	projection(user.ID, platform, false)
	projection(user.ID, sentinelPlatform, true)
	require.Equal(t, before, journal(), "reset may invalidate projections, not journal events")

	limit("0.5")
	updated := read()
	require.Equal(t, rowID, updated.RowID, "limit-only upsert must keep row identity")
	require.NotNil(t, updated.DailyLimitUSD)
	require.Equal(t, .5, *updated.DailyLimitUSD)
	require.Equal(t, reset.DailyWindowStart, updated.DailyWindowStart)
	projection(user.ID, sentinelPlatform, false)
	projection(neighbor.ID, platform, true)
	require.NoError(t, eligibility(user, platform))
	projection(user.ID, platform, false) // cannot cache an SQL snapshot over its pending journal

	// Allow the fixture's full deadline when choosing an explicit post-reset
	// timestamp, so its calendar day cannot expire during the test at midnight.
	deadline, _ := ctx.Deadline()
	newAt := deadline.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
	captured, err := cache.CaptureQuotaUsageForRow(ctx, user.ID, platform, afterReset, newAt, time.Hour, rowID)
	require.NoError(t, err)
	require.True(t, captured)
	events := journal()
	require.Len(t, events, 3)
	require.Equal(t, before, events[:2], "upsert and cache reseeding cannot remove or alter pending usage")
	pendingID, err := rdb.HGet(ctx, quotaJournalPendingKey, strconv.FormatInt(rowID, 10)).Result()
	require.NoError(t, err)
	require.Equal(t, events[2].ID, pendingID)

	flusher := service.NewUserPlatformQuotaUsageFlusher(cfg, cache, quotas)
	flusher.Start()
	flusher.Stop() // with the hourly interval, only final drain can apply or ACK
	final := read()
	require.Equal(t, rowID, final.RowID)
	require.NotNil(t, final.DailyLimitUSD)
	require.Equal(t, .5, *final.DailyLimitUSD)
	require.Equal(t, afterReset, final.DailyUsageUSD)
	weekly := afterReset
	if timezone.StartOfWeek(oldAt).Equal(timezone.StartOfWeek(newAt)) {
		weekly += alreadyApplied + notYetApplied
	}
	require.Equal(t, weekly, final.WeeklyUsageUSD)
	monthly := afterReset
	if timezone.StartOfMonth(oldAt).Equal(timezone.StartOfMonth(newAt)) {
		monthly += alreadyApplied + notYetApplied
	}
	require.Equal(t, monthly, final.MonthlyUsageUSD)
	require.Empty(t, journal())
	pending, err := rdb.HLen(ctx, quotaJournalPendingKey).Result()
	require.NoError(t, err)
	require.Zero(t, pending)
	require.Zero(t, flusher.Stats()["flush_error"])
	require.ErrorIs(t, eligibility(user, platform), service.ErrUserPlatformDailyQuotaExhausted)
	finalProjection := projection(user.ID, platform, true)
	require.Equal(t, afterReset, finalProjection.DailyUsageUSD)
	require.Equal(t, final.DailyLimitUSD, finalProjection.DailyLimitUSD)
	require.Nil(t, projection(neighbor.ID, platform, true).DailyLimitUSD)
}
