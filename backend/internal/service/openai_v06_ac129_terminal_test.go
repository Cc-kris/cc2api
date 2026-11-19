package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIResponsesAC129FramedTerminalEndsWithoutEOF(t *testing.T) {
	const delta = `data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n"
	const completed = `data: {"type":"response.completed","response":{"id":"resp_fixture","output":[],"usage":{"input_tokens":3,"output_tokens":2}}}` + "\n"
	const bare = `data: {"type":"error","error":{"code":"content_policy","message":"fixture bare error"}}` + "\n\n"
	const failed = `data: {"type":"response.failed","response":{"id":"resp_fixture","status":"failed","error":{"code":"content_policy","message":"fixture authoritative failure"}}}` + "\n"
	const done = "data: [DONE]\n"
	const queued = `data: {"type":"response.output_text.delta","delta":"ignore after terminal"}` + "\n\n"

	for _, mode := range []string{"sync", "guarded_async", "passthrough"} {
		t.Run(mode, func(t *testing.T) {
			for _, tc := range []struct {
				name, prefix, terminal, want string
			}{
				{"completed", "", completed, `"type":"response.completed"`},
				{"done_only", "", done, "[DONE]"},
				{"bare_error_then_completed", bare + done + "\n", completed, `"type":"response.completed"`},
				{"bare_error_then_failed", bare + done + "\n", failed, `"type":"response.failed"`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						testAC129StreamTerminal(t, mode, delta+tc.prefix, tc.terminal, queued, tc.want)
					})
				})
			}
		})
	}
}

func testAC129StreamTerminal(t *testing.T, mode, prefix, terminal, queued, want string) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	w := &passthroughBoundaryWriter{ResponseWriter: c.Writer, recorder: rec}
	c.Writer = w
	r, writer := io.Pipe()
	defer r.Close()
	defer writer.Close()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: r}
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	if mode == "guarded_async" {
		svc.cfg.Gateway = config.GatewayConfig{OpenAIFirstOutputTimeoutSeconds: 30, StreamDataIntervalTimeout: 30, StreamKeepaliveInterval: 1}
	}
	type outcome struct {
		usage *OpenAIUsage
		err   error
	}
	result := make(chan outcome, 1)
	go func() {
		account := &Account{ID: 1, Platform: PlatformOpenAI}
		if mode == "passthrough" {
			got, err := svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "fixture", "fixture")
			result <- outcome{got.usage, err}
			return
		}
		got, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "fixture", "fixture")
		result <- outcome{got.usage, err}
	}()
	_, err := io.WriteString(writer, prefix)
	require.NoError(t, err)
	synctest.Wait()
	require.Empty(t, result, "bare error and deferred DONE must not end the stream")
	_, err = io.WriteString(writer, terminal)
	require.NoError(t, err)
	synctest.Wait()
	require.Empty(t, result, "terminal data is not complete until the blank delimiter")
	require.NotEmpty(t, w.flushes)
	require.NotContains(t, rec.Body.String()[:w.flushes[len(w.flushes)-1]], want)
	_, err = io.WriteString(writer, "\n"+queued)
	require.NoError(t, err)
	synctest.Wait()
	require.Len(t, result, 1, "must return after flushing a complete terminal frame, with no upstream EOF")
	got := <-result
	switch want {
	case `"type":"response.failed"`:
		require.ErrorContains(t, got.err, "fixture authoritative failure")
	case `"type":"response.completed"`:
		require.NoError(t, got.err)
		require.Equal(t, 3, got.usage.InputTokens)
		require.Equal(t, 2, got.usage.OutputTokens)
	default:
		require.NoError(t, got.err)
	}
	require.Equal(t, 1, strings.Count(rec.Body.String(), want), rec.Body.String())
	require.NotContains(t, rec.Body.String(), "fixture bare error")
	require.NotContains(t, rec.Body.String(), "ignore after terminal")
	require.Equal(t, rec.Body.Len(), w.flushes[len(w.flushes)-1])
	require.True(t, strings.HasSuffix(rec.Body.String(), "\n\n"))
}
