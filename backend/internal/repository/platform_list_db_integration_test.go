//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	dbmigrations "github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func platformConstraintExists(t *testing.T, ctx context.Context, client *dbent.Client, table, constraint string) bool {
	t.Helper()
	rows, err := client.QueryContext(ctx, `
SELECT 1
FROM pg_constraint c
JOIN pg_class tbl ON tbl.oid = c.conrelid
JOIN pg_namespace ns ON ns.oid = tbl.relnamespace
WHERE ns.nspname = 'public' AND tbl.relname = $1 AND c.conname = $2`, table, constraint)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	exists := rows.Next()
	require.NoError(t, rows.Err())
	return exists
}

// 迁移 260 可在仍带旧约束的数据库上重复执行；渠道监控约束不受影响。
func TestMigration260DropsPlatformCheckConstraints(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()

	for _, stmt := range []string{
		`ALTER TABLE user_platform_quotas DROP CONSTRAINT IF EXISTS user_platform_quotas_platform_check`,
		`ALTER TABLE user_platform_quotas ADD CONSTRAINT user_platform_quotas_platform_check
			CHECK (platform IN ('anthropic', 'openai', 'gemini', 'antigravity', 'grok', 'seedace'))`,
	} {
		_, err := client.ExecContext(ctx, stmt)
		require.NoError(t, err)
	}
	require.True(t, platformConstraintExists(t, ctx, client, "user_platform_quotas", "user_platform_quotas_platform_check"))

	migrationSQL, err := dbmigrations.FS.ReadFile("260_drop_platform_check_constraints.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = client.ExecContext(ctx, string(migrationSQL))
		require.NoError(t, err)
	}
	require.False(t, platformConstraintExists(t, ctx, client, "user_platform_quotas", "user_platform_quotas_platform_check"))
	require.True(t, platformConstraintExists(t, ctx, client, "channel_monitors", "channel_monitors_provider_check"))
	require.True(t, platformConstraintExists(t, ctx, client, "channel_monitor_request_templates", "channel_monitor_request_templates_provider_check"))

	// 数据库层允许未来的新平台；应用层仍会拒绝它。
	userID := mustCreateUserForQuota(t, client)
	_, err = client.ExecContext(ctx, `
INSERT INTO user_platform_quotas (user_id, platform, daily_limit_usd, daily_usage_usd, weekly_usage_usd, monthly_usage_usd, created_at, updated_at)
VALUES ($1, 'foo', 1, 0, 0, 0, NOW(), NOW())`, userID)
	require.NoError(t, err)
}

func TestUserPlatformQuotaRepositoryRejectsUnregisteredPlatform(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	txCtx := dbent.NewTxContext(ctx, tx)
	client := tx.Client()

	userID := mustCreateUserForQuota(t, client)
	repo := NewUserPlatformQuotaRepository(client)
	daily := 5.0
	require.NoError(t, repo.UpsertForUser(txCtx, userID, []UserPlatformQuotaRecord{
		{UserID: userID, Platform: "anthropic", DailyLimitUSD: &daily},
	}))

	for _, platform := range []string{"foo", "ollama"} {
		err := repo.BulkInsertInitial(txCtx, []UserPlatformQuotaRecord{
			{UserID: userID, Platform: "openai", DailyLimitUSD: &daily},
			{UserID: userID, Platform: platform, DailyLimitUSD: &daily},
		})
		require.ErrorContains(t, err, "is not allowed", platform)
		err = repo.UpsertForUser(txCtx, userID, []UserPlatformQuotaRecord{
			{UserID: userID, Platform: platform, DailyLimitUSD: &daily},
		})
		require.ErrorContains(t, err, "is not allowed", platform)
		require.ErrorContains(t, repo.IncrementUsageWithReset(txCtx, userID, platform, 1, time.Now()), "is not allowed", platform)
		_, err = client.UserPlatformQuota.Create().SetUserID(userID).SetPlatform(platform).Save(txCtx)
		require.ErrorContains(t, err, "is not allowed", platform)
	}

	// 整批在发出 SQL 前被拒绝，既有记录不会被软删或部分写入。
	got, err := repo.ListByUser(txCtx, userID)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "anthropic", got[0].Platform)
}

// The signup snapshot uses BulkInsertInitial; the former six-platform CHECK
// rejected this entire batch even though all three limits are configured.
func TestUserPlatformQuotaRepositoryPersistsNewSignupDefaults(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	txCtx := dbent.NewTxContext(ctx, tx)
	client := tx.Client()
	repo := NewUserPlatformQuotaRepository(client)
	userID := mustCreateUserForQuota(t, client)
	daily, weekly, monthly := 1.0, 2.0, 3.0

	require.NoError(t, repo.BulkInsertInitial(txCtx, []UserPlatformQuotaRecord{
		{UserID: userID, Platform: domain.PlatformKimi, DailyLimitUSD: &daily},
		{UserID: userID, Platform: domain.PlatformZhipu, WeeklyLimitUSD: &weekly},
		{UserID: userID, Platform: domain.PlatformDeepSeek, MonthlyLimitUSD: &monthly},
	}))
	records, err := repo.ListByUser(txCtx, userID)
	require.NoError(t, err)
	require.Len(t, records, 3)
	limits := make(map[string][3]*float64, len(records))
	for _, record := range records {
		limits[record.Platform] = [3]*float64{record.DailyLimitUSD, record.WeeklyLimitUSD, record.MonthlyLimitUSD}
	}
	require.Equal(t, map[string][3]*float64{
		domain.PlatformKimi:     {&daily, nil, nil},
		domain.PlatformZhipu:    {nil, &weekly, nil},
		domain.PlatformDeepSeek: {nil, nil, &monthly},
	}, limits)
}
