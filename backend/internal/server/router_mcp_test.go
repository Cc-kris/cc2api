package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type routerMCPSettingsRepo struct{ service.SettingRepository }

func (routerMCPSettingsRepo) GetValue(context.Context, string) (string, error) {
	return "", service.ErrSettingNotFound
}

func (routerMCPSettingsRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

type routerMCPGrantRepo struct {
	service.MCPOAuthRepository
	mu     sync.Mutex
	grants map[string]*service.MCPOAuthGrant
}

func (r *routerMCPGrantRepo) ClientIDKey(context.Context) ([]byte, error) {
	return []byte("router-test-mcp-client-id-key-000"), nil
}

func (r *routerMCPGrantRepo) ListGrants(_ context.Context, userID int64) ([]*service.MCPOAuthGrant, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []*service.MCPOAuthGrant{}
	for _, g := range r.grants {
		if g.UserID == userID {
			cp := *g
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (r *routerMCPGrantRepo) RevokeGrant(_ context.Context, userID int64, id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	g := r.grants[id]
	if g == nil || g.UserID != userID {
		return service.ErrMCPOAuthNotFound
	}
	if g.RevokedAt == nil {
		g.RevokedAt = &at
	}
	return nil
}

type routerMCPUserRepo struct{ service.UserRepository }

func (routerMCPUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	return &service.User{ID: id, Role: service.RoleUser, Status: service.StatusActive, Email: "u@example.com"}, nil
}

func newTestServerRouter(t *testing.T, publicURL string) (*gin.Engine, *routerMCPGrantRepo) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{
		CORS: config.CORSConfig{
			AllowedOrigins:   []string{"https://console.example.com"},
			AllowCredentials: true,
		},
		MCP: config.MCPConfig{PublicURL: publicURL},
	}
	settings := service.NewSettingService(routerMCPSettingsRepo{}, cfg)
	now := time.Now().UTC()
	grantRepo := &routerMCPGrantRepo{
		grants: map[string]*service.MCPOAuthGrant{
			"grant-1": {
				ID:         "grant-1",
				ClientID:   "mcp_client_existing",
				ClientName: "Existing Client",
				UserID:     7,
				Scope:      service.MCPScopeUser,
				ReadOnly:   true,
				CreatedAt:  now,
				ExpiresAt:  now.Add(24 * time.Hour),
			},
		},
	}
	oauthSvc := service.NewMCPOAuthService(grantRepo, routerMCPUserRepo{})
	h := &handler.Handlers{
		Admin:    &handler.AdminHandlers{},
		MCPOAuth: handler.NewMCPOAuthHandler(oauthSvc, nil, nil, settings, cfg),
	}

	jwtAuth := middleware.JWTAuthMiddleware(func(c *gin.Context) {
		if c.GetHeader("Authorization") != "Bearer browser-session" {
			middleware.AbortWithError(c, http.StatusUnauthorized, "UNAUTHORIZED", "login required")
			return
		}
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 7})
		c.Set(string(middleware.ContextKeyUserRole), service.RoleUser)
		c.Set(middleware.ContextKeySessionID, "browser-session")
		c.Next()
	})
	noopAdmin := middleware.AdminAuthMiddleware(func(c *gin.Context) { c.Next() })
	noopAPIKey := middleware.APIKeyAuthMiddleware(func(c *gin.Context) { c.Next() })
	noopAudit := middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() })
	noopStepUp := middleware.StepUpAuthMiddleware(func(c *gin.Context) { c.Next() })

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	r := gin.New()
	SetupRouter(r, h, jwtAuth, noopAdmin, noopAPIKey, noopAudit, noopStepUp, nil, nil, nil, settings, cfg, rdb)
	return r, grantRepo
}

func TestSetupRouterMCPDisabledHidesPublicRoutesAndCORSWhileKeepingUserGrantsManageable(t *testing.T) {
	r, grantRepo := newTestServerRouter(t, "")

	// All public MCP transport, discovery, and OAuth protocol routes must not be mounted.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/.well-known/oauth-protected-resource"},
		{http.MethodGet, "/.well-known/oauth-protected-resource/api/v1/mcp"},
		{http.MethodGet, "/.well-known/oauth-authorization-server"},
		{http.MethodPost, "/api/v1/mcp/oauth/register"},
		{http.MethodPost, "/api/v1/mcp/oauth/token"},
		{http.MethodPost, "/api/v1/mcp/oauth/revoke"},
		{http.MethodPost, "/api/v1/mcp"},
		{http.MethodGet, "/api/v1/mcp"},
		{http.MethodDelete, "/api/v1/mcp"},
	} {
		t.Run("not_mounted/"+tc.method+"_"+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
			req.Header.Set("Origin", "https://unlisted.example.com")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
			require.Empty(t, w.Header().Get("Access-Control-Allow-Origin"), "disabled MCP must not open wildcard CORS")
		})
		t.Run("preflight_blocked/"+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodOptions, tc.path, nil)
			req.Header.Set("Origin", "https://unlisted.example.com")
			req.Header.Set("Access-Control-Request-Method", tc.method)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code)
			require.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
		})
	}

	// AC31: even when MCP public_url is unset/disabled, authenticated browser users
	// can still list and revoke historical grants while /config reports 503.
	reqConfig := httptest.NewRequest(http.MethodGet, "/api/v1/user/mcp/config", nil)
	reqConfig.Header.Set("Authorization", "Bearer browser-session")
	wConfig := httptest.NewRecorder()
	r.ServeHTTP(wConfig, reqConfig)
	require.Equal(t, http.StatusServiceUnavailable, wConfig.Code, wConfig.Body.String())

	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/user/mcp/grants", nil)
	reqList.Header.Set("Authorization", "Bearer browser-session")
	wList := httptest.NewRecorder()
	r.ServeHTTP(wList, reqList)
	require.Equal(t, http.StatusOK, wList.Code, wList.Body.String())
	require.Contains(t, wList.Body.String(), "grant-1")

	reqRevoke := httptest.NewRequest(http.MethodDelete, "/api/v1/user/mcp/grants/grant-1", nil)
	reqRevoke.Header.Set("Authorization", "Bearer browser-session")
	wRevoke := httptest.NewRecorder()
	r.ServeHTTP(wRevoke, reqRevoke)
	require.Equal(t, http.StatusOK, wRevoke.Code, wRevoke.Body.String())
	require.NotNil(t, grantRepo.grants["grant-1"].RevokedAt)
}

func TestSetupRouterMCPEnabledMountsRoutesAndScopesCORSHeaders(t *testing.T) {
	r, _ := newTestServerRouter(t, "https://api.example.com/api/v1/mcp")

	// Public OAuth discovery is mounted and opens non-credentialed wildcard CORS.
	reqMeta := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/api/v1/mcp", nil)
	reqMeta.Header.Set("Origin", "https://client.example.com")
	wMeta := httptest.NewRecorder()
	r.ServeHTTP(wMeta, reqMeta)
	require.Equal(t, http.StatusOK, wMeta.Code, wMeta.Body.String())
	require.Equal(t, "*", wMeta.Header().Get("Access-Control-Allow-Origin"))
	require.Empty(t, wMeta.Header().Get("Access-Control-Allow-Credentials"))
	require.Equal(t, "WWW-Authenticate", wMeta.Header().Get("Access-Control-Expose-Headers"))

	// Exact /api/v1/mcp path on allowlisted origin gets MCP headers and WWW-Authenticate.
	reqMCP := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", nil)
	reqMCP.Header.Set("Origin", "https://console.example.com")
	wMCP := httptest.NewRecorder()
	r.ServeHTTP(wMCP, reqMCP)
	require.Equal(t, http.StatusUnauthorized, wMCP.Code)
	require.Equal(t, "https://console.example.com", wMCP.Header().Get("Access-Control-Allow-Origin"))
	require.Contains(t, wMCP.Header().Get("Access-Control-Allow-Headers"), "MCP-Protocol-Version")
	require.Contains(t, wMCP.Header().Get("Access-Control-Allow-Headers"), "MCP-Session-Id")
	require.Equal(t, "ETag, Server-Timing, WWW-Authenticate", wMCP.Header().Get("Access-Control-Expose-Headers"))

	// Ordinary non-MCP endpoints retain the original CORS contract without MCP headers or WWW-Authenticate.
	reqHealth := httptest.NewRequest(http.MethodGet, "/health", nil)
	reqHealth.Header.Set("Origin", "https://console.example.com")
	wHealth := httptest.NewRecorder()
	r.ServeHTTP(wHealth, reqHealth)
	require.Equal(t, http.StatusOK, wHealth.Code)
	require.Equal(t, "ETag, Server-Timing", wHealth.Header().Get("Access-Control-Expose-Headers"))
	require.NotContains(t, wHealth.Header().Get("Access-Control-Allow-Headers"), "MCP-Protocol-Version")
	require.NotContains(t, wHealth.Header().Get("Access-Control-Allow-Headers"), "MCP-Session-Id")
}
