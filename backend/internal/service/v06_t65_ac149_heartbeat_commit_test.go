package service

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAnthropicCompatStream_AC149HeartbeatOnlyReadErrorPreservesObservedInput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const heartbeatOnly = `event: message_start
data: {"type":"message_start","message":{"id":"msg_v06_t65","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-6","usage":{"input_tokens":13,"output_tokens":1}}}

event: ping
data: {"type": "ping"}

`
	const model = "claude-sonnet-4-6"
	readErr := errors.New("connection reset by peer")

	t.Run("chat_completions", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		result, err := (&GatewayService{}).handleCCStreamingFromAnthropic(
			ac149CompatStream(heartbeatOnly, readErr), c, model, model, nil, time.Now(), true,
		)
		require.ErrorIs(t, err, readErr)
		require.NotNil(t, result)
		require.Equal(t, 13, result.Usage.InputTokens)
		require.False(t, result.ClientDisconnect)
		require.Contains(t, rec.Body.String(), ": ping\n\n")
		require.Contains(t, rec.Body.String(), `"type":"stream_read_error"`)
		require.NotContains(t, rec.Body.String(), "[DONE]")
	})

	t.Run("responses", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		result, err := (&GatewayService{}).handleResponsesStreamingResponse(
			ac149CompatStream(heartbeatOnly, readErr), c, model, model, nil, time.Now(), apicompat.ResponsesClientToolMapping{},
		)
		require.ErrorIs(t, err, readErr)
		require.NotNil(t, result)
		require.Equal(t, 13, result.Usage.InputTokens)
		require.Contains(t, rec.Body.String(), "response.failed")
		require.Contains(t, rec.Body.String(), "stream_read_error")
		require.NotContains(t, rec.Body.String(), "response.completed")
		require.NotContains(t, rec.Body.String(), "ping")
	})
}
