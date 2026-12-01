//go:build unit

package service

// T06/T20 (V06-AC06 / AC32 evidence hardening): OAuth first-login signup must
// snapshot the *merged* platform quota plan — global default_platform_quotas
// overlaid by the auth-source (e.g. linuxdo) platform quota overrides parsed via
// GetAuthSourcePlatformQuotas — into user_platform_quotas through the same
// BulkInsertInitial contract as email registration.
//
// The audit AUDIT_V06_T16_QUOTA_REGISTRATION.md flagged that only the
// FinalizeOAuthEmailAccount → global-default path was covered; the
// resolveSignupGrantPlan → GetAuthSourcePlatformQuotas → BulkInsertInitial path
// had no test. These tests exercise the real OAuth service method offline.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAuthService_OAuthSignupSnapshotsMergedAuthSourcePlatformQuotas(t *testing.T) {
	repo := &userRepoStub{nextID: 91}
	quotaRepo := &userPlatformQuotaRepoStub{}
	svc := newAuthService(repo, map[string]string{
		SettingKeyRegistrationEnabled: "true",
		// Global layer: anthropic gets a fallback daily, openai a weekly, gemini none.
		SettingKeyDefaultPlatformQuotas: `{
			"anthropic": {"daily": 5},
			"openai": {"weekly": 20},
			"gemini": {}
		}`,
		// Auth-source layer: linuxdo enables first-signup grants and overrides
		// anthropic daily, adds a monthly, and pins grok daily to an explicit 0.
		SettingKeyAuthSourceDefaultLinuxDoGrantOnSignup: "true",
		SettingKeyAuthSourcePlatformQuotas("linuxdo"): `{
			"anthropic": {"daily": 1.5, "monthly": 30},
			"grok": {"daily": 0}
		}`,
	}, nil, quotaRepo)
	svc.refreshTokenCache = &refreshTokenCacheStub{}

	tokenPair, user, err := svc.LoginOrRegisterOAuthWithTokenPair(
		context.Background(),
		"linuxdo-901@linuxdo-connect.invalid",
		"linuxdo-quota",
		"",
		"",
		"linuxdo",
	)
	require.NoError(t, err)
	require.NotNil(t, tokenPair)
	require.NotNil(t, user)
	require.Equal(t, int64(91), user.ID)
	require.Len(t, repo.created, 1, "first OAuth login must create the user")

	require.Len(t, quotaRepo.bulkInsertCalls, 1, "OAuth signup must snapshot quota defaults exactly once")
	records := quotaRepo.bulkInsertCalls[0]
	byPlatform := make(map[string]UserPlatformQuotaRecord, len(records))
	for _, rec := range records {
		byPlatform[rec.Platform] = rec
	}

	// gemini has no limit anywhere → no row.
	require.NotContains(t, byPlatform, "gemini")
	// The 6 remaining allowed platforms are unconfigured → no rows.
	require.Len(t, records, 3, "only anthropic/openai/grok carry a configured limit")

	anthropic := byPlatform["anthropic"]
	require.Equal(t, int64(91), anthropic.UserID)
	require.NotNil(t, anthropic.DailyLimitUSD)
	require.InDelta(t, 1.5, *anthropic.DailyLimitUSD, 1e-9, "auth-source daily override wins over global 5")
	require.NotNil(t, anthropic.MonthlyLimitUSD)
	require.InDelta(t, 30.0, *anthropic.MonthlyLimitUSD, 1e-9, "auth-source monthly is merged in")
	require.Nil(t, anthropic.WeeklyLimitUSD)

	openai := byPlatform["openai"]
	require.NotNil(t, openai.WeeklyLimitUSD)
	require.InDelta(t, 20.0, *openai.WeeklyLimitUSD, 1e-9, "global-only platform survives the merge")

	grok := byPlatform["grok"]
	require.NotNil(t, grok.DailyLimitUSD)
	require.InDelta(t, 0.0, *grok.DailyLimitUSD, 1e-9, "auth-source explicit 0 counts as configured")
}

func TestAuthService_OAuthExistingUserDoesNotSnapshotQuotaRows(t *testing.T) {
	existing := &User{
		ID:           92,
		Email:        "linuxdo-902@linuxdo-connect.invalid",
		Username:     "existing-quota",
		Role:         RoleUser,
		Status:       StatusActive,
		TokenVersion: 1,
	}
	repo := &userRepoStub{user: existing}
	quotaRepo := &userPlatformQuotaRepoStub{}
	svc := newAuthService(repo, map[string]string{
		SettingKeyRegistrationEnabled:                   "true",
		SettingKeyAuthSourceDefaultLinuxDoGrantOnSignup: "true",
		SettingKeyAuthSourcePlatformQuotas("linuxdo"):   `{"anthropic": {"daily": 1}}`,
	}, nil, quotaRepo)
	svc.refreshTokenCache = &refreshTokenCacheStub{}

	_, user, err := svc.LoginOrRegisterOAuthWithTokenPair(
		context.Background(),
		existing.Email,
		existing.Username,
		"",
		"",
		"linuxdo",
	)
	require.NoError(t, err)
	require.Equal(t, existing.ID, user.ID)
	require.Empty(t, repo.created, "existing OAuth user must not be recreated")
	require.Empty(t, quotaRepo.bulkInsertCalls, "existing users must not get quota rows on login")
}
