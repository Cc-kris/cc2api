package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGatewayRoutesEmbeddingsOnlyOpenAIGroupsReachHandler(t *testing.T) {
	const notSupported = "Embeddings API is not supported for this platform"

	for _, platform := range []string{service.PlatformAnthropic, service.PlatformGrok, service.PlatformKimi, service.PlatformDeepSeek} {
		t.Run(platform, func(t *testing.T) {
			router := newGatewayRoutesTestRouterForPlatform(platform)
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"text-embedding-3-small","input":"hi"}`))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusNotFound, w.Code)
			require.Contains(t, w.Body.String(), notSupported)
		})
	}

	t.Run(service.PlatformOpenAI, func(t *testing.T) {
		router := newGatewayRoutesTestRouterForPlatform(service.PlatformOpenAI)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"text-embedding-3-small","input":"hi"}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		// The fixture has no user dependencies, so the handler is reached and
		// fails at its dependency guard instead of returning the 404 above.
		require.NotEqual(t, http.StatusNotFound, w.Code)
		require.NotContains(t, w.Body.String(), notSupported)
	})
}
