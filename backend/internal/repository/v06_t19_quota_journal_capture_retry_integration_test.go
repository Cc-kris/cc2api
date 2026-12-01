//go:build integration

package repository

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// A redis.Client may retry a script after an ambiguous transport failure. The
// per-invocation marker key must make that retry a no-op: one stream entry, one
// usage increment, one pending field. CaptureQuotaUsage's own comment claims this
// guarantee, but only the replay side was covered before.
func TestT19QuotaJournalCaptureRetryIsIdempotent(t *testing.T) {
	ctx := context.Background()
	cache := &billingCache{rdb: integrationRedis}
	repo := &userPlatformQuotaRepository{client: integrationEntClient}
	user := mustCreateUserForQuota(t, integrationEntClient)
	mustSeedQuotaRow(t, ctx, repo, user, "openai")
	rec, err := repo.GetByUserPlatform(ctx, user, "openai")
	require.NoError(t, err)
	limit := 10.0
	cacheKey := userPlatformQuotaCacheKey(user, "openai")
	t.Cleanup(func() { integrationRedis.Del(ctx, cacheKey) })
	require.NoError(t, cache.SetUserPlatformQuotaCache(ctx, user, "openai", &service.UserPlatformQuotaCacheEntry{
		QuotaRowID: rec.RowID, DailyLimitUSD: &limit, SchemaVersion: service.UserPlatformQuotaCacheSchemaV1, SeedOnly: true,
	}, time.Hour))

	at := time.Now().UTC().Truncate(time.Microsecond)
	before, err := integrationRedis.XLen(ctx, quotaJournalKey).Result()
	require.NoError(t, err)
	keys := []string{cacheKey, quotaJournalKey, quotaJournalKey + ":capture:" + uuid.NewString(), quotaJournalPendingKey}
	args := []any{service.UserPlatformQuotaCacheSchemaV1, "0.25", at.Unix(), timezone.StartOfDay(at).Unix(),
		timezone.StartOfWeek(at).Unix(), int64(3600), at.UnixMicro(), rec.RowID}

	first, err := captureQuotaScript.Run(ctx, integrationRedis, keys, args...).Int()
	require.NoError(t, err)
	require.Equal(t, 1, first)
	second, err := captureQuotaScript.Run(ctx, integrationRedis, keys, args...).Int()
	require.NoError(t, err)
	require.Equal(t, 1, second, "a retried invocation must report the same handled result")

	after, err := integrationRedis.XLen(ctx, quotaJournalKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, before+1, after, "retry must not append a second stream entry")
	usage, err := integrationRedis.HGet(ctx, cacheKey, "daily_usage").Float64()
	require.NoError(t, err)
	require.Equal(t, 0.25, usage, "retry must not double-count the projection")
	pending, err := integrationRedis.HGet(ctx, quotaJournalPendingKey, strconv.FormatInt(rec.RowID, 10)).Result()
	require.NoError(t, err)
	require.NotEmpty(t, pending)

	// Leave the shared journal exactly as this test found it for later suites.
	t.Cleanup(func() {
		integrationRedis.XDel(ctx, quotaJournalKey, pending)
		integrationRedis.HDel(ctx, quotaJournalPendingKey, strconv.FormatInt(rec.RowID, 10))
	})
}

// A wrong Redis key type must degrade to direct persistence, never half-commit:
// the script rejects before XADD, so the caller sees (false, nil) and writes the
// usage itself. The pending hash is shared, so this test preserves and restores it.
func TestT19QuotaJournalCaptureWrongKeyTypeFallsBackWithoutWrites(t *testing.T) {
	ctx := context.Background()
	cache := &billingCache{rdb: integrationRedis}
	repo := &userPlatformQuotaRepository{client: integrationEntClient}
	user := mustCreateUserForQuota(t, integrationEntClient)
	mustSeedQuotaRow(t, ctx, repo, user, "openai")
	rec, err := repo.GetByUserPlatform(ctx, user, "openai")
	require.NoError(t, err)
	limit := 10.0
	cacheKey := userPlatformQuotaCacheKey(user, "openai")
	t.Cleanup(func() { integrationRedis.Del(ctx, cacheKey) })
	require.NoError(t, cache.SetUserPlatformQuotaCache(ctx, user, "openai", &service.UserPlatformQuotaCacheEntry{
		QuotaRowID: rec.RowID, DailyLimitUSD: &limit, SchemaVersion: service.UserPlatformQuotaCacheSchemaV1, SeedOnly: true,
	}, time.Hour))

	backup := quotaJournalPendingKey + ":t19-backup:" + uuid.NewString()
	existed, err := integrationRedis.Exists(ctx, quotaJournalPendingKey).Result()
	require.NoError(t, err)
	if existed == 1 {
		require.NoError(t, integrationRedis.Rename(ctx, quotaJournalPendingKey, backup).Err())
	}
	t.Cleanup(func() {
		integrationRedis.Del(ctx, quotaJournalPendingKey)
		if existed == 1 {
			integrationRedis.Rename(ctx, backup, quotaJournalPendingKey)
		}
	})
	require.NoError(t, integrationRedis.Set(ctx, quotaJournalPendingKey, "not-a-hash", 0).Err())

	before, err := integrationRedis.XLen(ctx, quotaJournalKey).Result()
	require.NoError(t, err)
	at := time.Now().UTC().Truncate(time.Microsecond)
	captured, err := cache.CaptureQuotaUsageForRow(ctx, user, "openai", 0.5, at, time.Hour, rec.RowID)
	require.NoError(t, err)
	require.False(t, captured, "a rejected capture must fall back to direct persistence")

	after, err := integrationRedis.XLen(ctx, quotaJournalKey).Result()
	require.NoError(t, err)
	require.Equal(t, before, after, "a rejected capture must not enqueue")
	usage, err := integrationRedis.HGet(ctx, cacheKey, "daily_usage").Float64()
	require.NoError(t, err)
	require.Zero(t, usage, "a rejected capture must leave the projection unchanged")

	// Restoring a hash key makes the same call succeed.
	require.NoError(t, integrationRedis.Del(ctx, quotaJournalPendingKey).Err())
	captured, err = cache.CaptureQuotaUsageForRow(ctx, user, "openai", 0.5, at, time.Hour, rec.RowID)
	require.NoError(t, err)
	require.True(t, captured)
	after, err = integrationRedis.XLen(ctx, quotaJournalKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, before+1, after)

	entry, err := integrationRedis.HGet(ctx, quotaJournalPendingKey, strconv.FormatInt(rec.RowID, 10)).Result()
	require.NoError(t, err)
	t.Cleanup(func() {
		integrationRedis.XDel(ctx, quotaJournalKey, entry)
		integrationRedis.HDel(ctx, quotaJournalPendingKey, strconv.FormatInt(rec.RowID, 10))
	})
}
