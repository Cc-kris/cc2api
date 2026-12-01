//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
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

func TestGrokCatalogManagedExtraOrdinaryUpdateSourceCases(t *testing.T) {
	const modelsKey = service.GrokObservedModelsExtraKey
	const metadataKey = service.UpstreamModelMetadataExtraKey
	const oldURL = "https://old.example.invalid/v1"
	const newURL = "https://new.example.invalid/v1"
	fresh := map[string]any{"models": []any{"fresh-model"}, "fetched_at": "2026-10-25T12:00:00Z"}
	failed := map[string]any{
		"models": []any{"fresh-model"}, "fetched_at": "2026-10-25T12:00:00Z",
		"last_attempt": map[string]any{
			"status": "failed", "error_code": "transport",
			"started_at": "2026-10-25T13:00:00Z", "finished_at": "2026-10-25T13:00:01Z",
		},
	}
	metadata := map[string]any{"models": map[string]any{"fresh-model": map[string]any{"id": "fresh-model"}}}
	older := map[string]any{
		modelsKey:   map[string]any{"models": []any{"old-model"}, "fetched_at": "2026-10-24T12:00:00Z"},
		metadataKey: map[string]any{"models": map[string]any{"old-model": map[string]any{"id": "old-model"}}},
	}
	cases := []struct {
		name       string
		kind       string
		stored     map[string]any
		incoming   map[string]any
		updatedURL string
	}{
		{name: "oauth stale form", kind: service.AccountTypeOAuth, stored: fresh, incoming: older},
		{name: "api key omits both keys", kind: service.AccountTypeAPIKey, stored: fresh},
		{name: "form cannot create unobserved keys", kind: service.AccountTypeOAuth, incoming: older},
		{name: "api key retains failed attempt", kind: service.AccountTypeAPIKey, stored: failed, incoming: older},
		{name: "changed source retains observation", kind: service.AccountTypeOAuth, stored: fresh, incoming: map[string]any{modelsKey: nil}, updatedURL: newURL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx := testEntTx(t)
			repo := newAccountRepositoryWithSQL(tx.Client(), tx, nil)
			credentials := map[string]any{"base_url": oldURL}
			if tc.kind == service.AccountTypeAPIKey {
				credentials["api_key"] = "synthetic-key"
			} else {
				credentials["access_token"] = "synthetic-token"
			}
			storedExtra := map[string]any{"unrelated": "keep"}
			if tc.stored != nil {
				storedExtra[modelsKey], storedExtra[metadataKey] = tc.stored, metadata
			}
			account := mustCreateAccount(t, tx.Client(), &service.Account{
				Name: "grok-source-case", Platform: service.PlatformGrok, Type: tc.kind,
				Credentials: credentials, Extra: storedExtra,
			})
			account.Name = "renamed"
			account.Extra = map[string]any{"unrelated": "keep", "note": "from-form"}
			for key, value := range tc.incoming {
				account.Extra[key] = value
			}
			wantURL := oldURL
			if tc.updatedURL != "" {
				wantURL = tc.updatedURL
				account.Credentials["base_url"] = tc.updatedURL
			}
			require.NoError(t, repo.Update(ctx, account))
			actual, err := repo.GetByID(ctx, account.ID)
			require.NoError(t, err)
			require.Equal(t, "renamed", actual.Name)
			require.Equal(t, "from-form", actual.Extra["note"])
			require.Equal(t, "keep", actual.Extra["unrelated"])
			require.Equal(t, wantURL, actual.GetCredential("base_url"))
			if tc.stored == nil {
				require.NotContains(t, actual.Extra, modelsKey)
				require.NotContains(t, actual.Extra, metadataKey)
				return
			}
			require.Equal(t, tc.stored, actual.Extra[modelsKey])
			require.Equal(t, metadata, actual.Extra[metadataKey])
		})
	}
}

func TestGrokCatalogConcurrentAccountEditKeepsCommittedProbeData(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := testEntClient(t)
	repo := newAccountRepositoryWithSQL(client, integrationDB, nil)
	account := mustCreateGrokCatalogAccount(t, client, "grok-catalog-concurrent-edit")
	t.Cleanup(func() {
		cleanup := context.Background()
		_, err := integrationDB.ExecContext(cleanup, `DELETE FROM scheduler_outbox WHERE account_id = $1`, account.ID)
		require.NoError(t, err)
		require.NoError(t, client.Account.DeleteOneID(account.ID).Exec(cleanup))
	})

	stale, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	stale.Credentials["base_url"] = "https://fixture-new.example.invalid/v1"
	stale.Extra["note"] = "from-form"
	stale.Extra[service.GrokObservedModelsExtraKey] = map[string]any{"models": []string{"old-model"}}
	stale.Extra[service.UpstreamModelMetadataExtraKey] = nil

	const freshModels = `{"models":["fresh-model"],"fetched_at":"2026-10-25T12:00:00Z","last_attempt":{"status":"failed","error_code":"transport"}}`
	const freshMetadata = `{"models":{"fresh-model":{"id":"fresh-model"}}}`
	probe, err := client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = probe.Rollback() }()
	probeClient := probe.Client()
	probeCtx := dbent.NewTxContext(ctx, probe)
	idRows, err := probeClient.QueryContext(ctx, `SELECT pg_backend_pid()`)
	require.NoError(t, err)
	defer func() { _ = idRows.Close() }()
	var probePID int
	require.True(t, idRows.Next())
	require.NoError(t, idRows.Scan(&probePID))
	require.NoError(t, idRows.Close())
	applied, err := repo.CompareAndSwapGrokObservedModels(probeCtx, account.ID, nil, json.RawMessage(freshModels))
	require.NoError(t, err)
	require.True(t, applied)
	_, err = probeClient.ExecContext(ctx, `UPDATE accounts SET extra = jsonb_set(extra, '{upstream_model_metadata}', $2::jsonb) WHERE id = $1`, account.ID, freshMetadata)
	require.NoError(t, err)
	observedAt := time.Now().UTC()
	applied, err = repo.RecordGrokQuotaProbeObservation(probeCtx, account.ID, service.GrokQuotaProbeObservation{
		StartedAt: observedAt,
		Billing: &xai.BillingSummary{StatusCode: http.StatusOK, WeeklyStatusCode: http.StatusOK,
			Source: "billing_probe", UpdatedAt: observedAt.Format(time.RFC3339Nano)},
	})
	require.NoError(t, err)
	require.True(t, applied)

	editDone := make(chan error, 1)
	go func() { editDone <- repo.Update(ctx, stale) }()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var waiting bool
		err := integrationDB.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))
		)`, probePID).Scan(&waiting)
		require.NoError(c, err)
		require.True(c, waiting)
	}, 4*time.Second, 20*time.Millisecond)
	require.NoError(t, probe.Commit())
	select {
	case err := <-editDone:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	committed, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "from-form", committed.Extra["note"])
	require.Equal(t, "keep", committed.Extra["unrelated"])
	require.Equal(t, "https://fixture-new.example.invalid/v1", committed.GetCredential("base_url"))
	require.Contains(t, committed.Extra, service.GrokBillingSnapshotExtraKey)
	for key, expected := range map[string]string{service.GrokObservedModelsExtraKey: freshModels, service.UpstreamModelMetadataExtraKey: freshMetadata} {
		actual, err := json.Marshal(committed.Extra[key])
		require.NoError(t, err)
		require.JSONEq(t, expected, string(actual), key)
	}
}
