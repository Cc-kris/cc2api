package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type passthroughBoundaryWriter struct {
	gin.ResponseWriter
	recorder       *httptest.ResponseRecorder
	flushes        []int
	flushedBodies  chan string
	failAfterFlush bool
}

func (w *passthroughBoundaryWriter) Write(p []byte) (int, error) {
	if w.failAfterFlush && len(w.flushes) != 0 {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.Write(p)
}

func (w *passthroughBoundaryWriter) Flush() {
	w.flushes = append(w.flushes, w.recorder.Body.Len())
	w.ResponseWriter.Flush()
	if w.flushedBodies != nil {
		w.flushedBodies <- w.recorder.Body.String()
	}
}

func TestOpenAIResponsesBoundaryKeepsHeartbeatOutsidePendingEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		flushed := make(chan string, 8)
		c.Writer = &passthroughBoundaryWriter{ResponseWriter: c.Writer, recorder: rec, flushedBodies: flushed}
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: r}
		svc := &OpenAIGatewayService{
			cfg:           &config.Config{Gateway: config.GatewayConfig{StreamKeepaliveInterval: 1}},
			toolCorrector: NewCodexToolCorrector(),
		}
		done := make(chan error, 1)
		go func() {
			_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 1}, time.Now(), "fixture-model", "fixture-model")
			done <- err
		}()
		const delta = `data: {"type":"response.output_text.delta","delta":"hello"}`
		_, err := io.WriteString(w, "event: response.output_text.delta\n"+delta+"\n")
		require.NoError(t, err)
		synctest.Wait()
		time.Sleep(2*time.Second + time.Millisecond)
		synctest.Wait()
		require.Empty(t, flushed, "no heartbeat or event flush before blank delimiter")
		_, err = io.WriteString(w, "\n")
		require.NoError(t, err)
		synctest.Wait()
		require.Len(t, flushed, 1)
		out := <-flushed
		require.Contains(t, out, `"delta":"hello"`)
		require.True(t, strings.HasSuffix(out, "\n\n"))
		time.Sleep(2100 * time.Millisecond)
		synctest.Wait()
		require.NotEmpty(t, flushed)
		for len(flushed) > 0 {
			out += ":\n\n"
			require.Equal(t, out, <-flushed)
		}
		_, err = io.WriteString(w, `data: {"type":"response.completed","response":{"id":"resp_fixture","output":[],"usage":{"input_tokens":3,"output_tokens":2}}}`+"\n\n")
		require.NoError(t, err)
		require.NoError(t, w.Close())
		require.NoError(t, <-done)
		require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.completed"`))
	})
}

func TestOpenAIResponsesBoundaryDeliversTerminalBeforeIdleExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: r}
		svc := &OpenAIGatewayService{
			cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}},
			toolCorrector: NewCodexToolCorrector(),
		}
		type outcome struct {
			result *openaiStreamingResult
			err    error
		}
		done := make(chan outcome, 1)
		go func() {
			result, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 1}, time.Now(), "fixture-model", "fixture-model")
			done <- outcome{result, err}
		}()
		// Leave the stream open without the terminal frame's blank delimiter.
		_, err := io.WriteString(w, `data: {"type":"response.completed","response":{"id":"resp_fixture","output":[],"usage":{"input_tokens":3,"output_tokens":2}}}`+"\n")
		require.NoError(t, err)
		synctest.Wait()
		time.Sleep(2*time.Second + time.Millisecond)
		synctest.Wait()
		require.Len(t, done, 1, "idle exit must not wait for upstream EOF")
		got := <-done
		require.NoError(t, got.err)
		require.Equal(t, 3, got.result.usage.InputTokens)
		require.Equal(t, 2, got.result.usage.OutputTokens)
		require.True(t, ResponsesTerminalEventWritten(c))
		body := rec.Body.String()
		require.Equal(t, 1, strings.Count(body, `"type":"response.completed"`))
		require.NotContains(t, body, "stream_timeout")
		require.True(t, strings.HasSuffix(body, "\n\n"))
	})
}

func TestOpenAIResponsesFailedFrameOmitsVerboseFields(t *testing.T) {
	const created = `data: {"type":"response.created","response":{"id":"resp_fixture","created_at":1}}` + "\n\n"
	const delta = `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
	const failed = "event: response.failed\ndata: " + `{"type":"response.failed","response":{"id":"resp_fixture","created_at":1,"status":"failed","instructions":"fixture private context","metadata":{"tag":"private"},"output":[{"type":"message"}],"usage":{"input_tokens":123,"output_tokens":1},"error":{"code":"context_length_exceeded","message":"Input exceeds the context window"}}}`
	for _, mode := range []string{"ordinary", "passthrough"} {
		t.Run(mode, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(created + delta + failed + "\n\n"))}
			svc := &OpenAIGatewayService{toolCorrector: NewCodexToolCorrector()}
			account := &Account{ID: 1, Platform: PlatformOpenAI}
			if mode == "passthrough" {
				_, err := svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "fixture-model", "fixture-model")
				require.ErrorContains(t, err, "context window")
			} else {
				_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "fixture-model", "fixture-model")
				require.ErrorContains(t, err, "context window")
			}
			body := rec.Body.String()
			require.Contains(t, body, `"delta":"partial"`)
			require.Equal(t, 1, strings.Count(body, `"type":"response.failed"`))
			require.Contains(t, body, `"code":"context_length_exceeded"`)
			require.True(t, ResponsesTerminalEventWritten(c))
			for _, field := range []string{`"instructions"`, `"metadata"`, `"output"`, `"usage"`, "fixture private context"} {
				require.NotContains(t, body, field)
			}
		})
	}
}

func TestOpenAIResponsesBoundaryFlush(t *testing.T) {
	const prelude = `data: {"type":"response.created","response":{"id":"resp_fixture","created_at":1}}` + "\n\n"
	const delta = "event: response.output_text.delta\nid: fixture_delta\n" + `data: {"type":"response.output_text.delta","delta":"hello"}`
	const terminal = `data: {"type":"response.completed","response":{"id":"resp_fixture","created_at":1,"output":[],"usage":{"input_tokens":3,"output_tokens":2}}}`
	readErr := errors.New("fixture terminal stream read error")
	for _, tc := range []struct {
		name         string
		body         io.Reader
		wantFlushes  int
		wantFailover bool
		wantTerminal bool
		wantEOFError bool
	}{
		{"frames", strings.NewReader(prelude + delta + "\n\n" + terminal + "\n\n"), 2, false, true, false},
		{"eof_first_delta", strings.NewReader(prelude + delta), 1, false, false, true},
		{"preamble_only", strings.NewReader(prelude), 0, true, false, false},
		{"terminal_then_read_error", io.MultiReader(strings.NewReader(delta+"\n\n"+terminal), iotest.ErrReader(readErr)), 2, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			w := &passthroughBoundaryWriter{ResponseWriter: c.Writer, recorder: rec}
			c.Writer = w
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(tc.body)}
			svc := &OpenAIGatewayService{toolCorrector: NewCodexToolCorrector()}
			result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI}, time.Now(), "fixture-model", "fixture-model")
			if tc.wantFailover {
				var failure *UpstreamFailoverError
				require.ErrorAs(t, err, &failure)
				require.Empty(t, rec.Body.String())
			} else if tc.wantEOFError {
				require.ErrorContains(t, err, "missing terminal event")
				var failure *UpstreamFailoverError
				require.False(t, errors.As(err, &failure))
				require.Contains(t, rec.Body.String(), `"delta":"hello"`)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, w.flushes, tc.wantFlushes, "%q", rec.Body.String())
			for _, size := range w.flushes {
				require.True(t, strings.HasSuffix(rec.Body.String()[:size], "\n\n"), "flush split an event at byte %d", size)
			}
			if tc.wantTerminal {
				require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.completed"`))
				require.Equal(t, 3, result.usage.InputTokens)
				require.Equal(t, 2, result.usage.OutputTokens)
			}
		})
	}
}

func TestOpenAIPassthroughBoundaryFlush(t *testing.T) {
	const prelude = `data: {"type":"response.created","response":{"id":"resp_fixture","created_at":1}}` + "\n\n"
	const delta = "event: response.output_text.delta\nid: fixture_1\n" + `data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n"
	const heartbeat = ": fixture heart beat\n\n"
	const terminal = `data: {"type":"response.completed","response":{"id":"resp_fixture","created_at":1,"output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`
	readErr := errors.New("fixture upstream read failed")
	for _, tc := range []struct {
		name         string
		body         io.Reader
		disconnect   bool
		wantFlushes  int
		wantUsage    bool
		wantError    error
		wantFailover bool
	}{
		{"complete_frames", strings.NewReader(prelude + delta + heartbeat + terminal + "\n\n"), false, 3, true, nil, false},
		{"terminal_residual", strings.NewReader(delta + terminal), false, 2, true, nil, false},
		{"pre_output_eof", strings.NewReader(prelude), false, 0, false, nil, true},
		{"disconnect_still_drains_usage", strings.NewReader(delta + terminal + "\n\n"), true, 1, true, nil, false},
		{"read_error_flushes_residual", io.MultiReader(strings.NewReader(strings.TrimSuffix(delta, "\n\n")), iotest.ErrReader(readErr)), false, 1, false, readErr, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			w := &passthroughBoundaryWriter{ResponseWriter: c.Writer, recorder: rec, failAfterFlush: tc.disconnect}
			c.Writer = w
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(tc.body)}
			svc := &OpenAIGatewayService{}
			result, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI}, time.Now(), "fixture-model", "fixture-model")
			if tc.wantFailover {
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Empty(t, rec.Body.String())
			} else if tc.wantError != nil {
				require.ErrorIs(t, err, tc.wantError)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, w.flushes, tc.wantFlushes, "%q", rec.Body.String())
			for i, size := range w.flushes {
				if i == len(w.flushes)-1 && (tc.name == "terminal_residual" || tc.wantError != nil) {
					require.Equal(t, rec.Body.Len(), size)
					require.True(t, strings.HasSuffix(rec.Body.String()[:size], "\n"))
				} else {
					require.True(t, strings.HasSuffix(rec.Body.String()[:size], "\n\n"), "flush split an event at byte %d", size)
				}
			}
			if tc.wantUsage {
				require.Equal(t, 3, result.usage.InputTokens)
				require.Equal(t, 2, result.usage.OutputTokens)
			}
		})
	}
}
