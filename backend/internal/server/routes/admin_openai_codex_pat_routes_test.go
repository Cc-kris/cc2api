//go:build unit

package routes

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRegisterOpenAIOAuthRoutesExposesCodexPATCreateAsPostOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handlers := &handler.Handlers{Admin: &handler.AdminHandlers{
		OpenAIOAuth: adminhandler.NewOpenAIOAuthHandler(nil, nil, nil, nil),
	}}
	registerOpenAIOAuthRoutes(router.Group("/api/v1/admin"), handlers)

	const path = "/api/v1/admin/openai/create-from-codex-pat"
	found := map[string]bool{}
	for _, route := range router.Routes() {
		if route.Path == path {
			found[route.Method] = true
		}
	}
	require.True(t, found[http.MethodPost], "POST %s not registered", path)
	require.False(t, found[http.MethodGet], "unexpected GET on %s", path)
	require.False(t, found[http.MethodPut], "unexpected PUT on %s", path)
}
