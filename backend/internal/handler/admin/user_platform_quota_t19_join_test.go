//go:build unit

package admin

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// t19MemQuotaCache stores user x platform quota entries in memory. Get, Set and
// Delete keep the same contract as the Redis-backed cache: a missing key reports
// ok=false, and a stored entry is returned as an independent copy.
type t19MemQuotaCache struct {
	service.BillingCache
	mu      sync.Mutex
	entries map[string]service.UserPlatformQuotaCacheEntry
}

func (c *t19MemQuotaCache) key(userID int64, platform string) string {
	return platform + "/" + strconv.FormatInt(userID, 10)
}

func (c *t19MemQuotaCache) GetUserBalance(_ context.Context, _ int64) (float64, error) {
	return 100, nil
}

func (c *t19MemQuotaCache) GetUserPlatformQuotaCache(_ context.Context, userID int64, platform string) (*service.UserPlatformQuotaCacheEntry, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[c.key(userID, platform)]
	if !ok {
		return nil, false, nil
	}
	cp := e
	return &cp, true, nil
}

func (c *t19MemQuotaCache) SetUserPlatformQuotaCache(_ context.Context, userID int64, platform string, entry *service.UserPlatformQuotaCacheEntry, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[c.key(userID, platform)] = *entry
	return nil
}

func (c *t19MemQuotaCache) DeleteUserPlatformQuotaCache(_ context.Context, userID int64, platform string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, c.key(userID, platform))
	return nil
}

// t19MemQuotaRepo is the single storage both the admin save and the gateway
// read use. It holds one active row per user x platform.
type t19MemQuotaRepo struct {
	service.UserPlatformQuotaRepository
	mu   sync.Mutex
	rows map[string]service.UserPlatformQuotaRecord
}

func (r *t19MemQuotaRepo) GetByUserPlatform(_ context.Context, userID int64, platform string) (*service.UserPlatformQuotaRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.rows[platform]
	if !ok || rec.UserID != userID {
		return nil, nil
	}
	cp := rec
	return &cp, nil
}

func (r *t19MemQuotaRepo) ListByUser(_ context.Context, userID int64) ([]service.UserPlatformQuotaRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []service.UserPlatformQuotaRecord
	for _, rec := range r.rows {
		if rec.UserID == userID {
			out = append(out, rec)
		}
	}
	return out, nil
}

// UpsertForUser replaces the user's limits. Usage and window start survive when the
// row already exists, which matches the production repository contract.
func (r *t19MemQuotaRepo) UpsertForUser(_ context.Context, userID int64, records []service.UserPlatformQuotaRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := map[string]service.UserPlatformQuotaRecord{}
	for _, rec := range records {
		if !rec.HasAnyLimit() {
			continue
		}
		row := rec
		row.UserID = userID
		if prev, ok := r.rows[rec.Platform]; ok && prev.UserID == userID {
			row.DailyUsageUSD = prev.DailyUsageUSD
			row.WeeklyUsageUSD = prev.WeeklyUsageUSD
			row.MonthlyUsageUSD = prev.MonthlyUsageUSD
			row.DailyWindowStart = prev.DailyWindowStart
			row.WeeklyWindowStart = prev.WeeklyWindowStart
			row.MonthlyWindowStart = prev.MonthlyWindowStart
			row.RowID = prev.RowID
		}
		next[rec.Platform] = row
	}
	for p, rec := range r.rows {
		if rec.UserID == userID {
			if _, kept := next[p]; !kept {
				delete(r.rows, p)
			}
		}
	}
	for p, rec := range next {
		r.rows[p] = rec
	}
	return nil
}

func TestT19AdminQuotaSaveInvalidatesWarmCacheForNextGatewayDecision(t *testing.T) {
	const userID int64 = 42
	const platform = service.PlatformAnthropic
	const otherUser int64 = 43
	ctx := context.Background()

	now := time.Now()
	dayStart := timezone.StartOfDay(now)
	limit := 1.0
	repo := &t19MemQuotaRepo{rows: map[string]service.UserPlatformQuotaRecord{
		platform: {
			RowID: 1, UserID: userID, Platform: platform,
			DailyLimitUSD: &limit, DailyUsageUSD: 5,
			DailyWindowStart: &dayStart,
		},
	}}
	cache := &t19MemQuotaCache{entries: map[string]service.UserPlatformQuotaCacheEntry{}}

	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaCacheTTLSeconds = 3600
	cfg.Billing.UserPlatformQuotaSentinelTTLSeconds = 60
	gateway := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, repo)
	t.Cleanup(gateway.Stop)
	user := &service.User{ID: userID}

	// Gateway read 1 misses the cache, reads the stored row, and warms the cache
	// with limit 1 and usage 5. The request is rejected.
	err := gateway.CheckBillingEligibility(context.Background(), user, nil, nil, nil, platform)
	require.ErrorIs(t, err, service.ErrUserPlatformDailyQuotaExhausted)
	warm, ok, err := cache.GetUserPlatformQuotaCache(ctx, userID, platform)
	require.NoError(t, err)
	require.True(t, ok, "gateway read must warm the cache")
	require.NotNil(t, warm.DailyLimitUSD)
	require.Equal(t, 1.0, *warm.DailyLimitUSD)
	require.Equal(t, 5.0, warm.DailyUsageUSD)

	// A warm entry for an unrelated user must survive the save.
	otherLimit := 1.0
	require.NoError(t, cache.SetUserPlatformQuotaCache(ctx, otherUser, platform,
		&service.UserPlatformQuotaCacheEntry{SchemaVersion: service.UserPlatformQuotaCacheSchemaV1, DailyLimitUSD: &otherLimit}, time.Hour))

	// Admin raises the daily limit to 100 through the real save route.
	handler := buildTestHandler(repo, cache)
	c, w := putReq(t, `{"quotas":[{"platform":"anthropic","daily_limit_usd":100.0,"weekly_limit_usd":null,"monthly_limit_usd":null}]}`)
	handler.UpdateUserPlatformQuotas(c)
	require.Equal(t, 200, w.Code, w.Body.String())

	// The save must drop the warm entry, not leave it to expire.
	_, ok, err = cache.GetUserPlatformQuotaCache(ctx, userID, platform)
	require.NoError(t, err)
	require.False(t, ok, "save must invalidate the warm quota cache entry")
	_, otherOK, err := cache.GetUserPlatformQuotaCache(ctx, otherUser, platform)
	require.NoError(t, err)
	require.True(t, otherOK, "invalidation must not drop another user's warm entry")

	// Next effective gateway read sees the new limit and keeps the existing usage.
	require.NoError(t, gateway.CheckBillingEligibility(context.Background(), user, nil, nil, nil, platform))
	stored, err := repo.GetByUserPlatform(ctx, userID, platform)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.InDelta(t, 5.0, stored.DailyUsageUSD, 1e-9)
	refreshed, ok, err := cache.GetUserPlatformQuotaCache(ctx, userID, platform)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, refreshed.DailyLimitUSD)
	require.Equal(t, 100.0, *refreshed.DailyLimitUSD)
}
