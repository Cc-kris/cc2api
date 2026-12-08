//go:build unit

package routes

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRegisterSettingsRoutesExposesDedicatedBreakerGetAndPut(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	svc := service.NewSettingService(nil, &config.Config{})
	handlers := &handler.Handlers{Admin: &handler.AdminHandlers{
		Setting: adminhandler.NewSettingHandler(svc, nil, nil, nil, nil, nil, nil),
	}}
	registerSettingsRoutes(router.Group("/api/v1/admin"), handlers, nil)

	const path = "/api/v1/admin/settings/openai-apikey-health-breaker"
	found := map[string]bool{}
	for _, route := range router.Routes() {
		if route.Path == path {
			found[route.Method] = true
		}
	}
	require.True(t, found[http.MethodGet], "GET %s not registered", path)
	require.True(t, found[http.MethodPut], "PUT %s not registered", path)
	require.False(t, found[http.MethodPost], "unexpected POST on %s", path)
}
