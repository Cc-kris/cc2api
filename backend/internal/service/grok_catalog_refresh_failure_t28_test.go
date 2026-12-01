//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Scenario: an OAuth Grok catalog sync that cannot obtain an access token must not
// dispatch a model-list request, and must keep the last successful snapshot.
func TestGrokCatalogOAuthTokenFailureKeepsPriorSnapshot(t *testing.T) {
	const base = "https://catalog-refresh.invalid/v1"
	account := grokOAuthModelSyncTestAccount(base)
	repo := newGrokCatalogMemoryRepo(account)
	upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK,
		Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"prior-catalog-model"}]}`)),
	}}
	svc := &AccountTestService{cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
		grokTokenProvider: NewGrokTokenProvider(nil, nil)}

	// Step 1 (control): a valid access token syncs one model and stores it as the success snapshot.
	view, err := repo.GetByID(context.Background(), account.ID)
	require.NoError(t, err)
	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), view)
	require.NoError(t, err)
	require.Equal(t, []string{"prior-catalog-model"}, catalog.Models)
	require.Len(t, upstream.requests, 1)
	stored, err := repo.GetByID(context.Background(), account.ID)
	require.NoError(t, err)
	prior := parseGrokObservedModels(stored.Extra)
	require.NotNil(t, prior)
	require.Equal(t, []string{"prior-catalog-model"}, prior.Models)

	// Step 2: the access token has expired and no refresh API is configured. The sync must fail
	// before any model-list request, and the prior snapshot must survive the failed attempt.
	repo.mu.Lock()
	repo.account.Credentials["expires_at"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	repo.mu.Unlock()
	view, err = repo.GetByID(context.Background(), account.ID)
	require.NoError(t, err)
	models, err := svc.SyncUpstreamModelCatalog(context.Background(), view)
	require.Nil(t, models)
	require.Error(t, err)
	require.Len(t, upstream.requests, 1, "no model-list request may be dispatched without a usable token")

	stored, err = repo.GetByID(context.Background(), account.ID)
	require.NoError(t, err)
	after := parseGrokObservedModels(stored.Extra)
	require.NotNil(t, after)
	require.Equal(t, prior.Models, after.Models)
	require.Equal(t, prior.FetchedAt, after.FetchedAt)
	require.NotNil(t, after.LastAttempt)
	require.Equal(t, grokCatalogStatusFailed, after.LastAttempt.Status)
}
