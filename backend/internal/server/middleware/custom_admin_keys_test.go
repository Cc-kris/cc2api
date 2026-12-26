//go:build unit

package middleware

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type adminAuthKeyRepo struct {
	service.ScopedAdminKeyRepository
	item *service.ScopedAdminKey
}

func (r *adminAuthKeyRepo) InsertScopedAdminKey(_ context.Context, k *service.ScopedAdminKey) error {
	copy := *k
	r.item = &copy
	return nil
}

func (r *adminAuthKeyRepo) GetScopedAdminKey(_ context.Context, id string) (*service.ScopedAdminKey, error) {
	if r.item == nil || r.item.ID != id {
		return nil, service.ErrScopedAdminKeyNotFound
	}
	copy := *r.item
	return &copy, nil
}

func (r *adminAuthKeyRepo) TouchScopedAdminKey(context.Context, string, string, time.Time, string, time.Time) error {
	return nil
}

func TestScopedAdminKeyAuthDefaultDenyAndCreatorStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &adminAuthKeyRepo{}
	settings := service.NewSettingService(nil, nil)
	settings.SetScopedAdminKeyRepository(repo)
	key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{Name: "只读", Enabled: true, Policy: adminaccess.Policy{GlobalPermissions: []string{"users.read"}}}, 9)
	require.NoError(t, err)
	active := true
	users := service.NewUserService(&stubUserRepo{getByID: func(context.Context, int64) (*service.User, error) {
		status := service.StatusActive
		if !active {
			status = "disabled"
		}
		return &service.User{ID: 9, Role: service.RoleAdmin, Status: status}, nil
	}}, nil, nil, nil)
	r := gin.New()
	r.Use(gin.HandlerFunc(NewAdminAuthMiddleware(nil, users, settings, nil)))
	for _, path := range []string{"/api/v1/admin/users", "/api/v1/admin/unknown", "/api/v1/admin/settings/admin-api-keys"} {
		r.GET(path, func(c *gin.Context) { c.Status(204) })
	}
	for _, tc := range []struct {
		path   string
		status int
	}{{"/api/v1/admin/users", 204}, {"/api/v1/admin/unknown", 403}, {"/api/v1/admin/settings/admin-api-keys", 403}} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("x-api-key", key)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, tc.status, w.Code, tc.path)
	}
	active = false
	req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
	req.Header.Set("x-api-key", key)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 401, w.Code)
}

func TestAdminAuthApplyOAuthCredentialsRequiresExactWriteGrant(t *testing.T) {
	const route = "/api/v1/admin/accounts/:id/apply-oauth-credentials"
	const path = "/api/v1/admin/accounts/7/apply-oauth-credentials"
	users := service.NewUserService(&stubUserRepo{getByID: func(context.Context, int64) (*service.User, error) {
		return &service.User{ID: 9, Role: service.RoleAdmin, Status: service.StatusActive}, nil
	}}, nil, nil, nil)
	for _, tc := range []struct {
		permission, method string
		status             int
	}{
		{"accounts.credentials", "POST", 204},
		{"accounts.credentials", "PUT", 403},
		{"accounts.refresh", "POST", 403},
		{"accounts.update", "POST", 403},
		{"accounts.read", "POST", 403},
	} {
		t.Run(tc.permission+"/"+tc.method, func(t *testing.T) {
			settings := service.NewSettingService(nil, nil)
			settings.SetScopedAdminKeyRepository(&adminAuthKeyRepo{})
			key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{
				Name: "reauth", Enabled: true, Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{
					Permissions: []string{tc.permission}, GroupIDs: []int64{1}, AccountTypes: []string{"oauth", "setup-token"},
				}}},
			}, 9)
			require.NoError(t, err)
			r := gin.New()
			r.Use(gin.HandlerFunc(NewAdminAuthMiddleware(nil, users, settings, nil)))
			r.Handle(tc.method, route, func(c *gin.Context) { c.Status(204) })
			req := httptest.NewRequest(tc.method, path, nil)
			req.Header.Set("x-api-key", key)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, w.Body.String())
		})
	}
}

// TestScopedAdminKeyAuthUniform401AndAuditDenialReasons covers V08-AC51:
// revoked, expired, IP-disallowed, creator-demoted, and random adm_sc_ keys
// must all return the exact same 401 INVALID_ADMIN_KEY response while auditing
// the specific denial reason.
func TestScopedAdminKeyAuthUniform401AndAuditDenialReasons(t *testing.T) {
	gin.SetMode(gin.TestMode)

	type scenario struct {
		name           string
		mutate         func(repo *adminAuthKeyRepo, role *string) (reqKey, remoteAddr string)
		expectedReason string
	}

	scenarios := []scenario{
		{
			name: "revoked",
			mutate: func(repo *adminAuthKeyRepo, _ *string) (string, string) {
				now := time.Now().UTC()
				repo.item.RevokedAt = &now
				return "", "192.0.2.10:12345"
			},
			expectedReason: "key_revoked",
		},
		{
			name: "expired",
			mutate: func(repo *adminAuthKeyRepo, _ *string) (string, string) {
				past := time.Now().UTC().Add(-time.Minute)
				repo.item.ExpiresAt = &past
				return "", "192.0.2.10:12345"
			},
			expectedReason: "key_expired",
		},
		{
			name: "ip_not_allowed",
			mutate: func(_ *adminAuthKeyRepo, _ *string) (string, string) {
				return "", "198.51.100.99:12345"
			},
			expectedReason: "ip_not_allowed",
		},
		{
			name: "creator_demoted",
			mutate: func(_ *adminAuthKeyRepo, role *string) (string, string) {
				*role = service.RoleUser
				return "", "192.0.2.10:12345"
			},
			expectedReason: "creator_invalid",
		},
		{
			name: "random_adm_sc_key",
			mutate: func(_ *adminAuthKeyRepo, _ *string) (string, string) {
				return "adm_sc_000000000000000000000000_ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", "192.0.2.10:12345"
			},
			expectedReason: "invalid_key",
		},
	}

	var baselineBody string
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			repo := &adminAuthKeyRepo{}
			settings := service.NewSettingService(nil, nil)
			settings.SetScopedAdminKeyRepository(repo)
			key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{
				Name:       "AC51",
				Enabled:    true,
				AllowedIPs: []string{"192.0.2.0/24"},
				Policy:     adminaccess.Policy{GlobalPermissions: []string{"users.read"}},
			}, 9)
			require.NoError(t, err)

			role := service.RoleAdmin
			users := service.NewUserService(&stubUserRepo{getByID: func(context.Context, int64) (*service.User, error) {
				return &service.User{ID: 9, Role: role, Status: service.StatusActive}, nil
			}}, nil, nil, nil)

			auditRepo := &auditLogRepoStub{}
			audit := service.NewAuditLogService(auditRepo, nil)
			audit.Start()

			reqKey, remoteAddr := tc.mutate(repo, &role)
			if reqKey == "" {
				reqKey = key
			}

			r := gin.New()
			r.Use(gin.HandlerFunc(NewAdminAuthMiddleware(nil, users, settings, audit)))
			r.GET("/api/v1/admin/users", func(c *gin.Context) { c.Status(204) })

			req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
			req.RemoteAddr = remoteAddr
			req.Header.Set("x-api-key", reqKey)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			audit.Stop()

			require.Equal(t, 401, w.Code)
			require.Contains(t, w.Body.String(), "INVALID_ADMIN_KEY")
			if baselineBody == "" {
				baselineBody = w.Body.String()
			} else {
				require.Equal(t, baselineBody, w.Body.String(), "all 401 responses must be byte-identical")
			}

			auditRepo.mu.Lock()
			defer auditRepo.mu.Unlock()
			require.Len(t, auditRepo.logs, 1)
			require.Equal(t, "admin.api_key.request", auditRepo.logs[0].Action)
			require.Equal(t, 401, auditRepo.logs[0].StatusCode)
			require.Equal(t, tc.expectedReason, auditRepo.logs[0].Extra["denial_reason"])
		})
	}
}

func TestLegacyAdminKeyCannotManageKeys(t *testing.T) {
	r := gin.New()
	r.Use(gin.HandlerFunc(NewAdminAuthMiddleware(nil, nil, nil, nil)))
	r.POST("/api/v1/admin/settings/admin-api-key/regenerate", func(c *gin.Context) { t.Fatal("不应执行 handler") })
	r.GET("/api/v1/admin/settings/admin-api-keys", func(c *gin.Context) { t.Fatal("不应执行 handler") })
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/v1/admin/settings/admin-api-key/regenerate"},
		{"GET", "/api/v1/admin/settings/admin-api-keys"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("x-api-key", "admin-legacy")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, 403, w.Code, tc.path)
	}
}

func TestScopedAdminKeyAuditDenialOmitsSecrets(t *testing.T) {
	repo := &auditLogRepoStub{}
	audit := service.NewAuditLogService(repo, nil)
	audit.Start()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/api/v1/admin/accounts/123/forbidden?token=private-query", nil)
	c.Request.Header.Set("x-api-key", "adm_sc_private-secret")
	c.Status(403)
	c.Set("admin_key_denial_reason", "permission_denied")
	recordAdminKeyRequest(c, audit, &service.ScopedAdminKey{ID: "key-id", Hash: "private-hash", CreatedBy: 9, ScopedAdminKeyInput: service.ScopedAdminKeyInput{Name: "审计身份"}})
	audit.Stop()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	require.Len(t, repo.logs, 1)
	entry := repo.logs[0]
	require.Equal(t, "/api/v1/admin/accounts/123/forbidden", entry.Path)
	require.Equal(t, "permission_denied", entry.Extra["denial_reason"])
	require.Equal(t, 403, entry.StatusCode)
	require.Equal(t, "key-id", entry.Extra["admin_key_id"])
	require.Equal(t, "审计身份", entry.Extra["admin_key_name"])
	data, err := json.Marshal(entry)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-secret")
	require.NotContains(t, string(data), "private-hash")
}

func TestScopedAdminKeyMissingDependenciesFailClosed(t *testing.T) {
	r := gin.New()
	r.Use(gin.HandlerFunc(NewAdminAuthMiddleware(nil, nil, nil, nil)))
	r.GET("/api/v1/admin/users", func(c *gin.Context) { t.Fatal("不应执行") })
	req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
	req.Header.Set("x-api-key", "adm_sc_invalid")
	w := httptest.NewRecorder()
	require.NotPanics(t, func() { r.ServeHTTP(w, req) })
	require.Equal(t, 401, w.Code)
}

func TestAdminFullAccessKeepsIdentityAndJWTBoundary(t *testing.T) {
	repo := &adminAuthKeyRepo{}
	settings := service.NewSettingService(nil, nil)
	settings.SetScopedAdminKeyRepository(repo)
	key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{Name: "兼容", Enabled: true, ConfirmFullAccess: true, Policy: adminaccess.Policy{FullAccess: true}}, 9)
	require.NoError(t, err)
	users := service.NewUserService(&stubUserRepo{getByID: func(context.Context, int64) (*service.User, error) {
		return &service.User{ID: 9, Role: service.RoleAdmin, Status: service.StatusActive}, nil
	}}, nil, nil, nil)
	r := gin.New()
	r.Use(gin.HandlerFunc(NewAdminAuthMiddleware(nil, users, settings, nil)))
	r.GET("/api/v1/admin/future", func(c *gin.Context) {
		require.NotNil(t, adminaccess.FromContext(c.Request.Context()))
		require.Nil(t, adminaccess.RestrictedFromContext(c.Request.Context()))
		require.Equal(t, service.AuditAuthMethodAdminAPIKey, c.GetString("auth_method"))
		require.True(t, c.GetBool(auditCtxKeySkip))
		c.Status(204)
	})
	r.POST("/api/v1/admin/settings/admin-api-keys", func(c *gin.Context) { t.Fatal("全权key不能管理密钥") })
	r.POST("/api/v1/admin/settings/admin-api-key/regenerate", func(c *gin.Context) { t.Fatal("全权key不能管理旧密钥") })
	r.GET("/api/v1/admin/payment/config", func(c *gin.Context) { c.Status(200) })
	r.GET("/api/v1/admin/interactive", func(c *gin.Context) {
		require.False(t, enforceStepUp(c, nil, nil, nil))
	})
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/api/v1/admin/future", 204},
		{"GET", "/api/v1/admin/payment/config", 200},
		{"POST", "/api/v1/admin/settings/admin-api-keys", 403},
		{"POST", "/api/v1/admin/settings/admin-api-key/regenerate", 403},
		{"GET", "/api/v1/admin/interactive", 403},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("x-api-key", key)
		r.ServeHTTP(w, req)
		require.Equal(t, tc.status, w.Code, w.Body.String())
	}
}
