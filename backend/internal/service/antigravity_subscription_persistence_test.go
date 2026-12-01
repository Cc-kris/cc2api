package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

type antigravitySubscriptionRepoSpy struct {
	AccountRepository
	writes int
	id     int64
	stored map[string]any
}

func (r *antigravitySubscriptionRepoSpy) UpdateCredentials(_ context.Context, id int64, credentials map[string]any) error {
	r.writes++
	r.id = id
	r.stored = cloneCredentials(credentials)
	return nil
}

func TestAntigravityPaidSubscriptionPersistsAbnormalAndKeepsPaidRoute(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "")
	for _, tc := range []struct{ tier, plan string }{
		{tier: "g1-pro-tier", plan: "Pro"},
		{tier: "g1-ultra-tier", plan: "Ultra"},
	} {
		t.Run(tc.plan, func(t *testing.T) {
			// Start at the synthetic enrichment response. No OAuth exchange,
			// privacy hook, or gateway transport is invoked in this test.
			observation := NormalizeAntigravitySubscription(&antigravity.LoadCodeAssistResponse{
				PaidTier: &antigravity.PaidTierInfo{ID: tc.tier},
				IneligibleTiers: []*antigravity.IneligibleTier{
					{ReasonMessage: " fixture ineligible tier "},
				},
			})
			info := &AntigravityTokenInfo{AccessToken: "fixture-access-placeholder"}
			info.applyCodeAssistResult(&loadCodeAssistResult{ProjectID: "fixture-project", Subscription: &observation})
			require.Equal(t, tc.plan, info.PlanType)

			account := &Account{ID: 42, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: map[string]any{
				"plan_type": tc.plan,
			}}
			var oauth AntigravityOAuthService // only the pure credential builder is needed
			credentials := MergeCredentials(account.Credentials, oauth.BuildAccountCredentials(info))
			repo := &antigravitySubscriptionRepoSpy{}
			require.NoError(t, persistAccountCredentials(context.Background(), repo, account, credentials))
			require.Equal(t, 1, repo.writes)
			require.Equal(t, account.ID, repo.id)
			require.Equal(t, tc.plan, repo.stored["plan_type"])
			require.Equal(t, "abnormal", repo.stored["subscription_status"])
			require.NotContains(t, repo.stored, "subscription_error")
			require.Equal(t, "fixture-project", repo.stored["project_id"])

			// Use only the captured repository payload, not the refreshed token object.
			reloaded := &Account{ID: repo.id, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: repo.stored}
			require.Equal(t, "https://daily-cloudcode-pa.googleapis.com", resolveAntigravityForwardBaseURL(reloaded))
		})
	}
}

func TestAntigravityRefreshKeepsManualRefreshTokenUnlessNewTokenReturned(t *testing.T) {
	var oauth AntigravityOAuthService
	old := map[string]any{"access_token": "fixture-old-access", "refresh_token": "fixture-manual-refresh"}

	// A refresh that returns no new refresh token must keep the stored one.
	withoutNew := &AntigravityTokenInfo{AccessToken: "fixture-renewed-access"}
	merged := MergeCredentials(old, oauth.BuildAccountCredentials(withoutNew))
	require.Equal(t, "fixture-renewed-access", merged["access_token"])
	require.Equal(t, "fixture-manual-refresh", merged["refresh_token"])

	// A newly returned refresh token takes precedence over the stored one.
	withNew := &AntigravityTokenInfo{AccessToken: "fixture-renewed-access", RefreshToken: "fixture-rotated-refresh"}
	merged = MergeCredentials(old, oauth.BuildAccountCredentials(withNew))
	require.Equal(t, "fixture-rotated-refresh", merged["refresh_token"])
}

func TestAntigravitySubscriptionCredentialsDistinguishNoObservationFromHealthy(t *testing.T) {
	var oauth AntigravityOAuthService
	old := map[string]any{"plan_type": "Pro", "subscription_status": "abnormal"}
	info := &AntigravityTokenInfo{}
	info.applyCodeAssistResult(nil)
	credentials := oauth.BuildAccountCredentials(info)
	require.NotContains(t, credentials, "subscription_status")
	credentials = MergeCredentials(old, credentials)
	require.Equal(t, "Pro", credentials["plan_type"])
	require.Equal(t, "abnormal", credentials["subscription_status"])

	observation := NormalizeAntigravitySubscription(&antigravity.LoadCodeAssistResponse{
		PaidTier: &antigravity.PaidTierInfo{ID: "g1-pro-tier"},
	})
	info.applyCodeAssistResult(&loadCodeAssistResult{Subscription: &observation})
	credentials = MergeCredentials(old, oauth.BuildAccountCredentials(info))
	require.Equal(t, "Pro", credentials["plan_type"])
	require.Equal(t, "", credentials["subscription_status"])
}

func TestAntigravityUltraAbnormalThenConfirmedHealthyThroughObservationPath(t *testing.T) {
	ctx := context.Background()
	var oauth AntigravityOAuthService
	account := &Account{ID: 77, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: map[string]any{
		"access_token":  "fixture-old-access",
		"refresh_token": "fixture-manual-refresh",
	}}
	repo := &antigravitySubscriptionRepoSpy{}

	// Same sequence as enrichment, token build and persistence; no OAuth exchange or provider call.
	persistObservation := func(resp *antigravity.LoadCodeAssistResponse) {
		observation := NormalizeAntigravitySubscription(resp)
		info := &AntigravityTokenInfo{AccessToken: "fixture-renewed-access"}
		info.applyCodeAssistResult(&loadCodeAssistResult{ProjectID: "fixture-project", Subscription: &observation})
		credentials := MergeCredentials(account.Credentials, oauth.BuildAccountCredentials(info))
		require.NoError(t, persistAccountCredentials(ctx, repo, account, credentials))
	}

	// Step 1: Ultra tier with an ineligible reason is persisted as abnormal, plan kept.
	persistObservation(&antigravity.LoadCodeAssistResponse{
		PaidTier:        &antigravity.PaidTierInfo{ID: "g1-ultra-tier"},
		IneligibleTiers: []*antigravity.IneligibleTier{{ReasonMessage: " fixture ineligible tier "}},
	})
	require.Equal(t, 1, repo.writes)
	require.Equal(t, "Ultra", repo.stored["plan_type"])
	require.Equal(t, "abnormal", repo.stored["subscription_status"])
	require.NotContains(t, repo.stored, "subscription_error")
	require.Equal(t, "fixture-project", repo.stored["project_id"])
	require.Equal(t, "fixture-manual-refresh", repo.stored["refresh_token"])

	// Step 2: a confirmed healthy Ultra observation replaces the stored abnormal status with empty.
	persistObservation(&antigravity.LoadCodeAssistResponse{
		PaidTier: &antigravity.PaidTierInfo{ID: "g1-ultra-tier"},
	})
	require.Equal(t, 2, repo.writes)
	require.Equal(t, "Ultra", repo.stored["plan_type"])
	require.Contains(t, repo.stored, "subscription_status")
	require.Equal(t, "", repo.stored["subscription_status"])
	require.NotContains(t, repo.stored, "subscription_error")
	require.Equal(t, "fixture-project", repo.stored["project_id"])
	require.Equal(t, "fixture-manual-refresh", repo.stored["refresh_token"])
}

func TestAntigravityNonPaidIneligibleObservationPersistsAbnormalAndKeepsProdRoute(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "")
	for _, tc := range []struct {
		name, storedPlan string
		tier             *antigravity.PaidTierInfo
	}{
		{name: "confirmed free", storedPlan: "Free", tier: &antigravity.PaidTierInfo{ID: "free-tier"}},
		{name: "no tier observed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observation := NormalizeAntigravitySubscription(&antigravity.LoadCodeAssistResponse{
				PaidTier:        tc.tier,
				IneligibleTiers: []*antigravity.IneligibleTier{{ReasonMessage: " fixture-only reason "}},
			})
			require.Equal(t, "fixture-only reason", observation.SubscriptionError)
			account := &Account{ID: 91, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: map[string]any{
				"plan_type":     tc.storedPlan,
				"refresh_token": "fixture-manual-refresh",
				"project_id":    "fixture-project",
			}}
			info := &AntigravityTokenInfo{AccessToken: "fixture-renewed-access"}
			info.applyCodeAssistResult(&loadCodeAssistResult{Subscription: &observation})
			var oauth AntigravityOAuthService
			credentials := MergeCredentials(account.Credentials, oauth.BuildAccountCredentials(info))
			repo := &antigravitySubscriptionRepoSpy{}
			require.NoError(t, persistAccountCredentials(t.Context(), repo, account, credentials))
			require.Equal(t, 1, repo.writes)
			require.Equal(t, account.ID, repo.id)
			require.Equal(t, "Abnormal", repo.stored["plan_type"])
			require.Equal(t, "abnormal", repo.stored["subscription_status"])
			require.NotContains(t, repo.stored, "subscription_error")
			require.Equal(t, "fixture-project", repo.stored["project_id"])
			require.Equal(t, "fixture-manual-refresh", repo.stored["refresh_token"])
			require.Equal(t, "fixture-renewed-access", repo.stored["access_token"])
			reloaded := &Account{ID: repo.id, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: repo.stored}
			require.Equal(t, "https://cloudcode-pa.googleapis.com", resolveAntigravityForwardBaseURL(reloaded))
		})
	}
}
