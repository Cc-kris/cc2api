//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Persistence evidence for V06-AC145 (Antigravity plan preservation and
// abnormal subscription state) against a real PostgreSQL account row.
// Fixtures are synthetic placeholders; no provider or OAuth call is made.
func TestAntigravityAC145PlanAndManualTokenPersistence(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)

	account := mustCreateAccount(t, client, &service.Account{Name: "fixture-ac145-" + t.Name()})
	repo := NewAccountRepository(client, integrationDB, nil).(*accountRepository)

	// Stored state from a prior paid observation with a manual refresh token.
	stored := map[string]any{
		"access_token":  "fixture-old-access",
		"refresh_token": "fixture-manual-refresh",
		"plan_type":     "Pro",
		"project_id":    "fixture-project",
	}
	require.NoError(t, repo.UpdateCredentials(ctx, account.ID, stored))

	// Refresh that returns no new refresh token and no subscription observation.
	var oauth service.AntigravityOAuthService
	refreshed := oauth.BuildAccountCredentials(&service.AntigravityTokenInfo{AccessToken: "fixture-renewed-access"})
	merged := service.MergeCredentials(stored, refreshed)
	require.NoError(t, repo.UpdateCredentials(ctx, account.ID, merged))

	got, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "fixture-renewed-access", got.Credentials["access_token"])
	require.Equal(t, "fixture-manual-refresh", got.Credentials["refresh_token"])
	require.Equal(t, "Pro", got.Credentials["plan_type"])
	require.NotContains(t, got.Credentials, "subscription_status")

	// Paid tier observed as abnormal: plan kept, abnormal persisted, reason absent.
	abnormal := map[string]any{
		"plan_type":           "Pro",
		"subscription_status": "abnormal",
	}
	merged = service.MergeCredentials(got.Credentials, abnormal)
	require.NoError(t, repo.UpdateCredentials(ctx, account.ID, merged))

	got, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "Pro", got.Credentials["plan_type"])
	require.Equal(t, "abnormal", got.Credentials["subscription_status"])
	require.NotContains(t, got.Credentials, "subscription_error")
	require.Equal(t, "fixture-project", got.Credentials["project_id"])
	require.Equal(t, "fixture-manual-refresh", got.Credentials["refresh_token"])

	// A refresh with no observation keeps the prior abnormal state.
	merged = service.MergeCredentials(got.Credentials, oauth.BuildAccountCredentials(&service.AntigravityTokenInfo{AccessToken: "fixture-second-access"}))
	require.NoError(t, repo.UpdateCredentials(ctx, account.ID, merged))
	got, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "abnormal", got.Credentials["subscription_status"])
	require.Equal(t, "Pro", got.Credentials["plan_type"])
}

func TestAntigravityAC145UltraAbnormalAndConfirmedNormalClearPersistence(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)

	account := mustCreateAccount(t, client, &service.Account{Name: "fixture-ac145-ultra-" + t.Name()})
	repo := NewAccountRepository(client, integrationDB, nil).(*accountRepository)

	// Stored state from a prior Ultra observation with a manual refresh token.
	stored := map[string]any{
		"access_token":  "fixture-old-access",
		"refresh_token": "fixture-manual-refresh",
		"plan_type":     "Ultra",
		"project_id":    "fixture-project",
	}
	require.NoError(t, repo.UpdateCredentials(ctx, account.ID, stored))

	var oauth service.AntigravityOAuthService

	// Ultra observed as abnormal. The observation is shaped like the production
	// credential snapshot; the unexported observation path is not reachable here.
	observedAbnormal := map[string]any{
		"access_token":        "fixture-abnormal-access",
		"plan_type":           "Ultra",
		"subscription_status": "abnormal",
	}
	merged := service.MergeCredentials(stored, observedAbnormal)
	require.NoError(t, repo.UpdateCredentials(ctx, account.ID, merged))

	got, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "Ultra", got.Credentials["plan_type"])
	require.Equal(t, "abnormal", got.Credentials["subscription_status"])
	require.NotContains(t, got.Credentials, "subscription_error")
	require.Equal(t, "fixture-project", got.Credentials["project_id"])
	require.Equal(t, "fixture-manual-refresh", got.Credentials["refresh_token"])

	// A refresh with no observation keeps the stored abnormal state.
	noObservation := &service.AntigravityTokenInfo{AccessToken: "fixture-unobserved-access"}
	merged = service.MergeCredentials(got.Credentials, oauth.BuildAccountCredentials(noObservation))
	require.NoError(t, repo.UpdateCredentials(ctx, account.ID, merged))
	got, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "abnormal", got.Credentials["subscription_status"])
	require.Equal(t, "Ultra", got.Credentials["plan_type"])

	// Confirmed normal Ultra observation clears the stored abnormal status.
	// Confirmed normal observation: production writes an empty status, which must
	// replace the stored abnormal value rather than being dropped by the merge.
	observedHealthy := map[string]any{
		"access_token":        "fixture-healthy-access",
		"plan_type":           "Ultra",
		"subscription_status": "",
	}
	merged = service.MergeCredentials(got.Credentials, observedHealthy)
	require.NoError(t, repo.UpdateCredentials(ctx, account.ID, merged))
	got, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "Ultra", got.Credentials["plan_type"])
	require.Equal(t, "", got.Credentials["subscription_status"])
	require.NotContains(t, got.Credentials, "subscription_error")
	require.Equal(t, "fixture-project", got.Credentials["project_id"])
	require.Equal(t, "fixture-manual-refresh", got.Credentials["refresh_token"])
}
