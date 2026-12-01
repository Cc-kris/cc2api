package service

import (
	"context"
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
				tail                         []string
				wantTrailer, awaitGrace      bool
			}{
				{name: "completed", terminal: completed, want: `"type":"response.completed"`, tail: []string{queued}},
				{name: "done_only", terminal: done, want: "[DONE]", tail: []string{queued}},
				{name: "bare_error_then_completed", prefix: bare + done + "\n", terminal: completed, want: `"type":"response.completed"`, tail: []string{queued}},
				{name: "bare_error_then_failed", prefix: bare + done + "\n", terminal: failed, want: `"type":"response.failed"`, tail: []string{queued}},
				{name: "bare_error_split_trailer", prefix: bare, terminal: completed, want: `"type":"response.completed"`, tail: []string{"", done, "\n" + done + "\n" + queued}, wantTrailer: true},
				{name: "bare_error_no_trailer", prefix: bare, terminal: completed, want: `"type":"response.completed"`, tail: []string{""}, awaitGrace: true},
				{name: "bare_error_unframed_trailer", prefix: bare, terminal: failed, want: `"type":"response.failed"`, tail: []string{"", done}, awaitGrace: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						testAC129StreamTerminal(t, mode, delta+tc.prefix, tc.terminal, tc.want, tc.tail, tc.wantTrailer, tc.awaitGrace)
					})
				})
			}
		})
	}
}

func testAC129StreamTerminal(t *testing.T, mode, prefix, terminal, want string, tail []string, wantTrailer, awaitGrace bool) {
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
		account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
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
	_, err = io.WriteString(writer, "\n"+tail[0])
	require.NoError(t, err)
	synctest.Wait()
	require.Contains(t, rec.Body.String()[:w.flushes[len(w.flushes)-1]], want, "terminal must flush before waiting for a trailer")
	for _, chunk := range tail[1:] {
		require.Empty(t, result)
		require.NotContains(t, rec.Body.String(), "[DONE]", "trailer must not be emitted without a delimiter")
		_, err = io.WriteString(writer, chunk)
		require.NoError(t, err)
		synctest.Wait()
	}
	if awaitGrace {
		require.Empty(t, result)
		time.Sleep(openAIBareErrorDoneGrace)
		synctest.Wait()
	}
	require.Len(t, result, 1, "must return once the terminal and any optional trailer are settled, with no upstream EOF")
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
	if wantTrailer {
		require.Equal(t, 1, strings.Count(rec.Body.String(), "[DONE]"))
		require.True(t, strings.HasSuffix(rec.Body.String(), "data: [DONE]\n\n"))
	} else if want != "[DONE]" {
		require.NotContains(t, rec.Body.String(), "[DONE]")
	}
	require.NotContains(t, rec.Body.String(), "fixture bare error")
	require.NotContains(t, rec.Body.String(), "ignore after terminal")
	require.Equal(t, rec.Body.Len(), w.flushes[len(w.flushes)-1])
	require.True(t, strings.HasSuffix(rec.Body.String(), "\n\n"))
}

func TestOpenAIResponsesAC129TrailerGraceCancelsTransportBeforeBodyClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, _ := detachUpstreamContext(context.Background())
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		stop := context.AfterFunc(ctx, func() { _ = w.CloseWithError(ctx.Err()) })
		defer stop()
		resp := &http.Response{
			Request: httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx),
			Body:    io.NopCloser(r), // Closing the wrapper cannot interrupt a read.
		}
		start := time.Now()
		trailer := readOpenAIBareErrorDoneTrailer(resp, func() (string, bool) {
			var b [1]byte
			_, err := resp.Body.Read(b[:])
			require.ErrorIs(t, err, context.Canceled)
			return "", false
		})
		require.Empty(t, trailer)
		require.Equal(t, openAIBareErrorDoneGrace, time.Since(start))
	})
}
