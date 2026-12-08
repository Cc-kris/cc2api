//go:build unit

package routes

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type scopedRouteKeys struct {
	service.ScopedAdminKeyRepository
	item *service.ScopedAdminKey
}

func (r *scopedRouteKeys) InsertScopedAdminKey(_ context.Context, k *service.ScopedAdminKey) error {
	copy := *k
	r.item = &copy
	return nil
}

func (r *scopedRouteKeys) GetScopedAdminKey(_ context.Context, id string) (*service.ScopedAdminKey, error) {
	if r.item == nil || r.item.ID != id {
		return nil, service.ErrScopedAdminKeyNotFound
	}
	copy := *r.item
	return &copy, nil
}

func (r *scopedRouteKeys) TouchScopedAdminKey(context.Context, string, string, time.Time, string, time.Time) error {
	return nil
}

type scopedRouteUsers struct {
	service.UserRepository
}

func (r *scopedRouteUsers) GetByID(_ context.Context, id int64) (*service.User, error) {
	return &service.User{ID: id, Role: service.RoleAdmin, Status: service.StatusActive, Email: "admin@example.com"}, nil
}

func (r *scopedRouteUsers) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

// TestAdminFullAccessRouteEnforcement covers V08-AC50:
// full-access scoped admin key is denied (403) on /admin/settings/admin-api-keys and
// /admin/settings/admin-api-key/regenerate, while allowed (200) on /admin/payment/config.
func TestAdminFullAccessRouteEnforcement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	keys := &scopedRouteKeys{}
	settings := service.NewSettingService(nil, nil)
	settings.SetScopedAdminKeyRepository(keys)
	key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{
		Name:              "完整管理",
		Enabled:           true,
		ConfirmFullAccess: true,
		Policy:            adminaccess.Policy{FullAccess: true},
	}, 9)
	require.NoError(t, err)

	auth := middleware.NewAdminAuthMiddleware(nil, service.NewUserService(&scopedRouteUsers{}, nil, nil, nil), settings, nil)
	r := gin.New()
	v1 := r.Group("/api/v1")
	RegisterAdminRoutes(
		v1,
		&handler.Handlers{Admin: &handler.AdminHandlers{Setting: adminhandler.NewSettingHandler(settings, nil, nil, nil, nil, nil, nil)}},
		auth,
		middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }),
		middleware.StepUpAuthMiddleware(func(c *gin.Context) { c.AbortWithStatus(403) }),
		nil,
	)
	// Register /api/v1/admin/payment/config behind the same adminAuth middleware.
	paymentAdmin := v1.Group("/admin/payment")
	paymentAdmin.Use(gin.HandlerFunc(auth))
	paymentAdmin.GET("/config", func(c *gin.Context) {
		c.JSON(200, gin.H{"ok": true})
	})

	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/api/v1/admin/settings/admin-api-keys", 403},
		{"POST", "/api/v1/admin/settings/admin-api-keys", 403},
		{"POST", "/api/v1/admin/settings/admin-api-key/regenerate", 403},
		{"GET", "/api/v1/admin/payment/config", 200},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("x-api-key", key)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, tc.status, w.Code, tc.method+" "+tc.path+": "+w.Body.String())
	}
}

func TestAdminFullAccessCreationRequiresHTTPConfirmation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"name":"兼容","enabled":true,"policy":{"full_access":true}}`, 400},
		{`{"name":"兼容","enabled":true,"policy":{"full_access":true},"confirm_full_access":"true"}`, 400},
		{`{"name":"兼容","enabled":true,"policy":{"full_access":true},"confirm_full_access":true}`, 200},
	} {
		keys := &scopedRouteKeys{}
		settings := service.NewSettingService(nil, nil)
		settings.SetScopedAdminKeyRepository(keys)
		r := gin.New()
		auth := middleware.AdminAuthMiddleware(func(c *gin.Context) {
			c.Set("auth_method", service.AuditAuthMethodJWT)
			c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9})
			c.Next()
		})
		RegisterAdminRoutes(
			r.Group("/api/v1"),
			&handler.Handlers{Admin: &handler.AdminHandlers{Setting: adminhandler.NewSettingHandler(settings, nil, nil, nil, nil, nil, nil)}},
			auth,
			middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }),
			middleware.StepUpAuthMiddleware(func(c *gin.Context) { c.Next() }),
			nil,
		)
		req := httptest.NewRequest("POST", "/api/v1/admin/settings/admin-api-keys", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, tc.status, w.Code, w.Body.String())
		if tc.status == 400 {
			require.Nil(t, keys.item)
		} else {
			require.True(t, keys.item.Policy.FullAccess)
			require.False(t, keys.item.ConfirmFullAccess)
			require.NotContains(t, w.Body.String(), "confirm_full_access")
		}
	}
}
