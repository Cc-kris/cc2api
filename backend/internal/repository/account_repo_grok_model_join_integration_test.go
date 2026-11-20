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
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// joinFakeUpstream is an in-process HTTP upstream that returns one fixed body.
type joinFakeUpstream struct {
	body  string
	calls atomic.Int32
}

func (u *joinFakeUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	u.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func (u *joinFakeUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

// joinAdminService serves only GetAccount, backed by the real repository.
type joinAdminService struct {
	service.AdminService
	repo service.AccountRepository
}

func (a *joinAdminService) GetAccount(ctx context.Context, id int64) (*service.Account, error) {
	return a.repo.GetByID(ctx, id)
}

// joinStaleRepo gates the automatic path's first read and reports its CAS result.
type joinStaleRepo struct {
	service.AccountRepository
	cas      service.GrokCatalogSnapshotRepository
	gated    bool
	readDone chan struct{}
	resume   chan struct{}
	casDone  chan bool
}

func (r *joinStaleRepo) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	account, err := r.AccountRepository.GetByID(ctx, id)
	if err != nil || r.gated {
		return account, err
	}
	r.gated = true
	close(r.readDone)
	select {
	case <-r.resume:
		return account, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *joinStaleRepo) CompareAndSwapGrokObservedModels(ctx context.Context, id int64, expected, next json.RawMessage) (bool, error) {
	applied, err := r.cas.CompareAndSwapGrokObservedModels(ctx, id, expected, next)
	select {
	case r.casDone <- applied:
	default:
	}
	return applied, err
}

func TestAccountRepositoryGrokJoinAdminSyncSurvivesStaleAutomaticCAS(t *testing.T) {
	const apiKey = "join-secret" // synthetic inert value
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Committed, isolated database from the shared harness. Rows written through the
	// admin route must be visible to the stale CAS, so per-test transactions cannot be used.
	client := isolatedSuiteClient(t)
	drv, ok := client.Driver().(interface{ DB() *sql.DB })
	require.True(t, ok, "isolated client must expose its *sql.DB through the ent driver")
	sqlDB := drv.DB()
	repo := newAccountRepositoryWithSQL(client, sqlDB, &schedulerCacheRecorder{})
	account := mustCreateAccount(t, client, &service.Account{
		Name:     "grok-join",
		Platform: service.PlatformGrok,
		Type:     service.AccountTypeAPIKey,
		Status:   service.StatusActive,
		Extra:    map[string]any{"unrelated": "keep"},
		Credentials: map[string]any{
			"api_key":       apiKey,
			"base_url":      "https://relay.example.com/v1",
			"model_mapping": map[string]any{"friendly": "grok-4.7"},
		},
	})
	scope, err := service.NewGrokCatalogScope(account.ID, service.AccountTypeAPIKey, "https://relay.example.com/v1/models")
	require.NoError(t, err)

	// Automatic path: an observation started two hours ago, read before the manual sync.
	staleStarted := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	staleObservation := service.GrokCatalogObservation{
		Models: []string{"grok-stale"},
		Attempt: service.GrokCatalogAttempt{
			StartedAt:  staleStarted,
			FinishedAt: staleStarted,
			Status:     "success",
			Scope:      scope,
		},
	}
	cas, ok := any(repo).(service.GrokCatalogSnapshotRepository)
	require.True(t, ok, "real repository must implement the grok CAS interface")
	stale := &joinStaleRepo{
		AccountRepository: repo,
		cas:               cas,
		readDone:          make(chan struct{}),
		resume:            make(chan struct{}),
		casDone:           make(chan bool, 1),
	}
	persistDone := make(chan error, 1)
	go func() {
		_, persistErr := service.PersistGrokCatalogObservation(ctx, stale, account.ID, staleObservation)
		persistDone <- persistErr
	}()
	select {
	case <-stale.readDone:
	case err := <-persistDone:
		t.Fatalf("automatic persist stopped before reading: %v", err)
	case <-ctx.Done():
		t.Fatal("automatic persist did not reach its first read")
	}

	// Manual path: the real admin handler syncs a newer upstream observation through the real repository.
	upstream := &joinFakeUpstream{body: `{"data":[{"id":"grok-4.7"}]}`}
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
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/api/v1/admin/accounts/:id/models/sync-upstream", handler.SyncUpstreamModels)
	router.GET("/api/v1/admin/accounts/:id", handler.GetByID)
	accountPath := fmt.Sprintf("/api/v1/admin/accounts/%d", account.ID)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, accountPath+"/models/sync-upstream", nil).WithContext(ctx)
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), apiKey)
	require.Equal(t, int32(1), upstream.calls.Load())
	manual := joinDiagObject(t, rec.Body.String())
	require.Equal(t, "fresh", manual["state"])
	require.Equal(t, []any{"grok-4.7"}, manual["models"])

	// Release the stale attempt. Its CAS expects the pre-manual snapshot (absent), so it must be rejected.
	close(stale.resume)
	select {
	case err := <-persistDone:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("automatic persist did not finish")
	}
	select {
	case applied := <-stale.casDone:
		require.False(t, applied, "stale CAS must not overwrite the manual snapshot")
	default:
		t.Fatal("automatic persist did not attempt a CAS")
	}

	// The stored snapshot is the manual one, read back through the real repository.
	got, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "keep", got.Extra["unrelated"])
	raw, err := json.Marshal(got.Extra["grok_observed_models"])
	require.NoError(t, err)
	var stored struct {
		Models      []string `json:"models"`
		FetchedAt   string   `json:"fetched_at"`
		LastAttempt struct {
			Status string `json:"status"`
		} `json:"last_attempt"`
	}
	require.NoError(t, json.Unmarshal(raw, &stored))
	require.Equal(t, []string{"grok-4.7"}, stored.Models)
	require.Equal(t, manual["fetched_at"], stored.FetchedAt)
	require.Equal(t, "success", stored.LastAttempt.Status)
	require.NotContains(t, string(raw), "grok-stale")
	require.NotContains(t, string(raw), apiKey)

	// The account detail endpoint used by the panel shows the persisted diagnosis
	// after the stale attempt, without another upstream fetch.
	detail := httptest.NewRecorder()
	router.ServeHTTP(detail, httptest.NewRequest(http.MethodGet, accountPath, nil).WithContext(ctx))
	require.Equal(t, http.StatusOK, detail.Code, detail.Body.String())
	diag := joinDiagObject(t, detail.Body.String())
	require.Equal(t, manual, diag)
	require.Equal(t, "upstream", diag["source"])
	require.Equal(t, "https://relay.example.com/v1/models", diag["endpoint"])
	require.Contains(t, diag["mappings"], map[string]any{
		"requested": "friendly", "upstream": "grok-4.7", "status": "listed",
	})
	encodedDiag, err := json.Marshal(diag)
	require.NoError(t, err)
	require.NotContains(t, string(encodedDiag), apiKey)
	require.Equal(t, int32(1), upstream.calls.Load())
}

func joinDiagObject(t *testing.T, body string) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	data, ok := payload["data"].(map[string]any)
	require.True(t, ok, body)
	diag, ok := data["grok_model_diagnostics"].(map[string]any)
	require.True(t, ok, body)
	return diag
}
