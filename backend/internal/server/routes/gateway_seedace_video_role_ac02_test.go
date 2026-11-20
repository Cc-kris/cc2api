package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestV06AC02SeedaceAndGrokVideoRoutesRejectCrossPlatformRequests(t *testing.T) {
	const (
		seedacePath          = "/v1/video/generations"
		grokPath             = "/v1/videos/generations"
		seedaceBody          = `{"model":"seedance-2.0-720","duration":4}`
		grokBody             = `{"model":"grok-imagine-video","prompt":"fixture"}`
		seedacePlatformError = `{"error":{"type":"not_found_error","message":"Video API is not supported for this platform"}}`
		grokPlatformError    = `{"error":{"type":"not_found_error","message":"Videos API is not supported for this platform"}}`
	)
	for _, tc := range []struct {
		name, platform, method, path, body, wantError string
	}{
		{"seedace_on_grok_create", service.PlatformSeedace, http.MethodPost, grokPath, grokBody, grokPlatformError},
		{"seedace_on_grok_poll", service.PlatformSeedace, http.MethodGet, grokPath + "/fixture-task", "", grokPlatformError},
		{"grok_on_seedace_create", service.PlatformGrok, http.MethodPost, seedacePath, seedaceBody, seedacePlatformError},
		{"grok_on_seedace_poll", service.PlatformGrok, http.MethodGet, seedacePath + "/fixture-task", "", seedacePlatformError},
		{"openai_on_seedace_create", service.PlatformOpenAI, http.MethodPost, seedacePath, seedaceBody, seedacePlatformError},
		{"openai_on_seedace_poll", service.PlatformOpenAI, http.MethodGet, seedacePath + "/fixture-task", "", seedacePlatformError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Neither relay is configured. The registered route must reject the
			// platform before the handler, not return a dependency error or Gin's default 404.
			router := newGatewayRoutesTestRouterForPlatform(tc.platform)
			var req *http.Request
			if tc.body != "" {
				req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
			} else {
				req = httptest.NewRequest(tc.method, tc.path, nil)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
			require.JSONEq(t, tc.wantError, w.Body.String())
		})
	}
}
