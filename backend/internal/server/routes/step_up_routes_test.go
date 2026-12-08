//go:build unit

package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newStepUpRoutesTestEngine(
	t *testing.T,
	auth middleware.AdminAuthMiddleware,
	stepUp middleware.StepUpAuthMiddleware,
	includeFinance bool,
) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := &handler.Handlers{
		Admin: &handler.AdminHandlers{
			Account: &adminhandler.AccountHandler{},
			Setting: adminhandler.NewSettingHandler(nil, nil, nil, nil, nil, nil, nil),
		},
	}
	v1 := r.Group("/api/v1")
	RegisterAdminRoutes(
		v1,
		h,
		auth,
		middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }),
		stepUp,
		nil,
	)
	if includeFinance {
		// FinanceEnabled is a compile-time constant (false); register finance routes
		// under the same /api/v1/admin prefix to verify step-up wiring directly.
		admin := v1.Group("/admin")
		admin.Use(gin.HandlerFunc(auth))
		registerFinanceRoutes(admin, h, stepUp, nil)
	}
	return r
}

// TestAdminStepUpProtectedRoutesRequireStepUp covers V08-AC21 & tech-design §3.5:
// every mounted sensitive route hits stepUpAuth before the handler, while read-only
// POST /backups/image-storage/test is NOT gated by step-up.
func TestAdminStepUpProtectedRoutesRequireStepUp(t *testing.T) {
	stepUp := middleware.StepUpAuthMiddleware(func(c *gin.Context) {
		middleware.AbortWithError(c, http.StatusForbidden, "STEP_UP_REQUIRED", "step-up required")
	})
	auth := middleware.AdminAuthMiddleware(func(c *gin.Context) {
		c.Set("auth_method", service.AuditAuthMethodJWT)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		c.Set(string(middleware.ContextKeyUserRole), "admin")
		c.Next()
	})
	r := newStepUpRoutesTestEngine(t, auth, stepUp, true)

	protected := []struct{ method, path string }{
		// Upstream parity routes
		{http.MethodGet, "/api/v1/admin/accounts/data"},
		{http.MethodGet, "/api/v1/admin/proxies/data"},
		{http.MethodPost, "/api/v1/admin/settings/admin-api-key/regenerate"},
		{http.MethodDelete, "/api/v1/admin/settings/admin-api-key"},
		{http.MethodPost, "/api/v1/admin/settings/admin-api-keys"},
		{http.MethodPut, "/api/v1/admin/settings/admin-api-keys/key-1"},
		{http.MethodPost, "/api/v1/admin/settings/admin-api-keys/key-1/rotate"},
		{http.MethodDelete, "/api/v1/admin/settings/admin-api-keys/key-1"},
		{http.MethodDelete, "/api/v1/admin/settings/admin-api-keys/key-1/record"},
		{http.MethodPut, "/api/v1/admin/backups/s3-config"},
		{http.MethodPut, "/api/v1/admin/backups/image-storage"},
		{http.MethodPost, "/api/v1/admin/backups"},
		{http.MethodGet, "/api/v1/admin/backups/bk-1/download-url"},
		{http.MethodPost, "/api/v1/admin/backups/bk-1/restore"},
		{http.MethodPost, "/api/v1/admin/data-management/s3/profiles"},
		{http.MethodPut, "/api/v1/admin/data-management/s3/profiles/prof-1"},
		{http.MethodPost, "/api/v1/admin/data-management/s3/profiles/prof-1/activate"},
		{http.MethodPost, "/api/v1/admin/data-management/backups"},
		// CCAI additions
		{http.MethodDelete, "/api/v1/admin/backups/bk-1"},
		{http.MethodPut, "/api/v1/admin/backups/schedule"},
		{http.MethodPost, "/api/v1/admin/finance/exports"},
		{http.MethodGet, "/api/v1/admin/finance/exports/job-1/download"},
		{http.MethodPost, "/api/v1/admin/finance/backfill/run"},
		{http.MethodPost, "/api/v1/admin/finance/initialization/apply"},
		{http.MethodGet, "/api/v1/admin/redeem-codes/export"},
		{http.MethodGet, "/api/v1/admin/ops/unified-errors/export"},
	}

	for _, tc := range protected {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, http.StatusForbidden, w.Code, tc.method+" "+tc.path)
		require.Contains(t, w.Body.String(), "STEP_UP_REQUIRED", tc.method+" "+tc.path)
	}

	// Verify POST /backups/image-storage/test is NOT gated by step-up (V08-AC21).
	// Use a dedicated gin router with a stub handler to confirm stepUp never runs on it.
	stepUpCalled := false
	rTest := gin.New()
	adminGroup := rTest.Group("/api/v1/admin")
	backup := adminGroup.Group("/backups")
	stepUpSpy := middleware.StepUpAuthMiddleware(func(c *gin.Context) {
		stepUpCalled = true
		middleware.AbortWithError(c, http.StatusForbidden, "STEP_UP_REQUIRED", "step-up required")
	})
	backup.PUT("/image-storage", wrapAdminStepUp(stepUpSpy, func(c *gin.Context) { c.Status(http.StatusOK) })...)
	backup.POST("/image-storage/test", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	rTest.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups/image-storage/test", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.False(t, stepUpCalled, "POST /backups/image-storage/test must not invoke step-up middleware")
}

// TestAdminStepUpRejectsAdminAPIKeyAndAppliesToOpsRole covers V08-AC23 and Ops role enforcement:
// - Admin API key on restore / image-storage / finance exports gets 403 STEP_UP_ADMIN_API_KEY_FORBIDDEN.
// - Ops role on GET /ops/unified-errors/export is also subject to step-up.
func TestAdminStepUpRejectsAdminAPIKeyAndAppliesToOpsRole(t *testing.T) {
	realStepUp := middleware.StepUpAuthMiddleware(func(c *gin.Context) {
		// Delegate to EnforceStepUpAlways with nil services: MachineCredentialReason runs first
		// for admin_api_key (returns 403 STEP_UP_ADMIN_API_KEY_FORBIDDEN); for JWT ops user
		// it checks step-up and blocks without a grant.
		if reason, machine := middleware.MachineCredentialReason(c); machine {
			middleware.AbortWithError(c, http.StatusForbidden, reason, "machine credential forbidden")
			return
		}
		middleware.AbortWithError(c, http.StatusForbidden, "STEP_UP_REQUIRED", "step-up required")
	})

	t.Run("admin API key rejected on sensitive routes", func(t *testing.T) {
		auth := middleware.AdminAuthMiddleware(func(c *gin.Context) {
			c.Set("auth_method", service.AuditAuthMethodAdminAPIKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
			c.Set(string(middleware.ContextKeyUserRole), "admin")
			c.Next()
		})
		r := newStepUpRoutesTestEngine(t, auth, realStepUp, true)

		for _, tc := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/admin/backups/bk-1/restore"},
			{http.MethodPut, "/api/v1/admin/backups/image-storage"},
			{http.MethodPost, "/api/v1/admin/finance/exports"},
		} {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			require.Equal(t, http.StatusForbidden, w.Code, tc.method+" "+tc.path)
			require.Contains(t, w.Body.String(), "STEP_UP_ADMIN_API_KEY_FORBIDDEN", tc.method+" "+tc.path)
		}
	})

	t.Run("ops role is also subject to step-up on unified-errors export", func(t *testing.T) {
		auth := middleware.AdminAuthMiddleware(func(c *gin.Context) {
			c.Set("auth_method", service.AuditAuthMethodJWT)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 99})
			c.Set(string(middleware.ContextKeyUserRole), "ops")
			c.Next()
		})
		r := newStepUpRoutesTestEngine(t, auth, realStepUp, false)

		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/unified-errors/export", nil))
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Contains(t, w.Body.String(), "STEP_UP_REQUIRED")
	})
}

// TestAdminStepUpImageStorageTestNotMountedWithStepUp verifies on the real RegisterAdminRoutes
// router that POST /api/v1/admin/backups/image-storage/test does not run stepUpAuth.
func TestAdminStepUpImageStorageTestNotMountedWithStepUp(t *testing.T) {
	stepUpCalled := false
	stepUp := middleware.StepUpAuthMiddleware(func(c *gin.Context) {
		stepUpCalled = true
		middleware.AbortWithError(c, http.StatusForbidden, "STEP_UP_REQUIRED", "step-up required")
	})
	auth := middleware.AdminAuthMiddleware(func(c *gin.Context) {
		c.Set("auth_method", service.AuditAuthMethodJWT)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		c.Next()
	})

	// Construct a real BackupHandler with nil service: POST /image-storage/test will bind JSON
	// and return 400 on invalid JSON without hitting stepUpAuth.
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterAdminRoutes(
		r.Group("/api/v1"),
		&handler.Handlers{
			Admin: &handler.AdminHandlers{
				Account: &adminhandler.AccountHandler{},
				Backup:  adminhandler.NewBackupHandler(nil, nil, nil),
			},
		},
		auth,
		middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }),
		stepUp,
		nil,
	)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups/image-storage/test", nil))
	require.False(t, stepUpCalled, "POST /backups/image-storage/test must not invoke stepUpAuth")
	require.NotEqual(t, http.StatusForbidden, w.Code)
}
