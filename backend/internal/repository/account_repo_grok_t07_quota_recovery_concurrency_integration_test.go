//go:build integration

package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// T07 / AC13 quota recovery concurrency matrix. A successful Grok OAuth
// request offers the exact (rate_limited_at, rate_limit_reset_at) generation it
// loaded. Concurrent writers must collapse to one clear plus one scheduler
// outbox row, stale writers must not resurrect or shorten a newer generation,
// and a late writer that still holds the old generation must not overwrite the
// newer one. Synthetic accounts only; private database, no provider traffic.
func TestGrokRepositoryT07ObservedClearConcurrentGenerationsKeepOneAtomicOutbox(t *testing.T) {
	ctx := context.Background()
	client := integrationEntClient
	repo := newAccountRepositoryWithSQL(client, integrationDB, nil)
	account := mustCreateGrokCatalogAccount(t, client, fmt.Sprintf("t07-clear-race-%d", time.Now().UnixNano()))
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM scheduler_outbox WHERE account_id = $1`, account.ID)
		_ = client.Account.DeleteOneID(account.ID).Exec(cleanupCtx)
	})

	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	firstLimited := base
	firstReset := base.Add(time.Hour)
	staleLimited := base.Add(-time.Second)
	staleReset := firstReset.Add(-time.Second)
	_, err := client.Account.UpdateOneID(account.ID).
		SetRateLimitedAt(firstLimited).
		SetRateLimitResetAt(firstReset).
		Save(ctx)
	require.NoError(t, err)

	const writers = 8
	var (
		start   = make(chan struct{})
		wg      sync.WaitGroup
		mu      sync.Mutex
		applied []int
		errs    []error
	)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			observedLimited, observedReset := firstLimited, firstReset
			if i%2 == 1 {
				observedLimited, observedReset = staleLimited, staleReset
			}
			ok, clearErr := repo.ClearRateLimitIfObserved(context.Background(), account.ID, observedLimited, observedReset)
			mu.Lock()
			defer mu.Unlock()
			if clearErr != nil {
				errs = append(errs, clearErr)
				return
			}
			if ok {
				applied = append(applied, i)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	require.Empty(t, errs)
	require.Len(t, applied, 1, "exactly one writer owns the matching generation")
	require.Zero(t, applied[0]%2, "only a writer that observed the stored generation may clear it")
	require.Equal(t, 1, grokCatalogOutboxCount(t, integrationDB, account.ID),
		"a single clear must enqueue exactly one scheduler outbox event")

	cleared, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Nil(t, cleared.RateLimitedAt)
	require.Nil(t, cleared.RateLimitResetAt)

	// A late writer that still holds the cleared generation must be a no-op and
	// must not add a second outbox event.
	late, err := repo.ClearRateLimitIfObserved(ctx, account.ID, firstLimited, firstReset)
	require.NoError(t, err)
	require.False(t, late)
	require.Equal(t, 1, grokCatalogOutboxCount(t, integrationDB, account.ID))

	// A newer generation written by a concurrent 429 survives a stale writer,
	// and only the exact matching pair clears it later.
	secondLimited := firstReset.Add(time.Minute)
	secondReset := secondLimited.Add(2 * time.Hour)
	_, err = client.Account.UpdateOneID(account.ID).
		SetRateLimitedAt(secondLimited).
		SetRateLimitResetAt(secondReset).
		Save(ctx)
	require.NoError(t, err)

	stale, err := repo.ClearRateLimitIfObserved(ctx, account.ID, firstLimited, firstReset)
	require.NoError(t, err)
	require.False(t, stale)
	require.Equal(t, 1, grokCatalogOutboxCount(t, integrationDB, account.ID),
		"a stale generation must not write an outbox event")
	retained, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.NotNil(t, retained.RateLimitedAt)
	require.NotNil(t, retained.RateLimitResetAt)
	require.True(t, retained.RateLimitedAt.Equal(secondLimited))
	require.True(t, retained.RateLimitResetAt.Equal(secondReset))

	matching, err := repo.ClearRateLimitIfObserved(ctx, account.ID, secondLimited, secondReset)
	require.NoError(t, err)
	require.True(t, matching)
	require.Equal(t, 2, grokCatalogOutboxCount(t, integrationDB, account.ID))
	final, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Nil(t, final.RateLimitedAt)
	require.Nil(t, final.RateLimitResetAt)
}

// T07 / AC19 concurrent refresh with proxy rotation. Two refreshers may load the
// same credentials and proxy, but a proxy change makes the old expectation
// stale. Only one compare-and-set may win per generation, the loser must not
// overwrite the winner, and every applied mutation produces exactly one
// scheduler outbox event atomically with the row change.
func TestGrokRepositoryT07CredentialCASConcurrentProxyChangeKeepsSingleWinner(t *testing.T) {
	ctx := context.Background()
	client := integrationEntClient
	repo := newAccountRepositoryWithSQL(client, integrationDB, nil)
	proxyA := mustCreateProxy(t, client, &service.Proxy{Name: fmt.Sprintf("t07-cas-a-%d", time.Now().UnixNano())})
	proxyB := mustCreateProxy(t, client, &service.Proxy{Name: fmt.Sprintf("t07-cas-b-%d", time.Now().UnixNano())})
	original := map[string]any{"access_token": "t07-access-old", "refresh_token": "t07-refresh-old"}
	account := mustCreateAccount(t, client, &service.Account{
		Name:        fmt.Sprintf("t07-cas-%d", time.Now().UnixNano()),
		Platform:    service.PlatformGrok,
		Type:        service.AccountTypeOAuth,
		Credentials: original,
		ProxyID:     &proxyA.ID,
	})
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM scheduler_outbox WHERE account_id = $1`, account.ID)
		_ = client.Account.DeleteOneID(account.ID).Exec(cleanupCtx)
		_ = client.Proxy.DeleteOneID(proxyA.ID).Exec(cleanupCtx)
		_ = client.Proxy.DeleteOneID(proxyB.ID).Exec(cleanupCtx)
	})

	// A reauthorization rotates the account onto proxy B after both refreshers
	// loaded proxy A. Their later compare-and-set must lose.
	_, err := client.Account.UpdateOneID(account.ID).SetProxyID(proxyB.ID).Save(ctx)
	require.NoError(t, err)

	type outcome struct {
		applied bool
		err     error
		// credentials written by a winning writer, nil for losers.
		rotated map[string]any
	}
	race := func(expectedProxyID *int64, count int) (winners int, outcomes []outcome) {
		var (
			start = make(chan struct{})
			wg    sync.WaitGroup
			mu    sync.Mutex
		)
		outcomes = make([]outcome, count)
		for i := 0; i < count; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				rotated := map[string]any{
					"access_token":  fmt.Sprintf("t07-access-w%d-%d", i, time.Now().UnixNano()),
					"refresh_token": fmt.Sprintf("t07-refresh-w%d-%d", i, time.Now().UnixNano()),
				}
				<-start
				ok, casErr := repo.UpdateGrokOAuthCredentialsIfUnchanged(context.Background(), account.ID, original, expectedProxyID, rotated)
				mu.Lock()
				defer mu.Unlock()
				outcomes[i] = outcome{applied: ok, err: casErr, rotated: rotated}
				if ok {
					winners++
				}
			}(i)
		}
		close(start)
		wg.Wait()
		return winners, outcomes
	}

	staleWinners, staleOutcomes := race(&proxyA.ID, 6)
	require.Zero(t, staleWinners, "writers that observed the old proxy must not apply")
	for _, o := range staleOutcomes {
		require.NoError(t, o.err)
		require.False(t, o.applied)
	}
	require.Zero(t, grokCatalogOutboxCount(t, integrationDB, account.ID))
	untouched, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, service.StatusActive, untouched.Status)
	require.Equal(t, "t07-access-old", untouched.Credentials["access_token"])
	require.NotNil(t, untouched.ProxyID)
	require.Equal(t, proxyB.ID, *untouched.ProxyID)

	winners, outcomes := race(&proxyB.ID, 6)
	require.Equal(t, 1, winners, "exactly one concurrent writer owns the current credentials")
	require.Equal(t, 1, grokCatalogOutboxCount(t, integrationDB, account.ID),
		"a single applied compare-and-set must enqueue exactly one scheduler outbox event")
	var winnerCredentials map[string]any
	for _, o := range outcomes {
		require.NoError(t, o.err)
		if o.applied {
			winnerCredentials = o.rotated
		}
	}
	require.NotNil(t, winnerCredentials)
	stored, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, winnerCredentials["access_token"], stored.Credentials["access_token"],
		"a losing writer must not overwrite the winner's credentials")
	require.Equal(t, winnerCredentials["refresh_token"], stored.Credentials["refresh_token"])

	// A late writer still holding the pre-rotation credentials must be a no-op.
	late, err := repo.UpdateGrokOAuthCredentialsIfUnchanged(ctx, account.ID, original, &proxyB.ID, map[string]any{
		"access_token":  "t07-access-late",
		"refresh_token": "t07-refresh-late",
	})
	require.NoError(t, err)
	require.False(t, late)
	require.Equal(t, 1, grokCatalogOutboxCount(t, integrationDB, account.ID))
	latest, err := client.Account.Get(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, winnerCredentials["access_token"], latest.Credentials["access_token"])
}
