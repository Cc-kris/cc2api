//go:build unit

package routes

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCustomAdminKeyModelPreviewFullAccessOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const path = "/api/v1/admin/accounts/models/sync-upstream-preview"
	require.Equal(t, "POST "+path, adminaccess.ModelPreviewRoute)
	for _, full := range []bool{false, true} {
		policy := adminaccess.Policy{FullAccess: full}
		if !full {
			policy.Rules = []adminaccess.Rule{{Permissions: []string{"accounts.read", "accounts.create", "accounts.credentials", "accounts.models.write", "accounts.network"}, GroupIDs: []int64{1}, AccountTypes: []string{"apikey"}}}
		}
		settings := service.NewSettingService(nil, nil)
		settings.SetScopedAdminKeyRepository(&scopedRouteKeys{})
		key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{Name: "preview", Enabled: true, ConfirmFullAccess: full, Policy: policy}, 9)
		require.NoError(t, err)
		auth := middleware.NewAdminAuthMiddleware(nil, service.NewUserService(&scopedRouteUsers{}, nil, nil, nil), settings, nil)
		r := gin.New()
		admin := r.Group("/api/v1/admin")
		account := &adminhandler.AccountHandler{}
		entered := false
		admin.Use(gin.HandlerFunc(auth), func(c *gin.Context) { entered = true; c.Next() }, account.ScopedAdminKeyAccounts)
		registerAccountRoutes(admin, &handler.Handlers{Admin: &handler.AdminHandlers{Account: account}}, nil)
		req := httptest.NewRequest("POST", path, strings.NewReader(`{"platform":"openai","type":"oauth","api_key":"secret-test"}`))
		req.Header.Set("x-api-key", key)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, full, entered)
		require.NotContains(t, w.Body.String(), "secret-test")
		if full {
			// Only full access reaches the real handler's pre-network validation.
			require.Equal(t, 400, w.Code)
			require.Contains(t, w.Body.String(), `"reason":"unsupported"`)
		} else {
			require.Equal(t, 403, w.Code)
			require.Contains(t, w.Body.String(), `"code":"FORBIDDEN"`)
		}
	}
}
