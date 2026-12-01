package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const grokAdminPrefix = "/api/v1/admin/grok"

func newGrokOAuthTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handlers := &handler.Handlers{Admin: &handler.AdminHandlers{
		GrokOAuth: adminhandler.NewGrokOAuthHandler(nil, nil, nil, nil),
	}}
	registerGrokOAuthRoutes(router.Group("/api/v1/admin"), handlers)
	return router
}

func TestRegisterGrokOAuthRoutesDoesNotExposePasswordAuthentication(t *testing.T) {
	router := newGrokOAuthTestRouter()

	var hasAuthURL, hasSSOImport bool
	for _, route := range router.Routes() {
		require.NotEqual(t, grokAdminPrefix+"/oauth/password", route.Path, "legacy password route must not be registered on any method")
		if route.Method == http.MethodPost {
			hasAuthURL = hasAuthURL || route.Path == grokAdminPrefix+"/oauth/auth-url"
			hasSSOImport = hasSSOImport || route.Path == grokAdminPrefix+"/sso-to-oauth"
		}
	}
	require.True(t, hasAuthURL)
	require.True(t, hasSSOImport)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, grokAdminPrefix+"/oauth/capabilities", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, gjson.False, gjson.Get(rec.Body.String(), "data.password_enabled").Type)
}

// TestGrokOAuthLegacyPasswordRouteReturns404 keeps the already-disabled password
// flow safe: the route is gone for every verb, so requests land on the router's
// plain 404 and never reach a handler that could echo the submitted secret.
func TestGrokOAuthLegacyPasswordRouteReturns404(t *testing.T) {
	router := newGrokOAuthTestRouter()

	const submittedEmail = "fixture-user@example.test"
	const submittedPassword = "fixture-password-do-not-echo"
	payload := `{"email":"` + submittedEmail + `","password":"` + submittedPassword + `"}`

	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(method, grokAdminPrefix+"/oauth/password", strings.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusNotFound, rec.Code)
			body := rec.Body.String()
			require.NotContains(t, body, submittedPassword)
			require.NotContains(t, body, submittedEmail)
			require.NotContains(t, body, "password_enabled")
		})
	}
}

// TestGrokOAuthCapabilitiesKeepPasswordDisabled pins that the capability answer
// is a constant, not an environment switch: it must stay false for the default
// configuration and for every override an operator might set.
func TestGrokOAuthCapabilitiesKeepPasswordDisabled(t *testing.T) {
	envCases := []map[string]string{
		{},
		{"XAI_ALLOW_UNSAFE_URL_OVERRIDES": "true"},
		{"XAI_OAUTH_TOKEN_URL": "https://auth.x.ai/oauth2/token"},
		{"GROK_OAUTH_PASSWORD_ENABLED": "true"},
		{"FEATURE_GROK_PASSWORD_LOGIN": "true"},
		{"GROK_PASSWORD_AUTH_ENABLED": "1"},
	}
	for _, env := range envCases {
		router := newGrokOAuthTestRouter()
		for key, value := range env {
			t.Setenv(key, value)
		}

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, grokAdminPrefix+"/oauth/capabilities", nil))
		require.Equal(t, http.StatusOK, rec.Code, "env %v", env)

		var envelope struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope), "env %v", env)
		require.Equal(t, map[string]any{"password_enabled": false}, envelope.Data,
			"capabilities must expose only password_enabled=false, env %v", env)
	}
}
