//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// This reuses the production admin handlers and cache eligibility service with
// isolated PostgreSQL and Redis repositories. No listener or upstream is needed.
func TestV06T19AdminQuotaLifecycleRefreshesRedisFromSQL(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client := isolatedSuiteClient(t)
	db := client.Driver().(interface{ DB() *sql.DB }).DB()
	users := NewUserRepository(client, db)
	user := mustCreateUser(t, client, &service.User{Balance: 100})
	neighbor := mustCreateUser(t, client, &service.User{Balance: 100})
	const platform = service.PlatformAnthropic

	quotaRepo := NewUserPlatformQuotaRepository(client)
	quotas := NewUserPlatformQuotaServiceAdapter(quotaRepo)
	cache := NewBillingCache(testRedis(t))
	cfg := &config.Config{}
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
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	setLimit := func(limit float64) {
		t.Helper()
		mutate(http.MethodPut, "", fmt.Sprintf(`{"quotas":[{"platform":"anthropic","daily_limit_usd":%g}]}`, limit))
	}
	getCache := func(id int64, expectedHit bool) *service.UserPlatformQuotaCacheEntry {
		t.Helper()
		entry, hit, err := cache.GetUserPlatformQuotaCache(ctx, id, platform)
		require.NoError(t, err)
		require.Equal(t, expectedHit, hit)
		if expectedHit {
			require.NotNil(t, entry)
		}
		return entry
	}
	readQuota := func() *service.UserPlatformQuotaRecord {
		t.Helper()
		record, err := quotas.GetByUserPlatform(ctx, user.ID, platform)
		require.NoError(t, err)
		return record
	}
	checkEligibility := func(u *service.User) error {
		return billing.CheckBillingEligibility(ctx, u, nil, nil, nil, platform)
	}

	setLimit(1)
	require.NoError(t, quotaRepo.IncrementUsageWithReset(ctx, user.ID, platform, 5, time.Now()))
	require.ErrorIs(t, checkEligibility(user), service.ErrUserPlatformDailyQuotaExhausted)
	warm := getCache(user.ID, true)
	require.NotNil(t, warm.DailyLimitUSD)
	require.Equal(t, 1.0, *warm.DailyLimitUSD)
	require.Equal(t, 5.0, warm.DailyUsageUSD)
	require.NoError(t, checkEligibility(neighbor))
	require.Nil(t, getCache(neighbor.ID, true).DailyLimitUSD)

	setLimit(10)
	getCache(user.ID, false)
	require.NoError(t, checkEligibility(user))
	record := readQuota()
	require.NotNil(t, record)
	require.NotNil(t, record.DailyLimitUSD)
	require.Equal(t, 10.0, *record.DailyLimitUSD)
	require.Equal(t, 5.0, record.DailyUsageUSD)
	require.Equal(t, 5.0, getCache(user.ID, true).DailyUsageUSD)

	mutate(http.MethodPost, "/reset", `{"platform":"anthropic","window":"daily"}`)
	getCache(user.ID, false)
	require.NoError(t, checkEligibility(user))
	record = readQuota()
	require.NotNil(t, record)
	require.Zero(t, record.DailyUsageUSD)
	require.Equal(t, 5.0, record.WeeklyUsageUSD, "daily reset leaves weekly usage intact")
	require.Zero(t, getCache(user.ID, true).DailyUsageUSD)

	mutate(http.MethodPut, "", `{"quotas":[{"platform":"anthropic","daily_limit_usd":null},{"platform":"gemini"}]}`)
	getCache(user.ID, false)
	require.Nil(t, readQuota())
	records, err := quotas.ListByUser(ctx, user.ID)
	require.NoError(t, err)
	require.Empty(t, records, "neither a cleared quota nor an unconfigured platform stays active")
	require.NoError(t, checkEligibility(user))
	sentinel := getCache(user.ID, true)
	require.Nil(t, sentinel.DailyLimitUSD)
	require.Nil(t, sentinel.WeeklyLimitUSD)
	require.Nil(t, sentinel.MonthlyLimitUSD)

	setLimit(0)
	getCache(user.ID, false)
	require.ErrorIs(t, checkEligibility(user), service.ErrUserPlatformDailyQuotaExhausted)
	zeroLimit := getCache(user.ID, true)
	require.NotNil(t, zeroLimit.DailyLimitUSD)
	require.Zero(t, *zeroLimit.DailyLimitUSD, "numeric zero is enforced, not treated as a sentinel")
	recreated := readQuota()
	require.NotNil(t, recreated)
	require.Zero(t, recreated.DailyUsageUSD)
	require.Nil(t, recreated.DailyWindowStart)

	mutate(http.MethodPut, "", `{"quotas":[{"platform":"anthropic","daily_limit_usd":1,"weekly_limit_usd":10}]}`)
	require.NoError(t, quotaRepo.IncrementUsageWithReset(ctx, user.ID, platform, 2, time.Now()))
	require.ErrorIs(t, checkEligibility(user), service.ErrUserPlatformDailyQuotaExhausted)
	beforePartialClear := readQuota()
	require.NotNil(t, beforePartialClear)
	mutate(http.MethodPut, "", `{"quotas":[{"platform":"anthropic","daily_limit_usd":null,"weekly_limit_usd":10}]}`)
	getCache(user.ID, false)
	require.NoError(t, checkEligibility(user))
	afterPartialClear := readQuota()
	require.NotNil(t, afterPartialClear)
	require.Nil(t, afterPartialClear.DailyLimitUSD)
	require.Equal(t, beforePartialClear.WeeklyLimitUSD, afterPartialClear.WeeklyLimitUSD)
	require.Equal(t, 2.0, afterPartialClear.WeeklyUsageUSD)
	require.Equal(t, beforePartialClear.WeeklyWindowStart, afterPartialClear.WeeklyWindowStart)
	require.Nil(t, getCache(neighbor.ID, true).DailyLimitUSD, "targeted changes leave another user's cache entry intact")
}
