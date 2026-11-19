package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIFailedRuleCommitPreventsHandlerFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &OpenAIGatewayHandler{}
	for name, fallback := range map[string]func(*gin.Context, bool) bool{
		"OpenAI":   h.ensureForwardErrorResponse,
		"Messages": h.ensureAnthropicErrorResponse,
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			const body = "data: {\"error\":{\"message\":\"mapped failure\"}}\n\n"
			c.Data(http.StatusOK, "text/event-stream", []byte(body))
			service.MarkResponseCommitted(c)
			require.False(t, fallback(c, true))
			require.Equal(t, body, rec.Body.String())
		})
	}
}
