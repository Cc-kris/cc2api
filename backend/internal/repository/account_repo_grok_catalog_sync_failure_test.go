//go:build unit

package repository

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Pin the handler's behavior when an observation cannot be committed. The
// repository executes the real CAS through database/sql; the database driver,
// account reads, and upstream HTTP are intentionally in-process fixtures.
func TestGrokCatalogSyncDoesNotPublishUncommittedObservation(t *testing.T) {
	const (
		accountID = int64(25)
		path      = "/api/v1/admin/accounts/25"
		endpoint  = "https://catalog-sync.invalid/v1/models"
		apiKey    = "synthetic-catalog-sync-token"
		dbDetail  = "private synthetic storage detail"
		oldModel  = "Grok-Previously-Seen"
		newModel  = "Grok-Not-Committed"
	)
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, attemptStatus, message string
		upstreamStatus, wantStatus   int
		casTries                     int
		dbErr                        error
	}{
		{"write_error", "success", "Failed to save upstream model catalog", http.StatusOK, http.StatusInternalServerError, 1, errors.New(dbDetail)},
		{"conflicts_exhausted", "success", "Failed to save upstream model catalog", http.StatusOK, http.StatusInternalServerError, 3, nil},
		{"upstream_error_keeps_precedence", "failed", "Upstream model list request failed with HTTP 403", http.StatusForbidden, http.StatusBadGateway, 1, errors.New(dbDetail)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			realRepo, mock := newGrokCatalogCASRepo(t, nil)
			scope, err := service.NewGrokCatalogScope(accountID, service.AccountTypeAPIKey, endpoint)
			require.NoError(t, err)
			oldTime := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
			previous, changed, err := service.MergeGrokCatalogObservation(nil, service.GrokCatalogObservation{
				Models: []string{oldModel}, Attempt: service.GrokCatalogAttempt{Scope: scope, Status: "success", StartedAt: oldTime, FinishedAt: oldTime},
			})
			require.NoError(t, err)
			require.True(t, changed)
			original, err := json.Marshal(previous)
			require.NoError(t, err)
			attempt := &grokCatalogSyncAttempt{check: func(next service.GrokObservedModelsSnapshot) bool {
				if next.LastAttempt == nil || next.LastAttempt.Scope == nil || *next.LastAttempt.Scope != *scope || next.LastAttempt.Status != tc.attemptStatus || len(next.Models) != 1 {
					return false
				}
				if tc.upstreamStatus == http.StatusOK {
					return next.Models[0] == newModel && next.FetchedAt != previous.FetchedAt
				}
				return next.Models[0] == oldModel && next.FetchedAt == previous.FetchedAt && next.LastAttempt.ErrorCode == "http_error"
			}}
			for i := 0; i < tc.casTries; i++ {
				exec := mock.ExpectExec(regexp.QuoteMeta(grokCatalogCASQuery)).WithArgs(accountID, string(original), attempt)
				if tc.dbErr != nil {
					exec.WillReturnError(tc.dbErr)
				} else {
					exec.WillReturnResult(sqlmock.NewResult(0, 0))
				}
			}
			repo := &grokCatalogSyncReads{GrokCatalogSnapshotRepository: realRepo, account: service.Account{
				ID: accountID, Name: "catalog fixture", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
				Credentials: map[string]any{"api_key": apiKey, "base_url": strings.TrimSuffix(endpoint, "/models")},
				Extra:       map[string]any{service.GrokObservedModelsExtraKey: json.RawMessage(original)},
			}}
			upstream := &grokCatalogSyncUpstream{respond: func(req *http.Request, proxy string, id int64) *http.Response {
				require.Equal(t, accountID, id)
				require.Empty(t, proxy)
				require.Equal(t, http.MethodGet, req.Method)
				require.Equal(t, endpoint, req.URL.String())
				require.Equal(t, "Bearer "+apiKey, req.Header.Get("Authorization"))
				body := `{"data":[{"id":"` + newModel + `"}]}`
				return &http.Response{StatusCode: tc.upstreamStatus, Body: io.NopCloser(strings.NewReader(body))}
			}}
			cfg := &config.Config{}
			admins := service.NewAdminService(nil, nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			catalog := service.NewAccountTestService(repo, nil, nil, nil, nil, upstream, cfg, nil)
			h := adminhandler.NewAccountHandler(admins, nil, nil, nil, nil, nil, nil, catalog, nil, nil, nil, upstream, nil, nil, nil, nil, nil)
			router := gin.New()
			router.GET("/api/v1/admin/accounts/:id", h.GetByID)
			router.POST("/api/v1/admin/accounts/:id/models/sync-upstream", h.SyncUpstreamModels)
			request := func(method, target string, status int) []byte {
				t.Helper()
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, target, nil))
				require.Equal(t, status, rec.Code, rec.Body.String())
				for _, hidden := range []string{dbDetail, apiKey, newModel} {
					require.NotContains(t, rec.Body.String(), hidden)
				}
				return rec.Body.Bytes()
			}
			readDiagnostics := func() *service.GrokModelDiagnostics {
				t.Helper()
				var detail struct {
					Data struct {
						Diagnostics *service.GrokModelDiagnostics `json:"grok_model_diagnostics"`
					}
				}
				require.NoError(t, json.Unmarshal(request(http.MethodGet, path, http.StatusOK), &detail))
				require.NotNil(t, detail.Data.Diagnostics)
				return detail.Data.Diagnostics
			}
			before := readDiagnostics()
			require.Equal(t, "fresh", before.State)
			require.Equal(t, []string{oldModel}, before.Models)
			var failure struct {
				Message string
				Data    json.RawMessage
			}
			require.NoError(t, json.Unmarshal(request(http.MethodPost, path+"/models/sync-upstream", tc.wantStatus), &failure))
			require.Equal(t, tc.message, failure.Message)
			require.Empty(t, failure.Data, "no uncommitted catalog DTO")
			require.Equal(t, before, readDiagnostics())
			require.Equal(t, 1, upstream.calls, "CAS retries must never repeat upstream discovery")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

type grokCatalogSyncAttempt struct {
	check func(service.GrokObservedModelsSnapshot) bool
}

func (a *grokCatalogSyncAttempt) Match(value driver.Value) bool {
	raw, ok := value.(string)
	var next service.GrokObservedModelsSnapshot
	return ok && json.Unmarshal([]byte(raw), &next) == nil && a.check(next)
}

type grokCatalogSyncReads struct {
	service.AccountRepository
	service.GrokCatalogSnapshotRepository
	account service.Account
}

func (r *grokCatalogSyncReads) GetByID(_ context.Context, id int64) (*service.Account, error) {
	if id != r.account.ID {
		return nil, service.ErrAccountNotFound
	}
	result := r.account
	result.Credentials = maps.Clone(result.Credentials)
	result.Extra = maps.Clone(result.Extra)
	return &result, nil
}

type grokCatalogSyncUpstream struct {
	service.HTTPUpstream
	calls   int
	respond func(*http.Request, string, int64) *http.Response
}

func (u *grokCatalogSyncUpstream) DoWithTLS(req *http.Request, proxy string, id int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.calls++
	return u.respond(req, proxy, id), nil
}
