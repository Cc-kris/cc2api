package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRegisterGrokOAuthRoutesDoesNotExposePasswordAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handlers := &handler.Handlers{Admin: &handler.AdminHandlers{
		GrokOAuth: adminhandler.NewGrokOAuthHandler(nil, nil, nil, nil),
	}}
	registerGrokOAuthRoutes(router.Group("/api/v1/admin"), handlers)

	const grok = "/api/v1/admin/grok"
	var hasAuthURL, hasSSOImport bool
	for _, route := range router.Routes() {
		require.NotEqual(t, grok+"/oauth/password", route.Path, "legacy password route must not be registered on any method")
		if route.Method == http.MethodPost {
			hasAuthURL = hasAuthURL || route.Path == grok+"/oauth/auth-url"
			hasSSOImport = hasSSOImport || route.Path == grok+"/sso-to-oauth"
		}
	}
	require.True(t, hasAuthURL)
	require.True(t, hasSSOImport)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, grok+"/oauth/capabilities", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, gjson.False, gjson.Get(rec.Body.String(), "data.password_enabled").Type)
}
