package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Offline fixtures for Anthropic-upstream chat/responses compat streams:
// ping keepalives, clean EOF without a terminal event, and mid-stream read errors.
// All bodies are in-memory strings; no network is used.

const ac149PingStreamHead = `event: message_start
data: {"type":"message_start","message":{"id":"msg_ac149","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-6","usage":{"input_tokens":10,"output_tokens":1}}}

event: ping
data: {"type": "ping"}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}

`

func ac149CompatStream(payload string, readErr error) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"x-request-id": []string{"rid_ac149"}},
		Body:       &streamReadCloser{payload: []byte(payload), err: readErr},
	}
}

func TestAnthropicCompatStream_AC149PingKeepaliveAndEOFWithoutTerminal(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("chat_completions", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		result, err := (&GatewayService{}).handleCCStreamingFromAnthropic(
			ac149CompatStream(ac149PingStreamHead, nil), c, "claude-sonnet-4-6", "claude-sonnet-4-6", nil, time.Now(), true,
		)
		require.Error(t, err)
		require.Contains(t, err.Error(), "missing terminal event")
		require.NotNil(t, result, "observed input usage must survive a terminal-less EOF")
		require.Equal(t, 10, result.Usage.InputTokens)
		require.False(t, result.ClientDisconnect)

		body := rec.Body.String()
		require.Contains(t, body, ": ping\n\n", "ping keepalive is forwarded as an SSE comment")
		require.Contains(t, body, `"content":"partial"`)
		require.Contains(t, body, `"type":"stream_incomplete"`)
		require.NotContains(t, body, "[DONE]", "no completion marker for an incomplete stream")
	})

	t.Run("responses", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		result, err := (&GatewayService{}).handleResponsesStreamingResponse(
			ac149CompatStream(ac149PingStreamHead, nil), c, "claude-sonnet-4-6", "claude-sonnet-4-6", nil, time.Now(), apicompat.ResponsesClientToolMapping{},
		)
		require.Error(t, err)
		require.Contains(t, err.Error(), "missing terminal event")
		require.NotNil(t, result)
		require.Equal(t, 10, result.Usage.InputTokens)

		body := rec.Body.String()
		require.Contains(t, body, `"delta":"partial"`)
		require.Contains(t, body, "response.failed")
		require.NotContains(t, body, "response.completed", "EOF without terminal must not be finalized as success")
		require.NotContains(t, body, "ping", "ping is a keepalive and must not leak as a Responses event")
	})
}

func TestAnthropicCompatStream_AC149MidStreamReadErrorAfterPing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	readErr := errors.New("connection reset by peer")

	t.Run("chat_completions", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		result, err := (&GatewayService{}).handleCCStreamingFromAnthropic(
			ac149CompatStream(ac149PingStreamHead, readErr), c, "claude-sonnet-4-6", "claude-sonnet-4-6", nil, time.Now(), true,
		)
		require.Error(t, err)
		require.ErrorIs(t, err, readErr)
		require.NotNil(t, result, "observed input usage must survive a read error after output")
		require.Equal(t, 10, result.Usage.InputTokens)

		body := rec.Body.String()
		require.Contains(t, body, ": ping\n\n")
		require.Contains(t, body, `"type":"stream_read_error"`)
		require.NotContains(t, body, "[DONE]")
	})

	t.Run("responses", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		result, err := (&GatewayService{}).handleResponsesStreamingResponse(
			ac149CompatStream(ac149PingStreamHead, readErr), c, "claude-sonnet-4-6", "claude-sonnet-4-6", nil, time.Now(), apicompat.ResponsesClientToolMapping{},
		)
		require.Error(t, err)
		require.ErrorIs(t, err, readErr)
		require.NotNil(t, result)
		require.Equal(t, 10, result.Usage.InputTokens)

		body := rec.Body.String()
		require.Contains(t, body, `"delta":"partial"`)
		require.Contains(t, body, "response.failed")
		require.Contains(t, body, "stream_read_error")
		require.NotContains(t, body, "response.completed")
	})
}
