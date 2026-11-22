package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGatewayRoutesAlphaSearchAliasesUseOpenAIHandler(t *testing.T) {
	for _, path := range []string{"/alpha/search", "/v1/alpha/search", "/backend-api/codex/alpha/search"} {
		t.Run(path, func(t *testing.T) {
			openAI := newGatewayRoutesTestRouterForPlatform(service.PlatformOpenAI)
			// The fixture has not supplied a user on the API key. The search
			// handler must reject early rather than use the normal Responses path.
			w := httptest.NewRecorder()
			openAI.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
			require.Equal(t, http.StatusUnauthorized, w.Code)
			require.Contains(t, w.Body.String(), "Invalid API key")

			w = httptest.NewRecorder()
			openAI.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path+"/extra", strings.NewReader(`{}`)))
			require.Equal(t, http.StatusNotFound, w.Code)
		})
	}
}
