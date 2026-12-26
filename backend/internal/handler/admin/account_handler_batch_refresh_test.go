//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/oauth"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func batchRefreshRouter(handler *AccountHandler, userID int64) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID})
		c.Next()
	})
	router.POST("/admin/accounts/batch-refresh", handler.BatchRefresh)
	return router
}

func batchRefreshRequest(router *gin.Engine, key string) *httptest.ResponseRecorder {
	return batchRefreshRequestBody(router, key, `{"account_ids":[1,2]}`)
}

func batchRefreshRequestBody(router *gin.Engine, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/admin/accounts/batch-refresh", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestBatchRefreshWithoutIdempotencyKeyPreservesCompatibilityResponse(t *testing.T) {
	previous := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(previous) })

	router := batchRefreshRouter(&AccountHandler{adminService: newStubAdminService()}, 11)
	w := batchRefreshRequest(router, " ")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	for _, key := range []string{"total", "success", "failed", "success_ids", "failed_ids", "errors", "warnings"} {
		require.Contains(t, envelope.Data, key)
	}
	require.Equal(t, float64(2), envelope.Data["total"])
	require.Equal(t, []any{}, envelope.Data["success_ids"])
	require.Equal(t, []any{float64(1), float64(2)}, envelope.Data["failed_ids"])
}

func TestBatchRefreshIdempotencyIsolatedByAdminAndReturnsAccountIDs(t *testing.T) {
	previous := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(service.NewIdempotencyCoordinator(newMemoryIdempotencyRepoStub(), service.IdempotencyConfig{}))
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(previous) })

	handler := &AccountHandler{adminService: newStubAdminService()}
	adminOne := batchRefreshRouter(handler, 11)
	adminTwo := batchRefreshRouter(handler, 22)

	first := batchRefreshRequest(adminOne, "same-key")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	require.Contains(t, first.Body.String(), `"success_ids":[`) // both non-OAuth rows are item failures
	require.Contains(t, first.Body.String(), `"failed_ids":[1,2]`)
	require.Contains(t, first.Body.String(), `"error":"cannot refresh non-OAuth account"`)

	replay := batchRefreshRequest(adminOne, "same-key")
	require.Equal(t, http.StatusOK, replay.Code, replay.Body.String())
	require.Equal(t, "true", replay.Header().Get("X-Idempotency-Replayed"))

	conflict := batchRefreshRequestBody(adminOne, "same-key", `{"account_ids":[2,1]}`)
	require.Equal(t, http.StatusConflict, conflict.Code, conflict.Body.String())

	otherAdmin := batchRefreshRequest(adminTwo, "same-key")
	require.Equal(t, http.StatusOK, otherAdmin.Code, otherAdmin.Body.String())
	require.NotEqual(t, "true", otherAdmin.Header().Get("X-Idempotency-Replayed"))
}

type batchRefreshClaudeOAuthClient struct{}

func (batchRefreshClaudeOAuthClient) GetOrganizationUUID(context.Context, string, string) (string, error) {
	return "org-fixture", nil
}

func (batchRefreshClaudeOAuthClient) GetAuthorizationCode(context.Context, string, string, string, string, string, string) (string, error) {
	return "code-fixture", nil
}

func (batchRefreshClaudeOAuthClient) ExchangeCodeForToken(context.Context, string, string, string, string, bool) (*oauth.TokenResponse, error) {
	return &oauth.TokenResponse{AccessToken: "refreshed-access", RefreshToken: "refreshed-refresh", ExpiresIn: 3600}, nil
}

func (batchRefreshClaudeOAuthClient) RefreshToken(context.Context, string, string) (*oauth.TokenResponse, error) {
	return &oauth.TokenResponse{AccessToken: "refreshed-access", RefreshToken: "refreshed-refresh", ExpiresIn: 3600}, nil
}

type mixedBatchRefreshAdminService struct {
	*stubAdminService
	accounts map[int64]*service.Account
}

func (s *mixedBatchRefreshAdminService) GetAccountsByIDs(_ context.Context, ids []int64) ([]*service.Account, error) {
	accounts := make([]*service.Account, 0, len(ids))
	for _, id := range ids {
		if account, ok := s.accounts[id]; ok {
			copy := *account
			accounts = append(accounts, &copy)
		}
	}
	return accounts, nil
}

func assertMixedBatchRefreshResponse(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	require.Equal(t, 0, envelope.Code)
	require.Equal(t, "success", envelope.Message)
	require.JSONEq(t, `{"total":2,"success":1,"failed":1,"success_ids":[101],"failed_ids":[202],"errors":[{"account_id":202,"error":"cannot refresh non-OAuth account"}],"warnings":null}`, string(envelope.Data))
	require.NotContains(t, w.Body.String(), "failure-refresh-secret")
	require.NotContains(t, w.Body.String(), "refreshed-refresh")
	return w.Body.String()
}

func TestBatchRefreshMixedResultCoversReplayAdminIsolationAndMissingKey(t *testing.T) {
	previous := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(service.NewIdempotencyCoordinator(newMemoryIdempotencyRepoStub(), service.IdempotencyConfig{}))
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(previous) })

	adminSvc := &mixedBatchRefreshAdminService{
		stubAdminService: newStubAdminService(),
		accounts: map[int64]*service.Account{
			101: {
				ID: 101, Name: "claude-success", Platform: service.PlatformAnthropic,
				Type: service.AccountTypeOAuth, Status: service.StatusActive,
				Credentials: map[string]any{"refresh_token": "success-refresh"},
			},
			202: {
				ID: 202, Name: "non-oauth-failure", Platform: service.PlatformAnthropic,
				Type: service.AccountTypeAPIKey, Status: service.StatusActive,
				Credentials: map[string]any{"refresh_token": "failure-refresh-secret"},
			},
		},
	}
	oauthService := service.NewOAuthService(nil, batchRefreshClaudeOAuthClient{})
	t.Cleanup(oauthService.Stop)
	handler := NewAccountHandler(adminSvc, oauthService, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	adminOne := batchRefreshRouter(handler, 11)
	adminTwo := batchRefreshRouter(handler, 22)
	body := `{"account_ids":[101,202]}`

	first := batchRefreshRequestBody(adminOne, "mixed-key", body)
	firstBody := assertMixedBatchRefreshResponse(t, first)
	replay := batchRefreshRequestBody(adminOne, "mixed-key", body)
	require.Equal(t, "true", replay.Header().Get("X-Idempotency-Replayed"))
	require.Equal(t, firstBody, assertMixedBatchRefreshResponse(t, replay))

	otherAdmin := batchRefreshRequestBody(adminTwo, "mixed-key", body)
	require.NotEqual(t, "true", otherAdmin.Header().Get("X-Idempotency-Replayed"))
	require.Equal(t, firstBody, assertMixedBatchRefreshResponse(t, otherAdmin))

	withoutKey := batchRefreshRequestBody(adminOne, "", body)
	require.Empty(t, withoutKey.Header().Get("X-Idempotency-Replayed"))
	require.Equal(t, firstBody, assertMixedBatchRefreshResponse(t, withoutKey))
}
