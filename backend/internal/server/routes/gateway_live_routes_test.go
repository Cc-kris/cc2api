//go:build unit

package routes

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRegisterGatewayRoutesMountsAllLiveEndpointsAndCodexSideband(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	groupID := int64(99)
	auth := middleware.APIKeyAuthMiddleware(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID:      1,
			UserID:  2,
			GroupID: &groupID,
			Group: &service.Group{
				ID:        groupID,
				Platform:  service.PlatformOpenAI,
				AllowLive: false,
			},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2, Concurrency: 1})
		c.Next()
	})
	h := &handler.Handlers{
		Gateway:       &handler.GatewayHandler{},
		OpenAIGateway: &handler.OpenAIGatewayHandler{},
		AsyncImage:    handler.NewAsyncImageHandler(nil, nil),
		SeedaceVideo:  &handler.SeedaceVideoHandler{},
	}
	RegisterGatewayRoutes(r, h, auth, nil, nil, nil, nil, &config.Config{
		Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize},
	})

	routesToCheck := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/v1/live", `{"sdp":"v=0\r\n","session":{"model":"gpt-live"}}`},
		{http.MethodGet, "/v1/live/call_abc", ""},
		{http.MethodPost, "/backend-api/codex/realtime/calls", `{"sdp":"v=0\r\n","session":{"model":"gpt-live"}}`},
		{http.MethodGet, "/backend-api/codex/call_abc", ""},
	}
	for _, tc := range routesToCheck {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusForbidden, w.Code, "%s %s should reach Live/LiveSideband and return 403 when allow_live=false", tc.method, tc.path)
		require.Contains(t, w.Body.String(), "Live is not enabled for this group")
	}
}

func TestRegisterGatewayRoutesNonOpenAIGroupLiveAndSidebandReturn404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	groupID := int64(100)
	auth := middleware.APIKeyAuthMiddleware(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID:      1,
			UserID:  2,
			GroupID: &groupID,
			Group: &service.Group{
				ID:        groupID,
				Platform:  service.PlatformAnthropic,
				AllowLive: false,
			},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2, Concurrency: 1})
		c.Next()
	})
	h := &handler.Handlers{
		Gateway:       &handler.GatewayHandler{},
		OpenAIGateway: &handler.OpenAIGatewayHandler{},
		AsyncImage:    handler.NewAsyncImageHandler(nil, nil),
		SeedaceVideo:  &handler.SeedaceVideoHandler{},
	}
	RegisterGatewayRoutes(r, h, auth, nil, nil, nil, nil, &config.Config{
		Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize},
	})

	routesToCheck := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/v1/live", `{"sdp":"v=0\r\n","session":{"model":"gpt-live"}}`},
		{http.MethodGet, "/v1/live/call_abc", ""},
		{http.MethodPost, "/backend-api/codex/realtime/calls", `{"sdp":"v=0\r\n","session":{"model":"gpt-live"}}`},
		{http.MethodGet, "/backend-api/codex/call_abc", ""},
	}
	for _, tc := range routesToCheck {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusNotFound, w.Code, "%s %s should return 404 for non-OpenAI group", tc.method, tc.path)
		require.Contains(t, w.Body.String(), "Live is not supported for this platform")
	}
}

func TestAdminGroupLiveCapabilityRoutePrecedesDynamicID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	admin := r.Group("/api/v1/admin")
	h := &handler.Handlers{
		Admin: &handler.AdminHandlers{
			Group: &adminhandler.GroupHandler{},
		},
	}
	registerGroupRoutes(admin, h)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/groups/live-capability", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"supported"`)
}
