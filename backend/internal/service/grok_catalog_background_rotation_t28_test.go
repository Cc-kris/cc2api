//go:build unit

package service

import (
	"context"
	"maps"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type grokCatalogRotationRepo struct {
	*grokCatalogMemoryRepo
	rotations int
}

func (r *grokCatalogRotationRepo) UpdateGrokOAuthCredentialsIfUnchanged(ctx context.Context, id int64, expected map[string]any, proxyID *int64, next map[string]any) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account.ID != id || !reflect.DeepEqual(r.account.Credentials, expected) || !grokCatalogSameProxyID(r.account.ProxyID, proxyID) {
		return false, nil
	}
	r.account.Credentials = maps.Clone(next)
	r.rotations++
	return true, nil
}

func TestGrokCatalogBackgroundUsesRotatedTokenOnForbidden(t *testing.T) {
	const (
		id       = 733
		oldToken = "expired-fixture"
		newToken = "rotated-fixture"
	)
	for _, tc := range []struct {
		name, baseURL, host, path, identity string
	}{
		{name: "trusted_cli", host: "cli-chat-proxy.grok.com", path: "/v1/models", identity: "synthetic-subject"},
		{name: "operator_relay", baseURL: "https://models.example.invalid/openai/v1", host: "models.example.invalid", path: "/openai/v1/models"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			memory, capture, svc := grokCatalogBackgroundFixture(t, id, grokCatalogBackgroundCredentials(tc.baseURL))
			repo := &grokCatalogRotationRepo{grokCatalogMemoryRepo: memory}
			fetchedAt := time.Now().Add(-7 * time.Hour).UTC().Format(time.RFC3339)
			memory.mu.Lock()
			memory.account.Credentials["access_token"] = oldToken
			memory.account.Credentials["expires_at"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
			memory.account.Extra = map[string]any{
				grokObservedModelsExtraKey: map[string]any{"models": []any{"prior-fixture-model"}, "fetched_at": fetchedAt},
			}
			next := maps.Clone(memory.account.Credentials)
			memory.mu.Unlock()
			next["access_token"] = newToken
			next["refresh_token"] = "rotated-refresh-fixture"
			next["expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			svc.accountRepo = repo
			svc.tokenProvider = NewGrokTokenProvider(repo, nil)
			svc.tokenProvider.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil), &tokenRefresherStub{credentials: next})
			capture.modelsStatus = http.StatusForbidden

			probe, err := svc.ProbeBilling(t.Context(), id)
			require.NoError(t, err)
			require.NotNil(t, probe.Billing)
			billingRequests, _ := capture.grokHybridUpstream.snapshot()
			require.Len(t, billingRequests, 2)
			require.NotEqual(t, billingRequests[0].URL.RawQuery, billingRequests[1].URL.RawQuery)
			for _, req := range billingRequests {
				require.Equal(t, "Bearer "+newToken, t28HeaderFold(req.Header, "Authorization"))
				require.Equal(t, "synthetic-tenant", t28HeaderFold(req.Header, "X-Tenant"))
			}
			require.Eventually(t, func() bool {
				a := grokCatalogRefreshAccount(t, memory, id)
				snap := parseGrokObservedModels(a.Extra)
				return snap != nil && snap.LastAttempt != nil && snap.LastAttempt.Status == grokCatalogStatusFailed
			}, 5*time.Second, 10*time.Millisecond)
			capture.mu.Lock()
			requests := append([]grokCatalogBackgroundRequest(nil), capture.captured...)
			capture.mu.Unlock()
			require.Len(t, requests, 1)
			got := requests[0]
			require.Equal(t, tc.host, got.host)
			require.Equal(t, tc.path, got.path)
			require.True(t, got.redirectsDisabled)
			require.Equal(t, "Bearer "+newToken, t28HeaderFold(got.header, "Authorization"))
			require.Equal(t, tc.identity, t28HeaderFold(got.header, "X-UserID"))
			stored := grokCatalogRefreshAccount(t, memory, id)
			snap := parseGrokObservedModels(stored.Extra)
			require.Equal(t, fetchedAt, snap.FetchedAt)
			require.Equal(t, []string{"prior-fixture-model"}, snap.Models)
			require.Equal(t, "http_error", snap.LastAttempt.ErrorCode)
			require.Equal(t, newToken, stored.GetGrokAccessToken())
			require.Equal(t, 1, repo.rotations)
		})
	}
}
