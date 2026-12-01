//go:build integration

package repository

// T16 / V06-AC06 / V06-AC32: real-database evidence for registration → quota rows.
//
// TestV06AC06RegistrationPersistsConfiguredPlatformQuotas (committed) already
// proves that registration writes rows for kimi/zhipu/deepseek and skips an
// empty platform config. This file covers the two remaining DB-level edges that
// the audit AUDIT_V06_T16_QUOTA_REGISTRATION.md called out and no committed test
// reads back from PostgreSQL:
//   - an explicit 0 limit is persisted as a non-NULL 0 value (0 counts as
//     configured, it must not be collapsed into "no row" or NULL);
//   - registration with no configured limits leaves user_platform_quotas
//     completely empty.
//
// It runs under the `integration` build tag with the private PostgreSQL
// fixture; it never contacts a supplier or the network.

import (
	"context"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/userplatformquota"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type quotaRowSnapshot struct {
	Platform     string
	DailyLimit   *float64
	WeeklyLimit  *float64
	MonthlyLimit *float64
	DailyUsage   float64
}

func newRegistrationQuotaAuthService(
	t *testing.T,
	client *dbent.Client,
	settings map[string]string,
) *service.AuthService {
	t.Helper()

	// Settings stay in memory so the shared integration database's settings
	// table is never written and other tests cannot observe these flags.
	settingRepo := &invitationRaceSettingRepo{values: settings}

	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:     "local-registration-quota-fixture-not-a-shared-secret",
			ExpireHour: 1,
		},
		Default: config.DefaultConfig{
			UserBalance:     1,
			UserConcurrency: 2,
		},
	}
	settingSvc := service.NewSettingService(settingRepo, cfg)
	userRepo := NewUserRepository(client, integrationDB)
	quotaRepo := NewUserPlatformQuotaServiceAdapter(NewUserPlatformQuotaRepository(client))
	return service.NewAuthService(
		client,
		userRepo,
		nil,
		nil,
		cfg,
		settingSvc,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		quotaRepo,
	)
}

// registerFixtureUser registers a throwaway user and deletes it (and its
// cascading quota rows) at test end, so the shared fixture database stays clean.
func registerFixtureUser(t *testing.T, authSvc *service.AuthService) *service.User {
	t.Helper()
	email := "reg-quota-" + uuid.NewString() + "@example.test"
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(
			context.Background(),
			`DELETE FROM users WHERE email = $1`,
			email,
		)
		require.NoError(t, err)
	})

	_, user, err := authSvc.Register(context.Background(), email, "LocalOnly-Fixture-Password!")
	require.NoError(t, err)
	require.NotNil(t, user)
	require.Positive(t, user.ID)
	require.Equal(t, email, user.Email)
	return user
}

func listQuotaRows(t *testing.T, client *dbent.Client, userID int64) []quotaRowSnapshot {
	t.Helper()
	rows, err := client.UserPlatformQuota.Query().
		Where(
			userplatformquota.UserIDEQ(userID),
			userplatformquota.DeletedAtIsNil(),
		).
		All(context.Background())
	require.NoError(t, err, "read user_platform_quotas for user %d", userID)

	out := make([]quotaRowSnapshot, 0, len(rows))
	for _, row := range rows {
		out = append(out, quotaRowSnapshot{
			Platform:     row.Platform,
			DailyLimit:   row.DailyLimitUsd,
			WeeklyLimit:  row.WeeklyLimitUsd,
			MonthlyLimit: row.MonthlyLimitUsd,
			DailyUsage:   row.DailyUsageUsd,
		})
	}
	return out
}

func TestRegistrationPersistsExplicitZeroQuotaLimitsToDatabase(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)

	authSvc := newRegistrationQuotaAuthService(t, client, map[string]string{
		service.SettingKeyRegistrationEnabled: "true",
		service.SettingKeyEmailVerifyEnabled:  "false",
		service.SettingKeyDefaultPlatformQuotas: `{
			"anthropic": {"daily": 5},
			"grok": {"monthly": 0},
			"openai": {},
			"gemini": {"daily": 0, "weekly": 0, "monthly": 0}
		}`,
	})

	user := registerFixtureUser(t, authSvc)

	persisted, err := client.User.Get(ctx, user.ID)
	require.NoError(t, err, "the registered user row must exist in the same database")
	require.Equal(t, user.Email, persisted.Email)

	rows := listQuotaRows(t, client, user.ID)
	byPlatform := make(map[string]quotaRowSnapshot, len(rows))
	for _, row := range rows {
		byPlatform[row.Platform] = row
	}

	require.Len(t, rows, 3, "only anthropic/grok/gemini carry a configured limit")
	require.NotContains(t, byPlatform, "openai", "empty platform config must not create a row")

	anthropicRow := byPlatform["anthropic"]
	require.NotNil(t, anthropicRow.DailyLimit)
	require.InDelta(t, 5.0, *anthropicRow.DailyLimit, 1e-9)
	require.Nil(t, anthropicRow.WeeklyLimit)
	require.Nil(t, anthropicRow.MonthlyLimit)

	// An explicit 0 must round-trip as SQL 0, not as NULL and not as a missing row.
	grokRow := byPlatform["grok"]
	require.NotNil(t, grokRow.MonthlyLimit, "explicit 0 limit must be stored, not dropped")
	require.InDelta(t, 0.0, *grokRow.MonthlyLimit, 1e-9)

	geminiRow := byPlatform["gemini"]
	require.NotNil(t, geminiRow.DailyLimit)
	require.NotNil(t, geminiRow.WeeklyLimit)
	require.NotNil(t, geminiRow.MonthlyLimit)
	require.InDelta(t, 0.0, *geminiRow.DailyLimit, 1e-9)
	require.InDelta(t, 0.0, *geminiRow.WeeklyLimit, 1e-9)
	require.InDelta(t, 0.0, *geminiRow.MonthlyLimit, 1e-9)
	require.InDelta(t, 0.0, geminiRow.DailyUsage, 1e-9, "initial usage must start at 0")
}

func TestRegistrationWithoutConfiguredLimitsWritesNoQuotaRowsToDatabase(t *testing.T) {
	client := testEntClient(t)

	authSvc := newRegistrationQuotaAuthService(t, client, map[string]string{
		service.SettingKeyRegistrationEnabled:   "true",
		service.SettingKeyEmailVerifyEnabled:    "false",
		service.SettingKeyDefaultPlatformQuotas: `{}`,
	})

	user := registerFixtureUser(t, authSvc)
	require.Positive(t, user.ID)

	rows := listQuotaRows(t, client, user.ID)
	require.Empty(t, rows, "unconfigured registration must leave user_platform_quotas empty")

	// Sanity: the read helper is not masking an empty table.
	var total int
	total, err := client.UserPlatformQuota.Query().
		Where(userplatformquota.UserIDEQ(user.ID)).
		Count(context.Background())
	require.NoError(t, err)
	require.Zero(t, total)
}
