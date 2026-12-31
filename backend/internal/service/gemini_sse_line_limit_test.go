package service

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Upstreams behind a custom base_url can stream a line that never ends. Every
// Gemini stream reader must stop at the configured line limit instead of
// buffering it, and must not forward a truncated prefix or fabricate a terminal.
func TestGeminiStreamsRejectOversizedUpstreamLines(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 256}}
	svc := &GeminiMessagesCompatService{cfg: cfg}
	oversized := `data: {"candidates":[{"content":{"parts":[{"text":"` + strings.Repeat("x", 4096)

	run := map[string]func(c *gin.Context, resp *http.Response) error{
		"native": func(c *gin.Context, resp *http.Response) error {
			_, err := svc.handleNativeStreamingResponse(c, resp, time.Now(), false, 0, &Account{ID: 1}, "")
			return err
		},
		"messages": func(c *gin.Context, resp *http.Response) error {
			_, err := svc.handleStreamingResponse(c, resp, time.Now(), "gemini-2.5-pro")
			return err
		},
		"chat_completions": func(c *gin.Context, resp *http.Response) error {
			_, err := svc.handleChatCompletionsStreamingResponseFromGemini(c, resp, time.Now(), "gemini-2.5-pro", false, false)
			return err
		},
		"collector": func(_ *gin.Context, resp *http.Response) error {
			_, _, _, err := collectGeminiSSEObserved(cfg, resp.Body, false, nil)
			return err
		},
		"collector_wrapper": func(_ *gin.Context, resp *http.Response) error {
			_, _, err := collectGeminiSSE(cfg, resp.Body, false)
			return err
		},
	}
	for name, fn := range run {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(oversized))}

			err := fn(c, resp)
			require.Error(t, err)
			require.True(t, errors.Is(err, bufio.ErrTooLong), "got %v", err)
			require.ErrorIs(t, err, errSSETransportLimit)
			require.NotContains(t, w.Body.String(), "xxxx")
			require.NotContains(t, w.Body.String(), "message_stop")
			require.NotContains(t, w.Body.String(), "[DONE]")
		})
	}
}

// Upstreams can also send an unbounded multi-line event without a blank-line
// terminator. All four Gemini stream readers must terminate with a transport
// limit error without writing any forged terminal frame.
func TestGeminiStreamsRejectOversizedUpstreamEvents(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 1024, SSEEventMaxLines: 4, SSEEventMaxBytes: 1024}}
	svc := &GeminiMessagesCompatService{cfg: cfg}
	wire := `data: {"candidates":[{"content":{"parts":[{"text":"hello"}],"role":"model"}}]}` + "\n\n" +
		strings.Repeat(": keepalive-line\n", 5) +
		"\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"after-limit"}],"role":"model"},"finishReason":"STOP"}]}` + "\n\n"

	run := map[string]func(c *gin.Context, resp *http.Response) error{
		"native": func(c *gin.Context, resp *http.Response) error {
			_, err := svc.handleNativeStreamingResponse(c, resp, time.Now(), false, 0, &Account{ID: 1}, "")
			return err
		},
		"messages": func(c *gin.Context, resp *http.Response) error {
			_, err := svc.handleStreamingResponse(c, resp, time.Now(), "gemini-2.5-pro")
			return err
		},
		"chat_completions": func(c *gin.Context, resp *http.Response) error {
			_, err := svc.handleChatCompletionsStreamingResponseFromGemini(c, resp, time.Now(), "gemini-2.5-pro", false, false)
			return err
		},
		"collector": func(_ *gin.Context, resp *http.Response) error {
			_, _, _, err := collectGeminiSSEObserved(cfg, resp.Body, false, nil)
			return err
		},
	}
	for name, fn := range run {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))}

			err := fn(c, resp)
			require.Error(t, err)
			require.ErrorIs(t, err, bufio.ErrTooLong)
			require.ErrorIs(t, err, errSSETransportLimit)
			require.NotContains(t, w.Body.String(), "after-limit")
			require.NotContains(t, w.Body.String(), "message_stop")
			require.NotContains(t, w.Body.String(), "[DONE]")
		})
	}
}

func TestGeminiStreamsPreserveCRLFAndUnterminatedEOFLine(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 4096}}
	svc := &GeminiMessagesCompatService{cfg: cfg}
	// First event closed with CRLF blank line; final event has no trailing newline before EOF.
	wire := `data: {"candidates":[{"content":{"parts":[{"text":"hello"}],"role":"model"}}]}` + "\r\n\r\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":" world"}],"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":7,"totalTokenCount":19}}`

	t.Run("native", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))}

		res, err := svc.handleNativeStreamingResponse(c, resp, time.Now(), false, 0, &Account{ID: 1}, "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.True(t, res.finished)
		require.Equal(t, 12, res.usage.InputTokens)
		require.Equal(t, 7, res.usage.OutputTokens)
		require.Equal(t, wire, w.Body.String())
	})

	t.Run("messages", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))}

		res, err := svc.handleStreamingResponse(c, resp, time.Now(), "gemini-2.5-pro")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, 12, res.usage.InputTokens)
		require.Equal(t, 7, res.usage.OutputTokens)
		body := w.Body.String()
		require.Contains(t, body, `"text":"hello"`)
		require.Contains(t, body, `"text":" world"`)
		require.Contains(t, body, "event: message_stop")
	})

	t.Run("chat_completions", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))}

		res, err := svc.handleChatCompletionsStreamingResponseFromGemini(c, resp, time.Now(), "gemini-2.5-pro", false, false)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.True(t, res.finished)
		require.Equal(t, 12, res.usage.InputTokens)
		require.Equal(t, 7, res.usage.OutputTokens)
		body := w.Body.String()
		require.Contains(t, body, `"content":"hello"`)
		require.Contains(t, body, `"content":" world"`)
		require.Contains(t, body, "data: [DONE]\n\n")
	})

	t.Run("collector", func(t *testing.T) {
		collected, usage, err := collectGeminiSSE(cfg, strings.NewReader(wire), false)
		require.NoError(t, err)
		require.Equal(t, 12, usage.InputTokens)
		require.Equal(t, 7, usage.OutputTokens)
		raw, err := json.Marshal(collected)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"text":"hello world"`)
	})
}
