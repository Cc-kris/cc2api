//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type legacyAdminUserRepoStub struct {
	service.UserRepository
	admin *service.User
}

func (r *legacyAdminUserRepoStub) GetFirstAdmin(_ context.Context) (*service.User, error) {
	return r.admin, nil
}

func newLegacySwitchTestRouter(
	settingValues map[string]string,
	withAuditMiddleware bool,
) (*gin.Engine, *auditLogRepoStub, *service.AuditLogService, *service.SettingService) {
	gin.SetMode(gin.TestMode)

	settingRepo := &sessionBindingSettingRepoStub{values: settingValues}
	settingSvc := service.NewSettingService(settingRepo, &config.Config{})
	userSvc := service.NewUserService(&legacyAdminUserRepoStub{
		admin: &service.User{
			ID:          1,
			Email:       "admin@example.com",
			Role:        service.RoleAdmin,
			Status:      service.StatusActive,
			Concurrency: 10,
		},
	}, nil, nil, nil)

	auditSvc, auditRepo := newTestAuditService()

	r := gin.New()
	r.Use(gin.HandlerFunc(NewAdminAuthMiddleware(nil, userSvc, settingSvc, auditSvc)))
	if withAuditMiddleware {
		r.Use(gin.HandlerFunc(NewAuditLogMiddleware(auditSvc)))
	}
	r.GET("/api/v1/admin/groups", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"auth_method": c.GetString("auth_method"),
		})
	})
	r.POST("/api/v1/admin/groups", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"auth_method": c.GetString("auth_method"),
		})
	})
	r.GET("/api/v1/admin/settings/admin-api-key", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	r.POST("/api/v1/admin/settings/admin-api-key/regenerate", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	r.POST("/api/v1/admin/sensitive-op", gin.HandlerFunc(NewStepUpAuthMiddleware(nil, userSvc, settingSvc)), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	return r, auditRepo, auditSvc, settingSvc
}

// TestLegacyAdminAPIKeySwitchEnabled covers V08-AC54:
// When admin_api_key_legacy_enabled is true (or unset, defaulting to true),
// a legacy admin-... key can call GET /api/v1/admin/groups (200) with
// auth_method=admin_api_key_legacy and an audit entry containing extra.legacy=true,
// while key management endpoints under /settings/admin-api-key return 403.
func TestLegacyAdminAPIKeySwitchEnabled(t *testing.T) {
	const legacyKey = "admin-0123456789abcdef0123456789abcdef"

	for _, tc := range []struct {
		name   string
		values map[string]string
	}{
		{
			name: "default unset (true)",
			values: map[string]string{
				service.SettingKeyAdminAPIKey: legacyKey,
			},
		},
		{
			name: "explicitly true",
			values: map[string]string{
				service.SettingKeyAdminAPIKey:              legacyKey,
				service.SettingKeyAdminAPIKeyLegacyEnabled: "true",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, auditRepo, auditSvc, _ := newLegacySwitchTestRouter(tc.values, true)

			// 1. GET /api/v1/admin/groups -> 200 with auth_method=admin_api_key_legacy
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/groups", nil)
			req.Header.Set("x-api-key", legacyKey)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			require.Contains(t, w.Body.String(), service.AuditAuthMethodAdminAPIKeyLegacy)

			// 2. POST /api/v1/admin/groups -> 200 and only 1 audit log (SkipAudit prevents duplicate)
			postReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups", nil)
			postReq.Header.Set("x-api-key", legacyKey)
			postW := httptest.NewRecorder()
			r.ServeHTTP(postW, postReq)
			require.Equal(t, http.StatusOK, postW.Code)

			// 3. Key management endpoints -> 403
			for _, km := range []struct{ method, path string }{
				{http.MethodGet, "/api/v1/admin/settings/admin-api-key"},
				{http.MethodPost, "/api/v1/admin/settings/admin-api-key/regenerate"},
			} {
				kmReq := httptest.NewRequest(km.method, km.path, nil)
				kmReq.Header.Set("x-api-key", legacyKey)
				kmW := httptest.NewRecorder()
				r.ServeHTTP(kmW, kmReq)
				require.Equal(t, http.StatusForbidden, kmW.Code, km.path)
			}

			auditSvc.Stop()
			logs := auditRepo.snapshot()
			// Expect 2 legacy request audit entries (GET + POST) + 2 key_management_forbidden entries
			require.Len(t, logs, 4)

			getEntry := logs[0]
			require.Equal(t, service.AuditAuthMethodAdminAPIKeyLegacy, getEntry.AuthMethod)
			require.Equal(t, "admin.api_key.request", getEntry.Action)
			require.Equal(t, http.MethodGet, getEntry.Method)
			require.Equal(t, "/api/v1/admin/groups", getEntry.Path)
			require.Equal(t, http.StatusOK, getEntry.StatusCode)
			require.Equal(t, true, getEntry.Extra["legacy"])
			require.NotNil(t, getEntry.ActorUserID)
			require.Equal(t, int64(1), *getEntry.ActorUserID)
			require.Equal(t, "admin@example.com", getEntry.ActorEmail)
			require.Equal(t, service.RoleAdmin, getEntry.ActorRole)

			postEntry := logs[1]
			require.Equal(t, service.AuditAuthMethodAdminAPIKeyLegacy, postEntry.AuthMethod)
			require.Equal(t, "admin.api_key.request", postEntry.Action)
			require.Equal(t, http.MethodPost, postEntry.Method)
			require.Equal(t, true, postEntry.Extra["legacy"])
		})
	}
}

// TestLegacyAdminAPIKeySwitchDisabled covers V08-AC55:
// When admin_api_key_legacy_enabled is false, a valid legacy admin key must receive
// 401 INVALID_ADMIN_KEY with the exact same response as an invalid key.
func TestLegacyAdminAPIKeySwitchDisabled(t *testing.T) {
	const legacyKey = "admin-0123456789abcdef0123456789abcdef"

	r, auditRepo, auditSvc, _ := newLegacySwitchTestRouter(map[string]string{
		service.SettingKeyAdminAPIKey:              legacyKey,
		service.SettingKeyAdminAPIKeyLegacyEnabled: "false",
	}, false)

	// Valid legacy key while switch is off
	validReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/groups", nil)
	validReq.Header.Set("x-api-key", legacyKey)
	validW := httptest.NewRecorder()
	r.ServeHTTP(validW, validReq)

	// Wrong key for comparison
	wrongReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/groups", nil)
	wrongReq.Header.Set("x-api-key", "admin-wrong-key")
	wrongW := httptest.NewRecorder()
	r.ServeHTTP(wrongW, wrongReq)

	require.Equal(t, http.StatusUnauthorized, validW.Code)
	require.Contains(t, validW.Body.String(), "INVALID_ADMIN_KEY")
	require.Equal(t, wrongW.Code, validW.Code)
	require.Equal(t, wrongW.Body.String(), validW.Body.String())

	// Even /settings/admin-api-key returns 401 INVALID_ADMIN_KEY when legacy is disabled
	kmReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/admin-api-key", nil)
	kmReq.Header.Set("x-api-key", legacyKey)
	kmW := httptest.NewRecorder()
	r.ServeHTTP(kmW, kmReq)
	require.Equal(t, http.StatusUnauthorized, kmW.Code)
	require.Equal(t, wrongW.Body.String(), kmW.Body.String())

	auditSvc.Stop()
	require.Empty(t, auditRepo.snapshot())
}

// TestLegacyAdminAPIKeyRejectedByStepUp verifies that when step_up_enabled is true,
// a legacy admin API key is rejected by MachineCredentialReason on step-up protected routes.
func TestLegacyAdminAPIKeyRejectedByStepUp(t *testing.T) {
	const legacyKey = "admin-0123456789abcdef0123456789abcdef"

	// Unit check on MachineCredentialReason directly
	c, _ := newStepUpTestContext(t)
	c.Set("auth_method", service.AuditAuthMethodAdminAPIKeyLegacy)
	reason, machine := MachineCredentialReason(c)
	require.True(t, machine)
	require.Equal(t, "STEP_UP_ADMIN_API_KEY_FORBIDDEN", reason)

	// End-to-end middleware chain with step_up_enabled=true
	r, auditRepo, auditSvc, _ := newLegacySwitchTestRouter(map[string]string{
		service.SettingKeyAdminAPIKey:              legacyKey,
		service.SettingKeyAdminAPIKeyLegacyEnabled: "true",
		service.SettingKeyStepUpEnabled:            "true",
	}, false)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/sensitive-op", nil)
	req.Header.Set("x-api-key", legacyKey)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), "STEP_UP_ADMIN_API_KEY_FORBIDDEN")

	auditSvc.Stop()
	logs := auditRepo.snapshot()
	require.Len(t, logs, 1)
	require.Equal(t, service.AuditAuthMethodAdminAPIKeyLegacy, logs[0].AuthMethod)
	require.Equal(t, http.StatusForbidden, logs[0].StatusCode)
	require.Equal(t, true, logs[0].Extra["legacy"])
}
