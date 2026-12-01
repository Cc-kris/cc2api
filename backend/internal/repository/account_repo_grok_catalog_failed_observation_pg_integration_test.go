//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// failedObsUpstream answers each call with the status and body currently set on it.
type failedObsUpstream struct {
	status int
	body   string
	calls  int
}

func (u *failedObsUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	u.calls++
	return &http.Response{
		StatusCode: u.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func (u *failedObsUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, accountConcurrency)
}

// failedObsRouter wires the real AccountHandler to the real repository and a scripted upstream.
func failedObsRouter(t *testing.T, repo service.AccountRepository, upstream service.HTTPUpstream) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	accountTest := service.NewAccountTestService(repo, nil, nil, nil, nil, upstream, &config.Config{
		Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
	}, nil)
	handler := adminhandler.NewAccountHandler(
		&joinAdminService{repo: repo},
		nil, nil, nil, nil, nil, nil,
		accountTest,
		nil, nil, nil,
		upstream,
		nil, nil, nil, nil, nil,
	)
	router := gin.New()
	router.POST("/api/v1/admin/accounts/:id/models/sync-upstream", handler.SyncUpstreamModels)
	router.GET("/api/v1/admin/accounts/:id", handler.GetByID)
	return router
}

// failedObsStored reads the grok catalog snapshot and extra map back through the real repository.
func failedObsStored(t *testing.T, repo service.AccountRepository, id int64) (service.GrokObservedModelsSnapshot, map[string]any) {
	t.Helper()
	account, err := repo.GetByID(t.Context(), id)
	require.NoError(t, err)
	raw, err := json.Marshal(account.Extra[service.GrokObservedModelsExtraKey])
	require.NoError(t, err)
	var snap service.GrokObservedModelsSnapshot
	require.NoError(t, json.Unmarshal(raw, &snap))
	return snap, account.Extra
}

func TestGrokCatalogFailedManualSyncPreservesStoredSuccessPG(t *testing.T) {
	const (
		apiKey   = "failed-obs-secret" // synthetic inert value
		privRaw  = "failed-obs-private-body"
		endpoint = "https://relay.example.com/v1"
	)
	client := isolatedSuiteClient(t)
	drv, ok := client.Driver().(interface{ DB() *sql.DB })
	require.True(t, ok)
	repo := newAccountRepositoryWithSQL(client, drv.DB(), &schedulerCacheRecorder{})
	account := mustCreateAccount(t, client, &service.Account{
		Name: "grok-failed-manual", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
		Extra: map[string]any{"unrelated": "keep"},
		Credentials: map[string]any{
			"api_key": apiKey, "base_url": endpoint,
			"model_mapping": map[string]any{"friendly": "grok-4.6"},
		},
	})
	upstream := &failedObsUpstream{status: http.StatusOK, body: `{"data":[{"id":"grok-4.7"}]}`}
	router := failedObsRouter(t, repo, upstream)
	syncPath := fmt.Sprintf("/api/v1/admin/accounts/%d/models/sync-upstream", account.ID)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, syncPath, nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	before, _ := failedObsStored(t, repo, account.ID)
	require.Equal(t, []string{"grok-4.7"}, before.Models)
	require.Equal(t, "success", before.LastAttempt.Status)

	upstream.status = http.StatusBadGateway
	upstream.body = `{"error":"` + privRaw + `"}`
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, syncPath, nil))
	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), apiKey)
	require.NotContains(t, rec.Body.String(), privRaw)
	require.Equal(t, 2, upstream.calls)

	after, extra := failedObsStored(t, repo, account.ID)
	require.Equal(t, before.Models, after.Models, "failed attempt must not replace the stored success models")
	require.Equal(t, before.FetchedAt, after.FetchedAt, "failed attempt must not refresh the success time")
	require.Equal(t, before.Scope, after.Scope)
	require.Equal(t, "failed", after.LastAttempt.Status)
	require.Equal(t, "http_error", after.LastAttempt.ErrorCode)
	require.Equal(t, "keep", extra["unrelated"])

	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(fmt.Sprintf("fallback_%d", status), func(t *testing.T) {
			upstream.status = status
			upstream.body = `{"error":"` + privRaw + `"}`
			calls := upstream.calls
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, syncPath, nil))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), `"discovery_source":"configured_fallback"`)
			require.Contains(t, rec.Body.String(), `"models":["grok-4.6"]`)
			require.NotContains(t, rec.Body.String(), apiKey)
			require.NotContains(t, rec.Body.String(), privRaw)
			require.Equal(t, calls+1, upstream.calls)

			stored, extra := failedObsStored(t, repo, account.ID)
			require.Equal(t, before.Models, stored.Models)
			require.Equal(t, before.FetchedAt, stored.FetchedAt)
			require.Equal(t, before.Scope, stored.Scope)
			require.Equal(t, "configured_fallback", stored.LastAttempt.Status)
			require.Equal(t, "keep", extra["unrelated"])
		})
	}

	detail := httptest.NewRecorder()
	router.ServeHTTP(detail, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/admin/accounts/%d", account.ID), nil))
	require.Equal(t, http.StatusOK, detail.Code, detail.Body.String())
	diag := joinDiagObject(t, detail.Body.String())
	require.Equal(t, "fresh", diag["state"])
	require.Equal(t, []any{"grok-4.7"}, diag["models"])
	require.NotContains(t, detail.Body.String(), apiKey)
	require.NotContains(t, detail.Body.String(), privRaw)
}

func TestGrokCatalogLateFailedDirectSyncDoesNotOverwriteManualSuccessPG(t *testing.T) {
	const apiKey = "late-failed-secret" // synthetic inert value
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	client := isolatedSuiteClient(t)
	drv, ok := client.Driver().(interface{ DB() *sql.DB })
	require.True(t, ok)
	repo := newAccountRepositoryWithSQL(client, drv.DB(), &schedulerCacheRecorder{})
	account := mustCreateAccount(t, client, &service.Account{
		Name: "grok-late-failed", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
		Extra: map[string]any{"unrelated": "keep"},
		Credentials: map[string]any{
			"api_key": apiKey, "base_url": "https://relay.example.com/v1",
			"model_mapping": map[string]any{"friendly": "grok-4.7"},
		},
	})
	view, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	stale := &joinStaleRepo{
		AccountRepository: repo,
		cas:               repo,
		readDone:          make(chan struct{}),
		resume:            make(chan struct{}),
		casDone:           make(chan bool, 1),
	}
	failedUpstream := &failedObsUpstream{status: http.StatusBadGateway, body: `{"error":"fixture failure"}`}
	direct := service.NewAccountTestService(stale, nil, nil, nil, nil, failedUpstream, &config.Config{
		Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
	}, nil)
	type syncResult struct {
		catalog *service.UpstreamModelCatalog
		err     error
	}
	done := make(chan syncResult, 1)
	go func() {
		catalog, err := direct.SyncUpstreamModelCatalog(ctx, view)
		done <- syncResult{catalog: catalog, err: err}
	}()
	select {
	case <-stale.readDone:
	case result := <-done:
		t.Fatalf("late sync stopped before reading: %v", result.err)
	case <-ctx.Done():
		t.Fatal("late failure persist did not reach its first read")
	}

	upstream := &failedObsUpstream{status: http.StatusOK, body: `{"data":[{"id":"grok-4.7"}]}`}
	router := failedObsRouter(t, repo, upstream)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/admin/accounts/%d/models/sync-upstream", account.ID), nil).WithContext(ctx))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, 1, upstream.calls)
	manual, _ := failedObsStored(t, repo, account.ID)
	require.Equal(t, []string{"grok-4.7"}, manual.Models)
	require.Equal(t, "success", manual.LastAttempt.Status)

	close(stale.resume)
	select {
	case result := <-done:
		require.Nil(t, result.catalog)
		var syncErr *service.UpstreamModelSyncError
		require.ErrorAs(t, result.err, &syncErr)
		require.Equal(t, http.StatusBadGateway, syncErr.StatusCode)
		require.Equal(t, 1, failedUpstream.calls)
	case <-ctx.Done():
		t.Fatal("late failure persist did not finish")
	}
	select {
	case applied := <-stale.casDone:
		require.False(t, applied, "late failed CAS must be rejected against the manual snapshot")
	default:
		t.Fatal("late failure persist did not attempt a CAS")
	}

	after, extra := failedObsStored(t, repo, account.ID)
	require.Equal(t, manual, after, "late failure must not overwrite the stored manual success or its attempt")
	require.Equal(t, "keep", extra["unrelated"])
	require.NotContains(t, rec.Body.String(), apiKey)
}
