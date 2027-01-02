package service

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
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
		wantReadErr  bool
	}{
		{"frames", strings.NewReader(prelude + delta + "\n\n" + terminal + "\n\n"), 2, false, true, false, false},
		{"eof_first_delta", strings.NewReader(prelude + delta), 1, false, false, true, false},
		{"preamble_only", strings.NewReader(prelude), 0, true, false, false, false},
		{"terminal_then_read_error", io.MultiReader(strings.NewReader(delta+"\n\n"+terminal+"\n\n"), iotest.ErrReader(readErr)), 2, false, true, false, false},
		{"unclosed_terminal_then_read_error", io.MultiReader(strings.NewReader(delta+"\n\n"+"event: response.completed\n"+terminal), iotest.ErrReader(readErr)), 2, false, false, false, true},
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
			} else if tc.wantReadErr {
				require.ErrorIs(t, err, readErr)
				var failure *UpstreamFailoverError
				require.False(t, errors.As(err, &failure))
				require.Contains(t, rec.Body.String(), `"delta":"hello"`)
				require.Contains(t, rec.Body.String(), "event: error\n")
				require.NotContains(t, rec.Body.String(), "event: response.completed")
				require.NotContains(t, rec.Body.String(), `"type":"response.completed"`)
				require.False(t, ResponsesTerminalEventWritten(c))
				require.Zero(t, result.usage.InputTokens)
				require.Zero(t, result.usage.OutputTokens)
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

type passthroughFlushTestWriter struct {
	gin.ResponseWriter
	recorder         *httptest.ResponseRecorder
	failAfterWrites  int
	successfulWrites int
	failedWrites     int
	flushBodyLengths []int
}

func (w *passthroughFlushTestWriter) Write(data []byte) (int, error) {
	if w.failAfterWrites >= 0 && w.successfulWrites >= w.failAfterWrites {
		w.failedWrites++
		return 0, errors.New("client disconnected")
	}
	n, err := w.ResponseWriter.Write(data)
	if err == nil {
		w.successfulWrites++
	}
	return n, err
}

func (w *passthroughFlushTestWriter) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}

func (w *passthroughFlushTestWriter) Flush() {
	w.ResponseWriter.Flush()
	w.flushBodyLengths = append(w.flushBodyLengths, w.recorder.Body.Len())
}

type passthroughFlushTestErrorBody struct {
	payload []byte
	err     error
	sent    bool
}

func (r *passthroughFlushTestErrorBody) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, r.payload), nil
	}
	return 0, r.err
}

func (r *passthroughFlushTestErrorBody) Close() error { return nil }

func runPassthroughFlushTest(
	t *testing.T,
	body io.ReadCloser,
	failAfterWrites int,
	setups ...func(*gin.Context),
) (*openaiStreamingResultPassthrough, *httptest.ResponseRecorder, *passthroughFlushTestWriter, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	writer := &passthroughFlushTestWriter{
		ResponseWriter:  c.Writer,
		recorder:        recorder,
		failAfterWrites: failAfterWrites,
	}
	c.Writer = writer
	for _, setup := range setups {
		setup(c)
	}

	svc := &OpenAIGatewayService{cfg: &config.Config{
		Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize},
	}}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       body,
	}
	result, err := svc.handleStreamingResponsePassthrough(
		context.Background(),
		resp,
		c,
		&Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Name: "flush-test"},
		time.Now(),
		"",
		"",
	)
	return result, recorder, writer, err
}

const passthroughSynthesizedContentPartAdded = "data: {\"content_index\":0,\"output_index\":0,\"part\":{\"annotations\":[],\"logprobs\":[],\"text\":\"\",\"type\":\"output_text\"},\"sequence_number\":0,\"type\":\"response.content_part.added\"}\n\n"

func TestOpenAIStreamingPassthroughFlushesAtCompleteEventBoundaries(t *testing.T) {
	firstEvent := "event: response.output_text.delta\n" +
		"id: event-1\n" +
		`data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n"
	wantFirstEvent := "event: response.output_text.delta\n" +
		"id: event-1\n" +
		passthroughSynthesizedContentPartAdded +
		`data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n"
	heartbeat := ": keepalive\n\n"
	terminalEvent := "event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_flush","created_at":1,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}` + "\n\n"
	upstream := firstEvent + heartbeat + terminalEvent
	wantBody := wantFirstEvent + heartbeat + terminalEvent

	result, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, wantBody, recorder.Body.String())
	require.Equal(t, []int{
		len(wantFirstEvent),
		len(wantFirstEvent) + len(heartbeat),
		len(wantBody),
	}, writer.flushBodyLengths)
	require.Equal(t, 3, result.usage.InputTokens)
	require.Equal(t, 2, result.usage.OutputTokens)
}

func TestOpenAIStreamingPassthroughKeepsPreamblePendingUntilFirstOutputBoundary(t *testing.T) {
	preamble := "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_pending","created_at":1}}` + "\n\n" +
		": waiting\n\n"
	firstOutput := `data: {"type":"response.output_text.delta","delta":"ready"}` + "\n\n"
	wantFirstOutput := passthroughSynthesizedContentPartAdded + firstOutput
	terminalEvent := `data: {"type":"response.completed","response":{"id":"resp_pending","created_at":1,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ready"}]}],"usage":{"input_tokens":4,"output_tokens":1,"total_tokens":5}}}` + "\n\n"
	upstream := preamble + firstOutput + terminalEvent
	wantBody := preamble + wantFirstOutput + terminalEvent

	_, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.NoError(t, err)
	require.Equal(t, wantBody, recorder.Body.String())
	require.Equal(t, []int{
		len(preamble) + len(wantFirstOutput),
		len(wantBody),
	}, writer.flushBodyLengths)
}

func TestOpenAIStreamingPassthroughFlushesTerminalEventAtEOFWithoutBlankLine(t *testing.T) {
	upstream := "event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_eof","created_at":1,"output":[],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`
	wantBody := upstream + "\n"

	result, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, wantBody, recorder.Body.String())
	require.Equal(t, []int{len(wantBody)}, writer.flushBodyLengths)
	require.Equal(t, 5, result.usage.InputTokens)
	require.Equal(t, 2, result.usage.OutputTokens)
}

func TestOpenAIStreamingPassthroughFailedBeforeOutputCanStillFailOverWithoutFlush(t *testing.T) {
	upstream := "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_failover"}}` + "\n\n" +
		"event: response.failed\n" +
		`data: {"type":"response.failed","error":{"code":"server_error","message":"upstream processing failed"}}` + "\n\n"

	_, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Empty(t, recorder.Body.String())
	require.Empty(t, writer.flushBodyLengths)
}

func TestOpenAIStreamingPassthroughNonRetryableFailedBeforeOutputFlushesAtBoundary(t *testing.T) {
	upstream := "event: response.failed\n" +
		`data: {"type":"response.failed","error":{"code":"content_policy","message":"request blocked by policy"},"usage":{"input_tokens":6,"output_tokens":0,"total_tokens":6}}` + "\n\n"

	result, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.NotNil(t, result)
	require.Equal(t, upstream, recorder.Body.String())
	require.Equal(t, []int{len(upstream)}, writer.flushBodyLengths)
	require.Equal(t, 6, result.usage.InputTokens)
	require.Zero(t, result.usage.OutputTokens)
}

func TestOpenAIStreamingPassthroughBareErrorTerminatesBeforeDone(t *testing.T) {
	errorEvent := "event: error\n" +
		`data: {"type":"error","error":{"code":"content_policy","message":"request blocked by policy"},"usage":{"input_tokens":6,"output_tokens":0,"total_tokens":6}}` + "\n\n"
	upstream := errorEvent + "data: [DONE]\n\n"

	result, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.NotNil(t, result)
	body := recorder.Body.String()
	require.NotContains(t, body, `"type":"error"`)
	require.Equal(t, 1, strings.Count(body, `"type":"response.failed"`))
	require.Contains(t, body, `"status":"failed"`)
	require.Equal(t, []int{len(body)}, writer.flushBodyLengths)
	require.Equal(t, 6, result.usage.InputTokens)
	require.Zero(t, result.usage.OutputTokens)
}

func TestOpenAIStreamingPassthroughBareErrorDrainsAuthoritativeFailedUsage(t *testing.T) {
	errorEvent := "event: error\n" +
		`data: {"type":"error","error":{"code":"content_policy","message":"request blocked by policy"}}` + "\n\n"
	failedEvent := "event: response.failed\n" +
		`data: {"type":"response.failed","response":{"id":"resp_failed","usage":{"input_tokens":9,"output_tokens":2},"error":{"code":"content_policy","message":"request blocked by policy"}}}` + "\n\n"
	upstream := errorEvent + failedEvent + "data: [DONE]\n\n"

	result, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.Error(t, err)
	require.NotNil(t, result)
	body := recorder.Body.String()
	require.NotContains(t, body, `"type":"error"`)
	require.Equal(t, 1, strings.Count(body, `"type":"response.failed"`))
	require.Contains(t, body, `"id":"resp_failed"`)
	// AC129 flushes the authoritative response.failed immediately at its boundary
	// before forwarding the optional trailing [DONE] sentinel.
	require.Len(t, writer.flushBodyLengths, 2)
	require.True(t, strings.HasSuffix(body[:writer.flushBodyLengths[0]], "\n\n"))
	require.Contains(t, body[:writer.flushBodyLengths[0]], `"type":"response.failed"`)
	require.Equal(t, len(body), writer.flushBodyLengths[1])
	require.Equal(t, 9, result.usage.InputTokens)
	require.Equal(t, 2, result.usage.OutputTokens)
}

func TestOpenAIStreamingPassthroughFailedAfterOutputFlushesAtBoundaryAndKeepsUsage(t *testing.T) {
	firstOutput := `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
	wantFirstOutput := passthroughSynthesizedContentPartAdded + firstOutput
	failedEvent := "event: response.failed\n" +
		`data: {"type":"response.failed","error":{"code":"server_error","message":"upstream processing failed"},"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}` + "\n\n"
	upstream := firstOutput + failedEvent
	wantBody := wantFirstOutput + failedEvent

	result, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.NotNil(t, result)
	require.Equal(t, wantBody, recorder.Body.String())
	require.Equal(t, []int{len(wantFirstOutput), len(wantBody)}, writer.flushBodyLengths)
	require.Equal(t, 7, result.usage.InputTokens)
	require.Equal(t, 2, result.usage.OutputTokens)
}

func TestOpenAIStreamingPassthroughClientDisconnectStillDrainsTerminalUsage(t *testing.T) {
	firstOutput := `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
	wantFirstOutput := passthroughSynthesizedContentPartAdded + firstOutput
	terminalEvent := `data: {"type":"response.completed","response":{"id":"resp_drain","created_at":1,"output":[],"usage":{"input_tokens":11,"output_tokens":4,"total_tokens":15}}}` + "\n\n"

	result, recorder, writer, err := runPassthroughFlushTest(
		t,
		io.NopCloser(strings.NewReader(firstOutput+terminalEvent)),
		1,
	)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, wantFirstOutput, recorder.Body.String())
	require.Equal(t, []int{len(wantFirstOutput)}, writer.flushBodyLengths)
	require.Equal(t, 1, writer.failedWrites)
	require.Equal(t, 11, result.usage.InputTokens)
	require.Equal(t, 4, result.usage.OutputTokens)
}

func TestOpenAIStreamingPassthroughScannerErrorFlushesWrittenResidual(t *testing.T) {
	upstream := []byte(`data: {"type":"response.output_text.delta","delta":"partial"}`)
	readErr := errors.New("upstream read failed")

	_, recorder, writer, err := runPassthroughFlushTest(t, &passthroughFlushTestErrorBody{
		payload: upstream,
		err:     readErr,
	}, -1)

	require.ErrorIs(t, err, readErr)
	wantBody := passthroughSynthesizedContentPartAdded + string(upstream) + "\n\n"
	require.Equal(t, wantBody, recorder.Body.String())
	require.Equal(t, []int{len(wantBody)}, writer.flushBodyLengths)
}

func TestOpenAIStreamingPassthroughNamespaceRestoreErrorFlushesWrittenResidualOnce(t *testing.T) {
	// With UseNumber() (V13-R28), 1e1000 is preserved rather than failing float64
	// decode; EOF still delimits and flushes the written residual exactly once.
	writtenPrefix := `data: {"type":"response.output_text.delta","delta":"prefix"}` + "\n"
	largeExpData := `data: {"type":"response.output_text.delta","delta":"kept","overflow":1e1000}`

	_, recorder, writer, err := runPassthroughFlushTest(
		t,
		io.NopCloser(strings.NewReader(writtenPrefix+largeExpData)),
		-1,
		func(c *gin.Context) {
			setOpenAIResponsesNamespaceNames(c, map[string]apicompat.ResponsesNamespaceName{
				"collaboration__spawn_agent": {Namespace: "collaboration", Name: "spawn_agent"},
			})
		},
	)

	require.ErrorContains(t, err, "missing terminal event")
	wantBody := passthroughSynthesizedContentPartAdded + writtenPrefix + largeExpData + "\n\n"
	require.Equal(t, wantBody, recorder.Body.String())
	require.Equal(t, []int{len(wantBody)}, writer.flushBodyLengths)
}

func TestOpenAIStreamingPassthroughBlankWriteFailureDoesNotFlushAndStillDrainsUsage(t *testing.T) {
	writtenDataLine := `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n"
	terminalEvent := `data: {"type":"response.completed","response":{"id":"resp_blank_failure","usage":{"input_tokens":13,"output_tokens":5,"total_tokens":18}}}` + "\n\n"

	result, recorder, writer, err := runPassthroughFlushTest(
		t,
		io.NopCloser(strings.NewReader(writtenDataLine+"\n"+terminalEvent)),
		0,
	)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Empty(t, recorder.Body.String())
	require.Empty(t, writer.flushBodyLengths)
	require.Equal(t, 0, writer.successfulWrites)
	require.Equal(t, 1, writer.failedWrites)
	require.Equal(t, 13, result.usage.InputTokens)
	require.Equal(t, 5, result.usage.OutputTokens)
}

func TestOpenAIResponsesV14T14_DiscardsUnclosedTerminalAndOverLimitFrames(t *testing.T) {
	const (
		created = "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","created_at":1}}` + "\n\n"
		delta = "event: response.output_text.delta\n" +
			`data: {"type":"response.output_text.delta","delta":"partial-delta"}` + "\n\n"
		completedEvent = "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","created_at":1,"output":[{"type":"image_generation_call","id":"img_1","result":"ZmFrZQ==","size":"1024x1024"}],"usage":{"input_tokens":19,"output_tokens":7,"total_tokens":26}}}`
		truncatedCompletedJSON = `data: {"type":"response.completed","response":{"id":"resp_1",`
		truncatedFailedJSON    = `data: {"type":"response.failed","response":{"id":"resp_1","error":{"code":"server_error"`
		headerOnlyCompleted    = "event: response.completed\n"
	)

	type modeCase struct {
		name        string
		passthrough bool
		intervalSec int
	}
	modes := []modeCase{
		{name: "passthrough", passthrough: true},
		{name: "ordinary_sync", passthrough: false, intervalSec: 0},
		{name: "ordinary_async", passthrough: false, intervalSec: 30},
	}

	runStream := func(
		t *testing.T,
		mode modeCase,
		gatewayCfg config.GatewayConfig,
		body io.ReadCloser,
		setup func(*gin.Context),
	) (rec *httptest.ResponseRecorder, c *gin.Context, usage *OpenAIUsage, imageCount int, terminal string, err error) {
		t.Helper()
		gin.SetMode(gin.TestMode)
		rec = httptest.NewRecorder()
		c, _ = gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		if setup != nil {
			setup(c)
		}
		gatewayCfg.StreamDataIntervalTimeout = mode.intervalSec
		svc := &OpenAIGatewayService{
			cfg:           &config.Config{Gateway: gatewayCfg},
			toolCorrector: NewCodexToolCorrector(),
		}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       body,
		}
		account := &Account{ID: 1414, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Name: "v14-t14-test"}
		if mode.passthrough {
			res, runErr := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
			if res != nil {
				return rec, c, res.usage, res.imageCount, res.upstreamTerminalEvent, runErr
			}
			return rec, c, nil, 0, "", runErr
		}
		res, runErr := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
		if res != nil {
			return rec, c, res.usage, res.imageCount, res.upstreamTerminalEvent, runErr
		}
		return rec, c, nil, 0, "", runErr
	}

	t.Run("stop_noblank_after_delta_discards_unclosed_terminal", func(t *testing.T) {
		payloads := []struct {
			name string
			tail string
		}{
			{name: "no_trailing_lf", tail: completedEvent},
			{name: "single_trailing_lf", tail: completedEvent + "\n"},
			{name: "unclosed_done_no_lf", tail: "data: [DONE]"},
			{name: "unclosed_done_single_lf", tail: "data: [DONE]\n"},
			{name: "mid_json_truncated_completed", tail: truncatedCompletedJSON},
			{name: "mid_json_truncated_failed", tail: truncatedFailedJSON},
			{name: "header_only_completed", tail: headerOnlyCompleted},
		}
		for _, mode := range modes {
			for _, p := range payloads {
				t.Run(mode.name+"/"+p.name, func(t *testing.T) {
					body := &passthroughFlushTestErrorBody{
						payload: []byte(created + delta + p.tail),
						err:     io.ErrUnexpectedEOF,
					}
					rec, c, usage, imageCount, terminal, err := runStream(t, mode, config.GatewayConfig{}, body, nil)
					require.ErrorIs(t, err, io.ErrUnexpectedEOF)
					var failoverErr *UpstreamFailoverError
					require.False(t, errors.As(err, &failoverErr), "post-output read error must not fail over")
					require.False(t, ResponsesTerminalEventWritten(c))
					require.Empty(t, terminal)
					require.NotNil(t, usage)
					require.Zero(t, usage.InputTokens)
					require.Zero(t, usage.OutputTokens)
					require.Zero(t, imageCount)

					wire := rec.Body.String()
					require.Contains(t, wire, `"delta":"partial-delta"`)
					require.NotContains(t, wire, "event: response.completed")
					require.NotContains(t, wire, `"type":"response.completed"`)
					require.NotContains(t, wire, `"type":"response.failed"`)
					require.NotContains(t, wire, "[DONE]")
					if !mode.passthrough {
						require.Contains(t, wire, "event: error\n")
					}
				})
			}
		}
	})

	t.Run("over_lines_after_delta_discards_unclosed_event", func(t *testing.T) {
		var oversized strings.Builder
		for i := range 12 {
			if i == 0 {
				fmt.Fprintf(&oversized, "data: y%d\n", i)
			} else {
				fmt.Fprintf(&oversized, "y%d\n", i)
			}
		}
		oversized.WriteString("\n")
		for _, mode := range modes {
			t.Run(mode.name, func(t *testing.T) {
				rec, c, _, _, _, err := runStream(
					t,
					mode,
					config.GatewayConfig{SSEEventMaxLines: 5},
					io.NopCloser(strings.NewReader(created+delta+oversized.String())),
					nil,
				)
				require.ErrorIs(t, err, errSSETransportLimit)
				require.ErrorIs(t, err, bufio.ErrTooLong)
				require.False(t, ResponsesTerminalEventWritten(c))

				wire := rec.Body.String()
				require.Contains(t, wire, `"delta":"partial-delta"`)
				for i := range 12 {
					require.NotContains(t, wire, fmt.Sprintf("y%d", i))
				}
				if !mode.passthrough {
					require.Contains(t, wire, "event: error\n")
					require.Contains(t, wire, "response_too_large")
				}
			})
		}
	})

	t.Run("pre_output_unclosed_terminal_rolls_back_for_failover", func(t *testing.T) {
		for _, mode := range modes {
			for _, tail := range []string{completedEvent, completedEvent + "\n"} {
				name := mode.name + "/no_lf"
				if strings.HasSuffix(tail, "\n") {
					name = mode.name + "/single_lf"
				}
				t.Run(name, func(t *testing.T) {
					body := &passthroughFlushTestErrorBody{
						payload: []byte(created + tail),
						err:     io.ErrUnexpectedEOF,
					}
					rec, c, usage, imageCount, terminal, err := runStream(t, mode, config.GatewayConfig{}, body, nil)
					var failoverErr *UpstreamFailoverError
					require.ErrorAs(t, err, &failoverErr)
					require.Empty(t, rec.Body.String(), "rolled-back pre-output stream must write zero bytes downstream")
					require.False(t, ResponsesTerminalEventWritten(c))
					require.Empty(t, terminal)
					require.NotNil(t, usage)
					require.Zero(t, usage.InputTokens)
					require.Zero(t, usage.OutputTokens)
					require.Zero(t, imageCount)
				})
			}
		}
	})

	t.Run("ordinary_continuation_recovers_after_unclosed_completed_rollback", func(t *testing.T) {
		const itemAdded = `data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}` + "\n\n"
		const partAdded = `data: {"type":"response.content_part.added","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}` + "\n\n"
		const textDelta = `data: {"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"hello"}` + "\n\n"
		var sc *StreamContinuation
		body := &passthroughFlushTestErrorBody{
			payload: []byte(created + itemAdded + partAdded + textDelta + completedEvent),
			err:     io.ErrUnexpectedEOF,
		}
		rec, c, _, _, _, err := runStream(t, modeCase{name: "ordinary_sync"}, config.GatewayConfig{}, body, func(ctx *gin.Context) {
			sc = AttachStreamContinuation(ctx)
		})
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, GatewayFailureReasonStreamInterrupted, failoverErr.Reason)
		require.True(t, sc.Active())
		require.True(t, sc.Recoverable(), "rolling back unclosed response.completed must restore continuation recoverability")
		require.Equal(t, "hello", sc.EmittedText())
		require.False(t, ResponsesTerminalEventWritten(c))
		require.Contains(t, rec.Body.String(), `"delta":"hello"`)
		require.NotContains(t, rec.Body.String(), `"type":"response.completed"`)
	})
}
