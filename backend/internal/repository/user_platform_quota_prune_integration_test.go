//go:build integration

package repository

import (
	"context"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/userplatformquota"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	dbmigrations "github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestMigration266PrunesAndRestoresOnlyActiveUnconfiguredQuotas(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	txCtx := dbent.NewTxContext(ctx, tx)
	client := tx.Client()
	user := mustCreateUser(t, client, &service.User{Balance: 100})
	userID := user.ID
	_, err := client.ExecContext(txCtx, `INSERT INTO user_platform_quotas
		(user_id, platform, daily_limit_usd, daily_usage_usd, deleted_at)
		VALUES ($1,'anthropic',NULL,3,NULL), ($1,'openai',0,4,NULL), ($1,'gemini',NULL,5,NOW())`, userID)
	require.NoError(t, err)

	// Read through the production eligibility service without a Redis projection
	// so that each decision reflects the current state of the migration transaction.
	quotas := NewUserPlatformQuotaServiceAdapter(NewUserPlatformQuotaRepository(client))
	users := NewUserRepository(client, integrationDB)
	billing := service.NewBillingCacheService(nil, users, nil, nil, nil, nil, &config.Config{}, quotas)
	t.Cleanup(billing.Stop)
	assertEligibility := func(phase string) {
		t.Helper()
		require.NoError(t, billing.CheckBillingEligibility(txCtx, user, nil, nil, nil, service.PlatformAnthropic), phase)
		require.ErrorIs(t, billing.CheckBillingEligibility(txCtx, user, nil, nil, nil, service.PlatformOpenAI), service.ErrUserPlatformDailyQuotaExhausted, phase)
	}
	assertEligibility("before migration")
	migration, err := dbmigrations.FS.ReadFile("266_prune_unconfigured_user_platform_quotas.sql")
	require.NoError(t, err)
	before, err := client.UserPlatformQuota.Query().Where(userplatformquota.UserIDEQ(userID), userplatformquota.DeletedAtIsNil()).Count(txCtx)
	require.NoError(t, err)
	for _, phase := range []string{"after migration", "after migration rerun"} {
		_, err = client.ExecContext(txCtx, string(migration))
		require.NoError(t, err)
		count, err := client.UserPlatformQuota.Query().Where(userplatformquota.UserIDEQ(userID), userplatformquota.DeletedAtIsNil()).Count(txCtx)
		require.NoError(t, err)
		require.Equal(t, before-1, count)
		kept, err := client.UserPlatformQuota.Query().Where(userplatformquota.UserIDEQ(userID), userplatformquota.PlatformEQ("openai")).Only(txCtx)
		require.NoError(t, err)
		require.NotNil(t, kept.DailyLimitUsd)
		require.Zero(t, *kept.DailyLimitUsd)
		assertEligibility(phase)
	}
	// Restore only rows whose active key is still absent, without overwriting any new settings.
	result, err := client.ExecContext(txCtx, `INSERT INTO user_platform_quotas
		(id,user_id,platform,daily_limit_usd,weekly_limit_usd,monthly_limit_usd,daily_usage_usd,
		 weekly_usage_usd,monthly_usage_usd,daily_window_start,weekly_window_start,monthly_window_start,
		 created_at,updated_at,deleted_at)
		SELECT id,user_id,platform,daily_limit_usd,weekly_limit_usd,monthly_limit_usd,daily_usage_usd,
		 weekly_usage_usd,monthly_usage_usd,daily_window_start,weekly_window_start,monthly_window_start,
		 created_at,updated_at,deleted_at
		FROM user_platform_quotas_backup_266 WHERE user_id=$1 ON CONFLICT DO NOTHING`, userID)
	require.NoError(t, err)
	rows, err := result.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, rows)
	restored, err := client.UserPlatformQuota.Query().Where(userplatformquota.UserIDEQ(userID), userplatformquota.PlatformEQ("anthropic")).Only(txCtx)
	require.NoError(t, err)
	require.InDelta(t, 3, restored.DailyUsageUsd, 1e-9)
	finalCount, err := client.UserPlatformQuota.Query().Where(userplatformquota.UserIDEQ(userID), userplatformquota.DeletedAtIsNil()).Count(txCtx)
	require.NoError(t, err)
	require.Equal(t, before, finalCount)
	assertEligibility("after restore")
}
