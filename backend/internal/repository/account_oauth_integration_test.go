//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func createOAuthIntegrationAccount(t *testing.T, client *dbent.Client, name, platform, accountType string, credentials, extra map[string]any) *dbent.Account {
	t.Helper()
	account, err := client.Account.Create().
		SetName(name).
		SetPlatform(platform).
		SetType(accountType).
		SetCredentials(credentials).
		SetExtra(extra).
		SetStatus(service.StatusActive).
		SetSchedulable(true).
		Save(context.Background())
	require.NoError(t, err)
	return account
}

func TestSaveOAuthCredentialsMergesAndPreservesDurablePause(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	account, err := client.Account.Create().
		SetName("oauth-reauthorize-preserve-pause").
		SetPlatform(service.PlatformOpenAI).
		SetType(service.AccountTypeOAuth).
		SetCredentials(map[string]any{"access_token": "old-access", "refresh_token": "refresh", "client_id": "client"}).
		SetExtra(map[string]any{"privacy_mode": "disabled", "custom": "preserved"}).
		SetStatus(service.StatusError).
		SetErrorMessage("old auth failure").
		SetSchedulable(false).
		SetTempUnschedulableUntil(time.Now().Add(time.Hour)).
		SetTempUnschedulableReason("token refresh retry exhausted: previous failure").
		Save(ctx)
	require.NoError(t, err)

	repo := newAccountRepositoryWithSQL(client, db, nil)
	invalidations := 0
	existing := &service.Account{ID: account.ID, Credentials: account.Credentials}
	err = repo.SaveOAuthCredentials(ctx, existing,
		map[string]any{"access_token": "new-access"},
		map[string]any{"plan_type": "pro"},
		func() error { invalidations++; return nil },
	)
	require.NoError(t, err)
	require.Equal(t, 1, invalidations)

	stored, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "new-access", stored.Credentials["access_token"])
	require.Equal(t, "refresh", stored.Credentials["refresh_token"])
	require.Equal(t, "client", stored.Credentials["client_id"])
	require.Equal(t, "pro", stored.Extra["plan_type"])
	require.Equal(t, "disabled", stored.Extra["privacy_mode"])
	require.Equal(t, "preserved", stored.Extra["custom"])
	require.Equal(t, service.StatusActive, stored.Status)
	require.Empty(t, stored.ErrorMessage)
	require.False(t, stored.Schedulable, "OAuth recovery must not change the durable pause")
	require.Nil(t, stored.TempUnschedulableUntil)
	require.Nil(t, stored.TempUnschedulableReason)

	var outboxCount int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1 AND event_type=$2`, account.ID, service.SchedulerOutboxEventAccountChanged).Scan(&outboxCount))
	require.Equal(t, 1, outboxCount)
}

func TestSaveOAuthCredentialsRejectsStaleSnapshot(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	account := createOAuthIntegrationAccount(t, client, "oauth-stale-snapshot", service.PlatformOpenAI, service.AccountTypeOAuth,
		map[string]any{"access_token": "old-access", "refresh_token": "old-refresh"}, map[string]any{"keep": true})
	_, err := client.Account.UpdateOneID(account.ID).SetCredentials(map[string]any{
		"access_token": "concurrent-access", "refresh_token": "concurrent-refresh",
	}).Save(ctx)
	require.NoError(t, err)

	repo := newAccountRepositoryWithSQL(client, db, nil)
	invalidations := 0
	err = repo.SaveOAuthCredentials(ctx, &service.Account{ID: account.ID, Credentials: account.Credentials},
		map[string]any{"access_token": "stale-result"}, nil,
		func() error { invalidations++; return nil },
	)
	require.ErrorIs(t, err, service.ErrOAuthCredentialsChanged)
	require.Zero(t, invalidations)

	stored, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "concurrent-access", stored.Credentials["access_token"])
	var outboxCount int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1`, account.ID).Scan(&outboxCount))
	require.Zero(t, outboxCount)
}

func TestSaveOAuthCredentialsJoinsAmbientTransaction(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	account := createOAuthIntegrationAccount(t, client, "oauth-ambient-transaction", service.PlatformOpenAI, service.AccountTypeOAuth,
		map[string]any{"access_token": "old-access", "refresh_token": "old-refresh"}, map[string]any{})

	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	txCtx := dbent.NewTxContext(ctx, tx)
	repo := newAccountRepositoryWithSQL(client, db, nil)
	invalidations := 0
	err = repo.SaveOAuthCredentials(txCtx, &service.Account{ID: account.ID, Credentials: account.Credentials},
		map[string]any{"access_token": "new-access"}, nil,
		func() error { invalidations++; return nil },
	)
	require.NoError(t, err)
	require.Equal(t, 1, invalidations)

	storedInTx, err := tx.Client().Account.Get(txCtx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "new-access", storedInTx.Credentials["access_token"])
	var outboxInTx int
	rows, err := tx.Client().QueryContext(txCtx, `SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1`, account.ID)
	require.NoError(t, err)
	require.True(t, rows.Next())
	require.NoError(t, rows.Scan(&outboxInTx))
	require.NoError(t, rows.Close())
	require.Equal(t, 1, outboxInTx)

	require.NoError(t, tx.Rollback())
	storedAfterRollback, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "old-access", storedAfterRollback.Credentials["access_token"])
	var outboxAfterRollback int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1`, account.ID).Scan(&outboxAfterRollback))
	require.Zero(t, outboxAfterRollback)
}

func TestSaveOAuthCredentialsRollsBackWhenOutboxInsertFails(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	account, err := client.Account.Create().
		SetName("oauth-outbox-rollback").
		SetPlatform(service.PlatformOpenAI).
		SetType(service.AccountTypeOAuth).
		SetCredentials(map[string]any{"access_token": "old-access", "refresh_token": "old-refresh"}).
		SetExtra(map[string]any{"privacy_mode": "disabled"}).
		SetStatus(service.StatusError).
		SetErrorMessage("old auth failure").
		SetSchedulable(false).
		SetTempUnschedulableUntil(time.Now().Add(time.Hour)).
		SetTempUnschedulableReason("retry cooldown").
		Save(ctx)
	require.NoError(t, err)

	functionName := "oauth_save_outbox_failure_fn"
	triggerName := "oauth_save_outbox_failure_trigger"
	_, err = db.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger AS $$
		BEGIN
			IF NEW.account_id = %d THEN
				RAISE EXCEPTION 'forced scheduler outbox failure';
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql`, functionName, account.ID))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION %s()`, triggerName, functionName))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON scheduler_outbox`, triggerName))
		_, _ = db.ExecContext(context.Background(), fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, functionName))
	})

	repo := newAccountRepositoryWithSQL(client, db, nil)
	invalidations := 0
	err = repo.SaveOAuthCredentials(ctx, &service.Account{ID: account.ID, Credentials: account.Credentials},
		map[string]any{"access_token": "new-access"}, map[string]any{"plan_type": "pro"},
		func() error { invalidations++; return nil },
	)
	require.Error(t, err)
	require.Equal(t, 1, invalidations)

	stored, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "old-access", stored.Credentials["access_token"])
	require.NotContains(t, stored.Extra, "plan_type")
	require.Equal(t, service.StatusError, stored.Status)
	require.NotNil(t, stored.ErrorMessage)
	require.Equal(t, "old auth failure", *stored.ErrorMessage)
	require.False(t, stored.Schedulable)
	require.NotNil(t, stored.TempUnschedulableUntil)
	require.NotNil(t, stored.TempUnschedulableReason)
}

func TestSetTempUnschedulableDoesNotEnqueueWhenUpdateAffectsNoRows(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	account := createOAuthIntegrationAccount(t, client, "oauth-cooldown-outbox-noop", service.PlatformOpenAI, service.AccountTypeOAuth,
		map[string]any{"refresh_token": "refresh"}, map[string]any{})
	repo := newAccountRepositoryWithSQL(client, db, nil)
	later := time.Now().Add(2 * time.Hour)
	sooner := time.Now().Add(time.Hour)
	require.NoError(t, repo.SetTempUnschedulable(ctx, account.ID, later, "first cooldown"))
	var before int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1`, account.ID).Scan(&before))
	require.Equal(t, 1, before)

	require.NoError(t, repo.SetTempUnschedulable(ctx, account.ID, sooner, "stale shorter cooldown"))
	var after int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1`, account.ID).Scan(&after))
	require.Equal(t, before, after)
}

func TestListOAuthRefreshCandidatePageIncludesNullCooldownAndFiltersExhaustedRetry(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	makeCandidate := func(name, typ string, cooldown *time.Time, reason *string) *dbent.Account {
		t.Helper()
		builder := client.Account.Create().
			SetName(name).
			SetPlatform(service.PlatformAnthropic).
			SetType(typ).
			SetCredentials(map[string]any{"refresh_token": "refresh"}).
			SetExtra(map[string]any{}).
			SetStatus(service.StatusActive).
			SetSchedulable(false)
		if cooldown != nil {
			builder.SetTempUnschedulableUntil(*cooldown)
		}
		if reason != nil {
			builder.SetTempUnschedulableReason(*reason)
		}
		account, err := builder.Save(ctx)
		require.NoError(t, err)
		return account
	}
	future := time.Now().Add(time.Hour)
	retryReason := "token refresh retry exhausted: provider refused"
	otherReason := "temporary provider warning"
	nullCooldown := makeCandidate("refresh-null-cooldown", service.AccountTypeOAuth, nil, nil)
	exhausted := makeCandidate("refresh-exhausted-cooldown", service.AccountTypeOAuth, &future, &retryReason)
	otherCooldown := makeCandidate("refresh-other-cooldown", service.AccountTypeOAuth, &future, &otherReason)
	setupToken := makeCandidate("refresh-setup-token", service.AccountTypeSetupToken, nil, nil)

	repo := newAccountRepositoryWithSQL(client, db, nil)
	page, err := repo.ListOAuthRefreshCandidatePage(ctx, service.OAuthRefreshPageOptions{
		Platforms:            []string{service.PlatformAnthropic},
		ActiveOnly:           true,
		IncludeSetupToken:    true,
		RequireRefreshToken:  true,
		ExcludeRetryCooldown: true,
		Limit:                10,
	})
	require.NoError(t, err)
	ids := make(map[int64]bool, len(page.Accounts))
	for _, candidate := range page.Accounts {
		ids[candidate.ID] = true
	}
	require.True(t, ids[nullCooldown.ID], "NULL cooldown must remain eligible under IS NOT TRUE")
	require.True(t, ids[otherCooldown.ID], "unrelated temporary cooldown must not be filtered")
	require.True(t, ids[setupToken.ID], "setup-token account with refresh token must be eligible")
	require.False(t, ids[exhausted.ID], "active exhausted retry cooldown must be filtered")
}
