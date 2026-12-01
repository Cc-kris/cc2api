package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokChatUsageFailoverExhaustion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for name, exhausted := range map[string]func(*gin.Context, *service.UpstreamFailoverError, bool){
		"openai chat":  (&OpenAIGatewayHandler{}).handleChatUsageFailoverExhausted,
		"gateway chat": (&GatewayHandler{}).handleCCFailoverExhausted,
	} {
		t.Run(name, func(t *testing.T) {
			err := &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway, Reason: service.GrokMissingUsageReason}
			for _, committed := range []bool{false, true} {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				if committed {
					c.Header("Content-Type", "text/event-stream")
					_, writeErr := c.Writer.WriteString("data: live content\n")
					require.NoError(t, writeErr)
				}
				// The writer can already be committed even when the request-level
				// streamStarted flag still reflects only concurrency keepalives.
				exhausted(c, err, false)
				payload := rec.Body.String()
				if committed {
					require.Equal(t, http.StatusOK, rec.Code)
					require.True(t, rec.Flushed)
					require.True(t, strings.HasPrefix(payload, "data: live content\n\nevent: error\ndata: "))
					payload = strings.TrimPrefix(payload, "data: live content\n\nevent: error\ndata: ")
				} else {
					require.Equal(t, http.StatusBadGateway, rec.Code)
				}
				require.Equal(t, "upstream_error", gjson.Get(payload, "error.type").String())
				require.Equal(t, string(service.GrokMissingUsageReason), gjson.Get(payload, "error.code").String())
			}
		})
	}
}

func TestGrokChatUsageErrorRequiresInternalTyped502(t *testing.T) {
	for _, err := range []*service.UpstreamFailoverError{
		nil,
		{StatusCode: http.StatusServiceUnavailable, Reason: service.GrokMissingUsageReason},
		{StatusCode: http.StatusServiceUnavailable, Reason: service.AntigravityCredentialRejectedReason},
		{StatusCode: http.StatusBadGateway, ResponseBody: []byte(`{"error":{"code":"grok_missing_usage"}}`)},
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		require.False(t, writeGrokMissingUsageChatError(c, err, false))
		require.False(t, c.Writer.Written())
	}
}
