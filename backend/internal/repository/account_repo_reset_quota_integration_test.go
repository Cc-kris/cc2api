//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

const resetQuotaSeedExtra = `{"quota_used": 9, "quota_daily_used": 4, "quota_weekly_used": 7,
	"quota_daily_start": "2026-11-26T00:00:00Z", "quota_weekly_start": "2026-11-20T00:00:00Z",
	"quota_daily_reset_at": "2026-11-27T00:00:00Z", "quota_weekly_reset_at": "2026-12-04T00:00:00Z",
	"quota_daily_reset_mode": "fixed", "quota_limit": 100}`

// seedResetQuotaAccount inserts one anthropic apikey account with quota usage,
// a rate-limit cooldown, an overload block and a temp-unschedulable block.
func seedResetQuotaAccount(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var id int64
	err := db.QueryRowContext(context.Background(), `
		INSERT INTO accounts (name, platform, type, extra, rate_limited_at, rate_limit_reset_at,
			overload_until, temp_unschedulable_until, temp_unschedulable_reason)
		VALUES ($1, 'anthropic', 'apikey', $2::jsonb, NOW(), NOW() + interval '1 hour',
			NOW() + interval '2 hour', NOW() + interval '3 hour', 'keep-me')
		RETURNING id`, "t52-reset-quota", resetQuotaSeedExtra).Scan(&id)
	require.NoError(t, err)
	return id
}

func countResetQuotaOutbox(t *testing.T, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, id int64) int {
	t.Helper()
	var n int
	require.NoError(t, q.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1 AND event_type = $2`,
		id, service.SchedulerOutboxEventAccountChanged).Scan(&n))
	return n
}

// TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_RealPG_MeteringAndCooldownCommitTogether
// runs the real UPDATE against PostgreSQL. Usage counters and window starts are
// cleared, the rate-limit cooldown is cleared, overload and temp-unschedulable
// blocks and fixed-mode config survive, and exactly one account_changed outbox
// row is published.
func TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_RealPG_MeteringAndCooldownCommitTogether(t *testing.T) {
	ctx := t.Context()
	client, db := isolatedSuiteDB(t)
	id := seedResetQuotaAccount(t, db)
	repo := newAccountRepositoryWithSQL(client, db, nil)
	cache := NewSchedulerCache(testRedis(t))
	before, err := repo.GetByID(ctx, id)
	require.NoError(t, err)
	require.NoError(t, cache.SetAccount(ctx, before))

	require.NoError(t, repo.ResetQuotaUsedAndClearRateLimitCooldown(ctx, id))

	var extraRaw []byte
	var rateLimited, rateLimitReset, overload, tempUntil sql.NullTime
	var tempReason sql.NullString
	require.NoError(t, db.QueryRowContext(context.Background(), `
		SELECT extra, rate_limited_at, rate_limit_reset_at, overload_until,
			temp_unschedulable_until, temp_unschedulable_reason
		FROM accounts WHERE id = $1`, id).Scan(&extraRaw, &rateLimited, &rateLimitReset,
		&overload, &tempUntil, &tempReason))

	var extra map[string]any
	require.NoError(t, json.Unmarshal(extraRaw, &extra))
	for _, key := range []string{"quota_used", "quota_daily_used", "quota_weekly_used"} {
		require.Equal(t, float64(0), extra[key], key)
	}
	for _, key := range []string{"quota_daily_start", "quota_weekly_start",
		"quota_daily_reset_at", "quota_weekly_reset_at"} {
		require.NotContains(t, extra, key)
	}
	require.Equal(t, "fixed", extra["quota_daily_reset_mode"])
	require.Equal(t, float64(100), extra["quota_limit"])

	require.False(t, rateLimited.Valid, "rate_limited_at must be cleared")
	require.False(t, rateLimitReset.Valid, "rate_limit_reset_at must be cleared")
	require.True(t, overload.Valid, "overload_until must survive a quota reset")
	require.True(t, tempUntil.Valid, "temp_unschedulable_until must survive a quota reset")
	require.Equal(t, "keep-me", tempReason.String)

	require.Equal(t, 1, countResetQuotaOutbox(t, db, id), "exactly one account_changed outbox row")
	var eventID int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT id FROM scheduler_outbox WHERE account_id = $1`, id).Scan(&eventID))
	stale, err := cache.GetAccount(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, stale)
	require.NotNil(t, stale.RateLimitResetAt)
	require.Equal(t, float64(9), stale.Extra["quota_used"])

	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Gateway.Scheduling.OutboxPollIntervalSeconds = 3600
	cfg.Gateway.Scheduling.DbFallbackEnabled = true
	snapshot := service.NewSchedulerSnapshotService(cache, NewSchedulerOutboxRepository(db), repo, NewGroupRepository(client, db), cfg)
	snapshot.Start()
	t.Cleanup(snapshot.Stop)
	require.Eventually(t, func() bool {
		watermark, err := cache.GetOutboxWatermark(ctx)
		return err == nil && watermark == eventID
	}, 5*time.Second, 20*time.Millisecond)
	cached, err := cache.GetAccount(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, cached)
	require.Nil(t, cached.RateLimitedAt)
	require.Nil(t, cached.RateLimitResetAt)
	require.Equal(t, float64(0), cached.Extra["quota_used"])
	require.Equal(t, before.OverloadUntil, cached.OverloadUntil)
	require.Equal(t, before.TempUnschedulableUntil, cached.TempUnschedulableUntil)
}

// TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_RealPG_MissingOrDeletedAccountWritesNothing
// covers both no-row paths against PostgreSQL: an id that never existed and a
// soft-deleted account. Each returns ErrAccountNotFound, leaves the stored
// extra untouched, and publishes no outbox row.
func TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_RealPG_MissingOrDeletedAccountWritesNothing(t *testing.T) {
	_, db := isolatedSuiteDB(t)
	repo := newAccountRepositoryWithSQL(nil, db, nil)
	ctx := context.Background()

	// Never existed: use an id outside any row this test seeds.
	const missingID = int64(2147483000)
	require.ErrorIs(t, repo.ResetQuotaUsedAndClearRateLimitCooldown(ctx, missingID), service.ErrAccountNotFound)
	require.Equal(t, 0, countResetQuotaOutbox(t, db, missingID))

	// Soft-deleted: a live account that was deleted before the reset.
	deletedID := seedResetQuotaAccount(t, db)
	_, err := db.ExecContext(ctx, `UPDATE accounts SET deleted_at = NOW() WHERE id = $1`, deletedID)
	require.NoError(t, err)
	require.ErrorIs(t, repo.ResetQuotaUsedAndClearRateLimitCooldown(ctx, deletedID), service.ErrAccountNotFound)
	require.Equal(t, 0, countResetQuotaOutbox(t, db, deletedID))

	var extraRaw []byte
	require.NoError(t, db.QueryRowContext(ctx, `SELECT extra FROM accounts WHERE id = $1`, deletedID).Scan(&extraRaw))
	var extra map[string]any
	require.NoError(t, json.Unmarshal(extraRaw, &extra))
	require.Equal(t, float64(9), extra["quota_used"], "a deleted account's quota must not change")
}
