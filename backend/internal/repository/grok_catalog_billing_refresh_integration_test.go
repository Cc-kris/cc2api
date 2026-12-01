//go:build integration

package repository

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type catalogBillingFixtureTransport struct {
	modelsCalls atomic.Int32
}

func (u *catalogBillingFixtureTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer fixture-catalog-access" {
		return nil, fmt.Errorf("unexpected catalog fixture request method or authorization")
	}
	var body string
	switch req.URL.Path {
	case "/v1/models":
		u.modelsCalls.Add(1)
		body = `{"data":[{"id":"grok-4.7"}]}`
	case "/billing", "/v1/billing":
		if req.URL.Query().Get("format") == "credits" {
			body = `{"config":{"currentPeriod":{"type":"WEEKLY"},"creditUsagePercent":15}}`
		} else {
			body = `{"config":{"monthlyLimit":{"val":100}}}`
		}
	default:
		return nil, fmt.Errorf("unexpected catalog fixture request path %q", req.URL.Path)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func (u *catalogBillingFixtureTransport) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestGrokCatalogBillingRefreshPersistsToPostgres(t *testing.T) {
	client, db := isolatedSuiteDB(t)
	repo := newAccountRepositoryWithSQL(client, db, NewSchedulerCache(testRedis(t)))
	account := mustCreateAccount(t, client, &service.Account{
		Name:     "grok-catalog-billing-fixture",
		Platform: service.PlatformGrok,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":  "fixture-catalog-access",
			"refresh_token": "fixture-catalog-refresh",
			"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
		},
		Extra: map[string]any{"unrelated": "keep"},
	})
	transport := &catalogBillingFixtureTransport{}
	quota := service.NewGrokQuotaService(repo, nil, service.NewGrokTokenProvider(repo, nil), transport, nil)

	result, err := quota.ProbeBilling(t.Context(), account.ID)
	require.NoError(t, err)
	require.True(t, result.Persisted)
	require.Eventually(t, func() bool {
		stored, err := repo.GetByID(t.Context(), account.ID)
		return err == nil && stored != nil && stored.Extra[service.GrokObservedModelsExtraKey] != nil
	}, 5*time.Second, 20*time.Millisecond)
	snapshot, extra := failedObsStored(t, repo, account.ID)
	require.NotNil(t, snapshot.LastAttempt)
	require.Equal(t, "success", snapshot.LastAttempt.Status)
	require.Equal(t, []string{"grok-4.7"}, snapshot.Models)
	require.NotNil(t, snapshot.Scope)
	require.Equal(t, account.ID, snapshot.Scope.AccountID)
	require.Equal(t, "keep", extra["unrelated"])
	require.NotEmpty(t, extra[service.GrokBillingSnapshotExtraKey])
	require.EqualValues(t, 1, transport.modelsCalls.Load())
}
