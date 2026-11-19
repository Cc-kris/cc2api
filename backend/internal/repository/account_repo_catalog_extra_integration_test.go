//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestGrokCatalogManagedExtraSurvivesStaleAccountEdits(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	repo := newAccountRepositoryWithSQL(client, integrationDB, nil)
	account := &service.Account{
		Name: "grok-t28-catalog-managed", Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"access_token": "fixture-token"},
		Extra:       map[string]any{service.GrokObservedModelsExtraKey: "injected", service.UpstreamModelMetadataExtraKey: "injected"},
	}
	require.NoError(t, repo.Create(ctx, account))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(ctx, `DELETE FROM scheduler_outbox WHERE account_id=$1`, account.ID)
		_, _ = integrationDB.ExecContext(ctx, `UPDATE accounts SET current_finance_profile_id=NULL,upstream_cost_multiplier_change_id=NULL WHERE id=$1`, account.ID)
		_, _ = integrationDB.ExecContext(ctx, `DELETE FROM account_finance_profiles WHERE account_id=$1`, account.ID)
		_, _ = integrationDB.ExecContext(ctx, `DELETE FROM account_upstream_multiplier_changes WHERE account_id=$1`, account.ID)
		_, _ = integrationDB.ExecContext(ctx, `DELETE FROM accounts WHERE id=$1`, account.ID)
	})
	stale, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.NotContains(t, stale.Extra, service.GrokObservedModelsExtraKey)
	require.NotContains(t, stale.Extra, service.UpstreamModelMetadataExtraKey)

	scope, err := service.NewGrokCatalogScope(account.ID, account.Type, "https://cli-chat-proxy.grok.com/v1/models")
	require.NoError(t, err)
	persist := func(started, model string) *service.GrokObservedModelsSnapshot {
		t.Helper()
		snap, err := service.PersistGrokCatalogObservation(ctx, repo, account.ID, service.GrokCatalogObservation{
			Models: []string{model}, Attempt: service.GrokCatalogAttempt{Scope: scope, Status: "success", StartedAt: started, FinishedAt: started},
		})
		require.NoError(t, err)
		return snap
	}
	latest := persist("2026-10-25T04:00:00Z", "Case-Sensitive")
	// A previously observed capability record is independent of the Grok
	// snapshot. Seed it directly, as a generic repo write is not authoritative.
	_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET extra = extra || '{"upstream_model_metadata":{"fixture":"preserved"}}'::jsonb WHERE id=$1`, account.ID)
	require.NoError(t, err)
	assertManaged := func() {
		t.Helper()
		got, err := repo.GetByID(ctx, account.ID)
		require.NoError(t, err)
		obs, err := json.Marshal(got.Extra[service.GrokObservedModelsExtraKey])
		require.NoError(t, err)
		want, err := json.Marshal(latest)
		require.NoError(t, err)
		require.JSONEq(t, string(want), string(obs))
		require.Equal(t, map[string]any{"fixture": "preserved"}, got.Extra[service.UpstreamModelMetadataExtraKey])
	}

	stale.Extra = map[string]any{"editable": "from-form"} // Omitted protected keys.
	stale.Credentials["base_url"] = "https://different.example.invalid/v1"
	require.NoError(t, repo.Update(ctx, stale))
	assertManaged()
	require.Equal(t, "from-form", stale.Extra["editable"])

	forged := map[string]any{service.GrokObservedModelsExtraKey: map[string]any{"models": []string{"forged"}}, service.UpstreamModelMetadataExtraKey: nil, "editable": "from-patch"}
	require.NoError(t, repo.UpdateExtra(ctx, account.ID, forged))
	assertManaged()
	changed, err := repo.BulkUpdate(ctx, []int64{account.ID}, service.AccountBulkUpdate{Extra: forged})
	require.NoError(t, err)
	require.EqualValues(t, 1, changed)
	assertManaged()

	stale.Extra = forged
	multiplier := decimal.RequireFromString("0.22")
	require.NoError(t, repo.UpdateAccountWithUpstreamMultiplierAudit(ctx, stale, nil, multiplier, time.Now(), nil, "catalog finance fixture"))
	assertManaged()
	require.Contains(t, forged, service.GrokObservedModelsExtraKey, "repo does not modify caller map")

	// Delayed older syncs cannot displace the latest observation, including
	// after ordinary writes and changes to the configured source.
	require.Equal(t, latest, persist("2026-10-25T03:00:00Z", "older"))
	assertManaged()
}
