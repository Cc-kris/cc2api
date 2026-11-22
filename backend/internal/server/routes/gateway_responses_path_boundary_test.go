package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGatewayRoutesResponsesOnlyMatchCompletePathSegment(t *testing.T) {
	router := newGatewayRoutesTestRouter()
	for _, prefix := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses"} {
		for _, suffix := range []string{"", "/compact"} {
			for _, lookalike := range []string{"", "-fake"} {
				path := prefix + lookalike + suffix
				t.Run(path, func(t *testing.T) {
					req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gpt-5"}`))
					req.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					router.ServeHTTP(w, req)
					if lookalike != "" {
						require.Equal(t, http.StatusNotFound, w.Code)
						require.Equal(t, "404 page not found", w.Body.String())
						return
					}
					// Missing dependencies deliberately stop the real handler before any dispatch.
					require.Equal(t, http.StatusServiceUnavailable, w.Code)
					require.JSONEq(t, `{"error":{"type":"api_error","message":"Service temporarily unavailable"}}`, w.Body.String())
				})
			}
		}
	}
}
