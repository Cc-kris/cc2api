//go:build unit

package service

// AC79 (V06 T33) follow-up: the 6h observed-catalog window.
//
// The ledger records the fresh-skip path and the 15s request deadline as
// passing. This file closes the other half of "6h freshness": an observation
// that has crossed the 6h TTL must trigger a real refetch and replace the
// snapshot, and a failed refetch must leave the expired observation visible as
// stale rather than silently presenting it as fresh.
//
// Synthetic fixtures only: the upstream is the in-process fake, no network.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func seedExpiredGrokCatalogSnapshot(t *testing.T, repo *grokCatalogMemoryRepo) time.Time {
	t.Helper()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	snap := parseGrokObservedModels(repo.account.Extra)
	require.NotNil(t, snap, "the first refresh must have persisted an observation")
	expired := time.Now().UTC().Add(-(grokObservedModelsTTL + time.Minute))
	snap.FetchedAt = expired.Format(time.RFC3339Nano)
	snap.SuccessStartedAt = expired.Format(time.RFC3339Nano)
	repo.account.Extra[grokObservedModelsExtraKey] = snap
	return expired
}

// A snapshot just past the 6h window is not "fresh": the refresh fetches again
// and the persisted FetchedAt moves forward.
func TestGrokCatalogRefreshExpiredSnapshotRefetches(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 720)
	account := grokCatalogRefreshAccount(t, repo, 720)

	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())
	expired := seedExpiredGrokCatalogSnapshot(t, repo)

	account = grokCatalogRefreshAccount(t, repo, 720)
	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""),
		"a snapshot older than 6h must not be reported as fresh")
	require.Equal(t, 2, upstream.modelsCount())
	require.Equal(t, 2, grokCatalogCASCount(repo))

	snap := parseGrokObservedModels(repo.account.Extra)
	require.NotNil(t, snap)
	fetched, ok := parseGrokCatalogTimestamp(snap.FetchedAt)
	require.True(t, ok)
	require.True(t, fetched.After(expired), "the refetch must persist a newer observation time")
	require.Equal(t, grokCatalogStatusSuccess, snap.LastAttempt.Status)
}

// If the refetch fails, the previous (expired) observation stays in place with
// its old timestamp. Diagnostics then report stale, so the provider never
// presents an expired catalog as current.
func TestGrokCatalogRefreshExpiredSnapshotFailureStaysStale(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 721)
	account := grokCatalogRefreshAccount(t, repo, 721)

	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	expired := seedExpiredGrokCatalogSnapshot(t, repo)
	upstream.modelsStatus = 500

	account = grokCatalogRefreshAccount(t, repo, 721)
	require.Equal(t, grokCatalogStatusFailed, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 2, upstream.modelsCount())

	snap := parseGrokObservedModels(repo.account.Extra)
	require.NotNil(t, snap)
	fetched, ok := parseGrokCatalogTimestamp(snap.FetchedAt)
	require.True(t, ok)
	require.Equal(t, expired.Truncate(time.Second), fetched.Truncate(time.Second),
		"a failed refetch must not advance the observation time")
	require.Equal(t, grokCatalogStatusFailed, snap.LastAttempt.Status)

	modelsURL, err := grokOAuthCatalogModelsURL(account, svc.cfg)
	require.NoError(t, err)
	scope, err := NewGrokCatalogScope(721, account.Type, modelsURL)
	require.NoError(t, err)
	state, _, ok := grokModelDiagnosticState(scope, snap, time.Now().UTC())
	require.True(t, ok)
	require.Equal(t, grokModelDiagnosticStateStale, state)
}
