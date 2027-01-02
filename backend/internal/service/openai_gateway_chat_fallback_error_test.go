package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAnthropicChatFallback_MalformedFirstEventDoesNotCommitSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	resp := &http.Response{
		Header: http.Header{},
		Body:   io.NopCloser(strings.NewReader("data: not-json\\n\\n")),
	}

	result, err := (&OpenAIGatewayService{}).handleAnthropicFromRawChatCompletionsStream(
		resp, c, "claude-test", "claude-test", "provider-model", time.Now(),
	)

	require.ErrorContains(t, err, "parse chat completions stream event")
	require.Nil(t, result)
	require.False(t, c.Writer.Written(), "the handler must retain the ability to return a non-200 error")
	require.Empty(t, c.Writer.Header().Get("Content-Type"), "do not leak SSE headers into the JSON error response")
	require.Empty(t, w.Body.String())
}

func TestResponsesChatFallback_MalformedEventDoesNotFinalizeSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	resp := &http.Response{
		Header: http.Header{},
		Body:   io.NopCloser(strings.NewReader("data: not-json\\n\\n")),
	}

	_, err := (&OpenAIGatewayService{}).streamChatCompletionsAsResponses(
		c, resp, "gpt-test", "gpt-test", "provider-model", nil, nil, time.Now(), openAIResponsesChatToolMapping{},
	)

	require.ErrorContains(t, err, "parse chat completions stream event")
	require.False(t, c.Writer.Written(), "the handler must retain the ability to return an error")
	require.NotContains(t, w.Body.String(), "response.completed")
	require.NotContains(t, w.Body.String(), "data: [DONE]")
}

func TestChatFallbackTruncatedEOFNeverSynthesizesTerminal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	partial := "data: {\"id\":\"chatcmpl_trunc\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n"

	t.Run("responses_chat_fallback", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		resp := &http.Response{
			Header: http.Header{},
			Body:   io.NopCloser(strings.NewReader(partial)),
		}

		_, err := (&OpenAIGatewayService{}).streamChatCompletionsAsResponses(
			c, resp, "gpt-test", "gpt-test", "provider-model", nil, nil, time.Now(), openAIResponsesChatToolMapping{},
		)
		require.ErrorContains(t, err, "missing terminal event")
		require.NotContains(t, w.Body.String(), "response.completed")
		require.NotContains(t, w.Body.String(), "data: [DONE]")
		require.Contains(t, w.Body.String(), "response.failed")
	})

	t.Run("messages_chat_fallback", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		resp := &http.Response{
			Header: http.Header{},
			Body:   io.NopCloser(strings.NewReader(partial)),
		}

		_, err := (&OpenAIGatewayService{}).handleAnthropicFromRawChatCompletionsStream(
			resp, c, "claude-test", "claude-test", "provider-model", time.Now(),
		)
		require.ErrorContains(t, err, "missing terminal event")
		require.NotContains(t, w.Body.String(), "message_stop")
	})

	t.Run("messages_chat_fallback_unclosed_usage_without_blank_line_fails", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		unclosedUsage := partial + `data: {"id":"chatcmpl_trunc","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`
		resp := &http.Response{
			Header: http.Header{},
			Body:   io.NopCloser(strings.NewReader(unclosedUsage)),
		}

		_, err := (&OpenAIGatewayService{}).handleAnthropicFromRawChatCompletionsStream(
			resp, c, "claude-test", "claude-test", "provider-model", time.Now(),
		)
		require.ErrorContains(t, err, "missing terminal event")
		require.NotContains(t, w.Body.String(), "message_stop")
	})

	t.Run("messages_chat_fallback_early_usage_then_truncated_delta_fails", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		earlyUsageThenDelta := `data: {"id":"chatcmpl_trunc","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":0}}` + "\n\n" + partial
		resp := &http.Response{
			Header: http.Header{},
			Body:   io.NopCloser(strings.NewReader(earlyUsageThenDelta)),
		}

		_, err := (&OpenAIGatewayService{}).handleAnthropicFromRawChatCompletionsStream(
			resp, c, "claude-test", "claude-test", "provider-model", time.Now(),
		)
		require.ErrorContains(t, err, "missing terminal event")
		require.NotContains(t, w.Body.String(), "message_stop")
	})
}
