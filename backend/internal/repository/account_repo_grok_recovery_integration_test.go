//go:build integration

package repository

import (
	"context"
	"sort"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGrokRepositoryClearRateLimitIfObserved(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	cache := &schedulerCacheRecorder{}
	repo := newAccountRepositoryWithSQL(client, tx, cache)
	account := mustCreateGrokCatalogAccount(t, client, "generation-test")
	old := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	current := old.Add(time.Second)
	reset := current.Add(time.Hour)
	overload := reset.Add(time.Hour)
	_, err := client.Account.UpdateOneID(account.ID).SetRateLimitedAt(current).SetRateLimitResetAt(reset).SetOverloadUntil(overload).Save(ctx)
	require.NoError(t, err)

	for _, observed := range [][2]time.Time{{old, reset}, {current, reset.Add(time.Second)}} {
		applied, clearErr := repo.ClearRateLimitIfObserved(ctx, account.ID, observed[0], observed[1])
		require.NoError(t, clearErr)
		require.False(t, applied)
		stored, err := client.Account.Get(ctx, account.ID)
		require.NoError(t, err)
		require.NotNil(t, stored.RateLimitedAt)
		require.NotNil(t, stored.RateLimitResetAt)
		require.NotNil(t, stored.OverloadUntil)
		require.True(t, stored.RateLimitedAt.Equal(current), "stale observation must preserve the stored generation")
		require.True(t, stored.RateLimitResetAt.Equal(reset), "stale observation must preserve the stored reset time")
		require.True(t, stored.OverloadUntil.Equal(overload))
		require.Equal(t, 0, grokCatalogOutboxCount(t, tx, account.ID))
	}
	require.Len(t, cache.setAccounts, 2)
	require.True(t, cache.setAccounts[1].RateLimitedAt.Equal(current))

	applied, err := repo.ClearRateLimitIfObserved(ctx, account.ID, current, reset)
	require.NoError(t, err)
	require.True(t, applied)
	require.Equal(t, 1, grokCatalogOutboxCount(t, tx, account.ID))
	require.Len(t, cache.setAccounts, 3)
	cached := cache.setAccounts[2]
	require.Nil(t, cached.RateLimitedAt)
	require.Nil(t, cached.RateLimitResetAt)
	require.True(t, cached.OverloadUntil.Equal(overload))

	_, err = client.Account.UpdateOneID(account.ID).SetType(service.AccountTypeAPIKey).SetRateLimitedAt(current).SetRateLimitResetAt(reset).Save(ctx)
	require.NoError(t, err)
	applied, err = repo.ClearRateLimitIfObserved(ctx, account.ID, current, reset)
	require.NoError(t, err)
	require.False(t, applied)
	require.Equal(t, 1, grokCatalogOutboxCount(t, tx, account.ID))
}

func TestGrokRepositoryReconcileBlockRequiresObservedProxy(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newAccountRepositoryWithSQL(client, tx, nil)
	credentials := map[string]any{"access_token": "fixture-access"}
	account := mustCreateAccount(t, client, &service.Account{Name: "reconcile-proxy", Platform: service.PlatformGrok, Credentials: credentials})
	proxy := mustCreateProxy(t, client, &service.Proxy{Name: "new-reconcile-proxy"})
	_, err := client.Account.UpdateOneID(account.ID).SetProxyID(proxy.ID).Save(ctx)
	require.NoError(t, err)
	applied, err := repo.SetGrokOAuthErrorIfCredentialsUnchanged(ctx, account.ID, credentials, nil, "missing refresh token")
	require.NoError(t, err)
	require.False(t, applied)
	require.Zero(t, grokCatalogOutboxCount(t, tx, account.ID))

	applied, err = repo.SetGrokOAuthErrorIfCredentialsUnchanged(ctx, account.ID, credentials, &proxy.ID, "missing refresh token")
	require.NoError(t, err)
	require.True(t, applied)
	require.Equal(t, 1, grokCatalogOutboxCount(t, tx, account.ID))
}

func TestGrokRepositoryMediaEligibilityOverridePatchesOnlyItsKey(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newAccountRepositoryWithSQL(client, tx, nil)
	account := mustCreateGrokCatalogAccount(t, client, "eligibility-override")
	_, err := client.Account.UpdateOneID(account.ID).SetExtra(map[string]any{"unchanged": true}).Save(ctx)
	require.NoError(t, err)
	for _, enabled := range []bool{true, false} {
		applied, err := repo.UpdateGrokMediaEligibilityOverride(ctx, account.ID, &enabled)
		require.NoError(t, err)
		require.True(t, applied)
		row, err := client.Account.Get(ctx, account.ID)
		require.NoError(t, err)
		require.Equal(t, map[string]any{"unchanged": true, service.GrokMediaEligibleExtraKey: enabled}, row.Extra)
	}
	applied, err := repo.UpdateGrokMediaEligibilityOverride(ctx, account.ID, nil)
	require.NoError(t, err)
	require.True(t, applied)
	row, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"unchanged": true}, row.Extra)
	require.Equal(t, 3, grokCatalogOutboxCount(t, tx, account.ID))
	_, err = client.Account.UpdateOneID(account.ID).SetType(service.AccountTypeAPIKey).Save(ctx)
	require.NoError(t, err)
	enabled := true
	applied, err = repo.UpdateGrokMediaEligibilityOverride(ctx, account.ID, &enabled)
	require.NoError(t, err)
	require.False(t, applied)
	require.Equal(t, 3, grokCatalogOutboxCount(t, tx, account.ID))
}

func TestGrokRepositoryCredentialCASRequiresCurrentProxyAndCredentials(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	cache := &schedulerCacheRecorder{}
	repo := newAccountRepositoryWithSQL(client, tx, cache)
	proxy := mustCreateProxy(t, client, &service.Proxy{Name: "cas-proxy"})
	credentials := map[string]any{"access_token": "fixture-old", "refresh_token": "fixture-refresh"}
	rotated := map[string]any{"access_token": "fixture-next", "refresh_token": "fixture-rotated"}
	account := mustCreateAccount(t, client, &service.Account{Name: "cas-account", Platform: service.PlatformGrok, Credentials: credentials})
	_, err := client.Account.UpdateOneID(account.ID).SetProxyID(proxy.ID).Save(ctx)
	require.NoError(t, err)

	applied, err := repo.UpdateGrokOAuthCredentialsIfUnchanged(ctx, account.ID, credentials, nil, rotated)
	require.NoError(t, err)
	require.False(t, applied)
	applied, err = repo.SetGrokOAuthRefreshErrorIfCredentialsUnchanged(ctx, account.ID, credentials, nil, "proxy has changed")
	require.NoError(t, err)
	require.False(t, applied)
	applied, err = repo.SetGrokOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx, account.ID, credentials, nil, time.Now().Add(time.Hour), "proxy has changed")
	require.NoError(t, err)
	require.False(t, applied)
	require.Zero(t, grokCatalogOutboxCount(t, tx, account.ID))
	require.Empty(t, cache.setAccounts)

	applied, err = repo.UpdateGrokOAuthCredentialsIfUnchanged(ctx, account.ID, credentials, &proxy.ID, rotated)
	require.NoError(t, err)
	require.True(t, applied)
	applied, err = repo.SetGrokOAuthRefreshErrorIfCredentialsUnchanged(ctx, account.ID, credentials, &proxy.ID, "credentials have changed")
	require.NoError(t, err)
	require.False(t, applied)
	applied, err = repo.SetGrokOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx, account.ID, credentials, &proxy.ID, time.Now().Add(time.Hour), "credentials have changed")
	require.NoError(t, err)
	require.False(t, applied)
	require.Equal(t, 1, grokCatalogOutboxCount(t, tx, account.ID))
	require.Len(t, cache.setAccounts, 1)
	require.Equal(t, rotated, cache.setAccounts[0].Credentials)
	require.Equal(t, service.StatusActive, cache.setAccounts[0].Status)
}

func TestGrokRepositoryRefreshCursorExactBoundaryAndFilters(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newAccountRepositoryWithSQL(client, tx, nil)
	seed := func(name, refresh string) *service.Account {
		return mustCreateAccount(t, client, &service.Account{Name: name, Platform: service.PlatformGrok, Credentials: map[string]any{"refresh_token": refresh}})
	}
	first := seed("paused-active", "fixture-paused")
	_, err := client.Account.UpdateOneID(first.ID).SetSchedulable(false).Save(ctx)
	require.NoError(t, err)
	seed("blank-refresh-token", "  ")
	cooldown := seed("retry-cooldown", "fixture-cooldown")
	_, err = client.Account.UpdateOneID(cooldown.ID).SetTempUnschedulableUntil(time.Now().Add(time.Hour)).SetTempUnschedulableReason("token refresh retry exhausted: test").Save(ctx)
	require.NoError(t, err)
	last := seed("eligible-last", "fixture-last")

	options := service.OAuthRefreshPageOptions{Platforms: []string{service.PlatformGrok}, AfterID: first.ID - 1, Limit: 1, ActiveOnly: true, RequireRefreshToken: true, ExcludeRetryCooldown: true}
	page, err := repo.ListOAuthRefreshCandidatePage(ctx, options)
	require.NoError(t, err)
	require.True(t, page.HasMore)
	require.Equal(t, first.ID, page.NextAfterID)
	require.Len(t, page.Accounts, 1)
	require.Equal(t, first.ID, page.Accounts[0].ID)
	options.AfterID = page.NextAfterID
	page, err = repo.ListOAuthRefreshCandidatePage(ctx, options)
	require.NoError(t, err)
	require.False(t, page.HasMore)
	require.Len(t, page.Accounts, 1)
	require.Equal(t, last.ID, page.Accounts[0].ID)
}

func TestGrokRepositoryRefreshCursorWalksPagesAtLimitBoundaries(t *testing.T) {
	ctx := context.Background()
	client, sqlDB := isolatedSuiteDB(t)
	repo := newAccountRepositoryWithSQL(client, sqlDB, nil)

	seed := func(name string, mutate func(*service.Account)) *service.Account {
		account := &service.Account{
			Name:        name,
			Platform:    service.PlatformGrok,
			Type:        service.AccountTypeOAuth,
			Credentials: map[string]any{"refresh_token": "fixture-" + name},
		}
		if mutate != nil {
			mutate(account)
		}
		return mustCreateAccount(t, client, account)
	}

	eligible := make([]int64, 0, 7)
	eligible = append(eligible, seed("walk-1", func(a *service.Account) {
		delete(a.Credentials, "refresh_token")
	}).ID)
	excludedAPIKey := seed("walk-api-key", func(a *service.Account) {
		a.Type = service.AccountTypeAPIKey
	})
	eligible = append(eligible, seed("walk-2", func(a *service.Account) {
		a.Credentials["refresh_token"] = "   "
	}).ID)
	excludedInactive := seed("walk-inactive", func(a *service.Account) {
		a.Status = service.StatusError
		a.Schedulable = false
	})
	for name := range map[string]struct{}{"walk-3": {}, "walk-4": {}, "walk-5": {}, "walk-6": {}, "walk-7": {}} {
		eligible = append(eligible, seed(name, nil).ID)
	}
	// ID order drives the cursor, not creation order.
	sort.Slice(eligible, func(i, j int) bool { return eligible[i] < eligible[j] })

	options := service.OAuthRefreshPageOptions{
		Platforms:           []string{service.PlatformGrok},
		AfterID:             eligible[0] - 1,
		Limit:               2,
		ActiveOnly:          true,
		IncludeSetupToken:   false,
		RequireRefreshToken: false,
	}

	var walked []int64
	expectedPageSizes := []int{2, 2, 2, 1}
	for pageIndex, expectedSize := range expectedPageSizes {
		page, err := repo.ListOAuthRefreshCandidatePage(ctx, options)
		require.NoError(t, err)
		require.Len(t, page.Accounts, expectedSize)
		require.Equal(t, pageIndex < len(expectedPageSizes)-1, page.HasMore)
		for index, account := range page.Accounts {
			require.Equal(t, service.PlatformGrok, account.Platform)
			require.Equal(t, service.AccountTypeOAuth, account.Type)
			require.Equal(t, service.StatusActive, account.Status)
			for _, excluded := range []int64{excludedAPIKey.ID, excludedInactive.ID} {
				require.NotEqual(t, excluded, account.ID, "pagination must skip rows outside the cursor filters")
			}
			if index > 0 {
				require.Greater(t, account.ID, page.Accounts[index-1].ID, "cursor pages must be strictly increasing")
			}
			walked = append(walked, account.ID)
		}
		require.Equal(t, page.Accounts[len(page.Accounts)-1].ID, page.NextAfterID)
		options.AfterID = page.NextAfterID
	}
	require.Equal(t, eligible, walked, "multi-page walk must visit every eligible row exactly once")

	// Exact boundary: after_id is exclusive, so resuming at an eligible ID skips it.
	boundary := options
	boundary.AfterID = eligible[0]
	boundary.Limit = 1
	page, err := repo.ListOAuthRefreshCandidatePage(ctx, boundary)
	require.NoError(t, err)
	require.Len(t, page.Accounts, 1)
	require.Equal(t, eligible[1], page.Accounts[0].ID)

	for _, limit := range []int{0, -1, 1001} {
		_, err := repo.ListOAuthRefreshCandidatePage(ctx, service.OAuthRefreshPageOptions{
			Platforms: []string{service.PlatformGrok},
			Limit:     limit,
		})
		require.Error(t, err, "repository page limit %d must be rejected", limit)
	}
	_, err = repo.ListOAuthRefreshCandidatePage(ctx, service.OAuthRefreshPageOptions{Platforms: []string{service.PlatformGrok}, Limit: 1, AfterID: -1})
	require.Error(t, err, "negative cursor must be rejected before SQL")
	_, err = repo.ListOAuthRefreshCandidatePage(ctx, service.OAuthRefreshPageOptions{Platforms: []string{service.PlatformGrok}, Limit: 1000})
	require.NoError(t, err, "repository upper bound 1000 is allowed; reconciliation caps at 500 above it")
}

func TestGrokRepositoryObservedClearAndOutboxRollBackTogether(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newAccountRepositoryWithSQL(integrationEntClient, integrationDB, &schedulerCacheRecorder{})
	account := mustCreateGrokCatalogAccount(t, client, "clear-outbox-rollback")
	limited := time.Now().UTC().Truncate(time.Second)
	reset := limited.Add(time.Hour)
	_, err := client.Account.UpdateOneID(account.ID).SetRateLimitedAt(limited).SetRateLimitResetAt(reset).Save(ctx)
	require.NoError(t, err)

	// A rejected outbox insertion must not leave a cleared account behind.
	_, err = tx.ExecContext(ctx, `ALTER TABLE scheduler_outbox ADD CONSTRAINT test_reject_outbox CHECK (false) NOT VALID`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `SAVEPOINT before_clear`)
	require.NoError(t, err)
	applied, err := repo.ClearRateLimitIfObserved(dbent.NewTxContext(ctx, tx), account.ID, limited, reset)
	require.Error(t, err)
	require.False(t, applied)
	_, err = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT before_clear`)
	require.NoError(t, err)
	stored, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, stored.RateLimitedAt.Equal(limited))
	require.True(t, stored.RateLimitResetAt.Equal(reset))
	require.Zero(t, grokCatalogOutboxCount(t, tx, account.ID))
}
