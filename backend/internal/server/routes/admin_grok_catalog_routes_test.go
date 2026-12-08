package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminGrokCatalogRoutesRequireAdminAndPersistOnlyExplicitSync(t *testing.T) {
	const (
		accountID = int64(73)
		path      = "/api/v1/admin/accounts/73"
		origin    = "https://catalog-fixture.invalid"
		baseURL   = origin + "/fixture/v1"
		apiKey    = "fixture-catalog-api-key"
		modelID   = "Grok-Custom-Case"
	)
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "fixture-catalog-jwt-secret", ExpireHour: 1}}
	userRepo := &grokCatalogRouteUsers{users: map[int64]service.User{
		1: {ID: 1, Role: service.RoleAdmin, Status: service.StatusActive, Email: "admin@example.invalid"},
		2: {ID: 2, Role: service.RoleUser, Status: service.StatusActive, Email: "user@example.invalid"},
	}}
	auth := service.NewAuthService(nil, userRepo, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	adminToken := grokCatalogRouteToken(t, auth, userRepo.users[1])
	userToken := grokCatalogRouteToken(t, auth, userRepo.users[2])
	accounts := &grokCatalogRouteAccounts{account: service.Account{
		ID: accountID, Name: "catalog fixture", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
		Credentials: map[string]any{
			"api_key": apiKey, "base_url": baseURL,
			"model_mapping": map[string]any{"exact": modelID, "different-case": strings.ToLower(modelID)},
		},
		Extra: map[string]any{"unrelated": "preserved"},
	}}
	upstream := &grokCatalogRouteUpstream{respond: func(req *http.Request, proxy string, id int64) *http.Response {
		require.Equal(t, accountID, id)
		require.Empty(t, proxy)
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, baseURL+"/models", req.URL.String())
		require.Equal(t, "Bearer "+apiKey, req.Header.Get("Authorization"))
		require.Empty(t, req.Header.Get("X-Grok-Client-Identifier"))
		require.True(t, service.HTTPUpstreamRedirectsDisabled(req.Context()))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			`{"data":[{"model":"` + modelID + `","id":"display-only"},{"id":"` + apiKey + `"}]}`,
		))}
	}}
	admins := service.NewAdminService(userRepo, nil, accounts, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	catalog := service.NewAccountTestService(accounts, nil, nil, nil, nil, upstream, cfg, nil)
	accountHandler := adminhandler.NewAccountHandler(admins, nil, nil, nil, nil, nil, nil, catalog, nil, nil, nil, upstream, nil, nil, nil, nil, nil)
	router := gin.New()
	RegisterAdminRoutes(router.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Account: accountHandler}},
		middleware.NewAdminAuthMiddleware(auth, service.NewUserService(userRepo, nil, nil, nil), nil, nil), nil, nil, nil)
	request := func(method, target, token string, status int, data any) {
		t.Helper()
		req := httptest.NewRequest(method, target, nil).WithContext(t.Context())
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, "%s %s: %s", method, target, rec.Body.String())
		require.NotContains(t, rec.Body.String(), apiKey)
		if data != nil {
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), data))
		}
	}
	for _, endpoint := range []struct{ method, target string }{
		{http.MethodGet, path},
		{http.MethodPost, path + "/upstream-models"},
		{http.MethodPost, path + "/models/sync-upstream"},
	} {
		request(endpoint.method, endpoint.target, "", http.StatusUnauthorized, nil)
		request(endpoint.method, endpoint.target, userToken, http.StatusForbidden, nil)
	}
	require.Empty(t, accounts.lookups, "denied requests must stop before loading the account")
	require.Zero(t, upstream.calls)
	require.Zero(t, accounts.writes)

	var preview struct {
		Data []struct{ ID string } `json:"data"`
	}
	request(http.MethodPost, path+"/upstream-models", adminToken, http.StatusOK, &preview)
	require.Len(t, preview.Data, 1)
	require.Equal(t, modelID, preview.Data[0].ID)
	require.Equal(t, 1, upstream.calls)
	require.Zero(t, accounts.writes, "preview must not create an observed catalog")
	var detail struct {
		Data struct {
			ID          int64                         `json:"id"`
			Diagnostics *service.GrokModelDiagnostics `json:"grok_model_diagnostics"`
		} `json:"data"`
	}
	request(http.MethodGet, path, adminToken, http.StatusOK, &detail)
	require.Equal(t, accountID, detail.Data.ID)
	require.NotNil(t, detail.Data.Diagnostics)
	require.Equal(t, "unknown", detail.Data.Diagnostics.State)
	require.Empty(t, detail.Data.Diagnostics.Models)

	var syncResult struct{ Data service.UpstreamModelCatalog }
	request(http.MethodPost, path+"/models/sync-upstream", adminToken, http.StatusOK, &syncResult)
	require.Equal(t, 2, upstream.calls)
	require.Equal(t, 1, accounts.writes)
	require.Equal(t, []string{modelID}, syncResult.Data.Models)
	require.Equal(t, "upstream", syncResult.Data.DiscoverySource)
	diagnostics := syncResult.Data.GrokModelDiagnostics
	require.NotNil(t, diagnostics)
	require.Equal(t, "fresh", diagnostics.State)
	require.Equal(t, origin, diagnostics.Endpoint)
	require.NotEmpty(t, diagnostics.FetchedAt)
	require.ElementsMatch(t, []service.GrokModelDiagnosticItem{
		{Requested: "exact", Upstream: modelID, Status: "listed"},
		{Requested: "different-case", Upstream: strings.ToLower(modelID), Status: "unverifiable"},
	}, diagnostics.Mappings)

	detail.Data.Diagnostics = nil
	request(http.MethodGet, path, adminToken, http.StatusOK, &detail)
	require.Equal(t, diagnostics, detail.Data.Diagnostics)
	require.Equal(t, 2, upstream.calls, "diagnostics reread must not fetch upstream")
	require.Equal(t, 1, accounts.writes, "diagnostics reread must not write the catalog")
	for _, id := range accounts.lookups {
		require.Equal(t, accountID, id, "catalog requests are scoped to the selected account")
	}
}

func grokCatalogRouteToken(t *testing.T, auth *service.AuthService, user service.User) string {
	t.Helper()
	token, err := auth.GenerateToken(context.Background(), &user)
	require.NoError(t, err)
	return token
}

type grokCatalogRouteUsers struct {
	service.UserRepository
	users map[int64]service.User
}

func (r *grokCatalogRouteUsers) GetByID(_ context.Context, id int64) (*service.User, error) {
	user, ok := r.users[id]
	if !ok {
		return nil, service.ErrUserNotFound
	}
	return &user, nil
}

func (r *grokCatalogRouteUsers) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

type grokCatalogRouteAccounts struct {
	service.AccountRepository
	account  service.Account
	lookups  []int64
	writes   int
	snapshot json.RawMessage
}

func (r *grokCatalogRouteAccounts) GetByID(_ context.Context, id int64) (*service.Account, error) {
	r.lookups = append(r.lookups, id)
	if id != r.account.ID {
		return nil, service.ErrAccountNotFound
	}
	copy := r.account
	copy.Credentials = maps.Clone(r.account.Credentials)
	copy.Extra = maps.Clone(r.account.Extra)
	if len(r.snapshot) != 0 {
		copy.Extra["grok_observed_models"] = json.RawMessage(bytes.Clone(r.snapshot))
	}
	return &copy, nil
}

func (r *grokCatalogRouteAccounts) CompareAndSwapGrokObservedModels(_ context.Context, id int64, expected, next json.RawMessage) (bool, error) {
	current := r.snapshot
	if len(current) == 0 {
		current = json.RawMessage("null")
	}
	if id != r.account.ID || !bytes.Equal(current, expected) {
		return false, nil
	}
	r.snapshot = bytes.Clone(next)
	r.writes++
	return true, nil
}

type grokCatalogRouteUpstream struct {
	service.HTTPUpstream
	calls   int
	respond func(*http.Request, string, int64) *http.Response
}

func (u *grokCatalogRouteUpstream) DoWithTLS(req *http.Request, proxy string, id int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.calls++
	return u.respond(req, proxy, id), nil
}
