//go:build unit

package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A generic 403 from the background /models request is not an entitlement
// signal. It must leave the prior success snapshot intact, record a failed
// attempt, start the scoped cooldown, and leave billing and the account alone.
func TestGrokCatalogBackgroundGeneric403KeepsSuccessAndCoolsDown(t *testing.T) {
	const accountID int64 = 726
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, accountID)
	fetchedAt := time.Now().Add(-7 * time.Hour).UTC().Format(time.RFC3339)
	repo.mu.Lock()
	repo.account.Extra = map[string]any{
		grokObservedModelsExtraKey: map[string]any{"models": []any{"grok-4.6"}, "fetched_at": fetchedAt},
		"unrelated":                "keep",
	}
	repo.mu.Unlock()
	upstream.modelsStatus = http.StatusForbidden

	probe, err := svc.ProbeBilling(t.Context(), accountID)
	require.NoError(t, err, "billing must not depend on the background catalog outcome")
	require.NotNil(t, probe.Billing)
	require.Eventually(t, func() bool { return upstream.modelsCount() == 1 }, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		snap := parseGrokObservedModels(grokCatalogRefreshAccount(t, repo, accountID).Extra)
		return snap != nil && snap.LastAttempt != nil && snap.LastAttempt.Status == grokCatalogStatusFailed
	}, 5*time.Second, 10*time.Millisecond)

	// The failed fetch starts the scoped cooldown, so an immediate repeat does not refetch.
	account := grokCatalogRefreshAccount(t, repo, accountID)
	require.Equal(t, "cooldown", svc.refreshGrokCatalog(t.Context(), account, "fixture-token", ""))
	require.Equal(t, 1, upstream.modelsCount())

	repo.mu.Lock()
	defer repo.mu.Unlock()
	snap := parseGrokObservedModels(repo.account.Extra)
	require.Equal(t, []string{"grok-4.6"}, snap.Models, "the failed attempt must not replace the prior success models")
	require.Equal(t, fetchedAt, snap.FetchedAt, "the failed attempt must not move the success timestamp")
	require.Equal(t, "http_error", snap.LastAttempt.ErrorCode)
	require.Equal(t, "keep", repo.account.Extra["unrelated"])
	require.Equal(t, StatusActive, repo.account.Status)
	require.True(t, repo.account.Schedulable)
}
