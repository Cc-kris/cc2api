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
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type passthroughBoundaryWriter struct {
	gin.ResponseWriter
	recorder       *httptest.ResponseRecorder
	flushes        []int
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
