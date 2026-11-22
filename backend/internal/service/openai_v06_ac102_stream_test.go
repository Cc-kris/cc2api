package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	ac102Text       = "data: {\"id\":\"chatcmpl-ac102\",\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n"
	ac102Usage      = "data: {\"id\":\"chatcmpl-ac102\",\"choices\":[],\"usage\":{\"prompt_tokens\":21,\"completion_tokens\":8,\"prompt_tokens_details\":{\"cached_tokens\":4}}}\n\n"
	ac102EmptyUsage = "data: {\"id\":\"chatcmpl-ac102\",\"choices\":[],\"usage\":{}}\n\n"
	ac102Done       = "data: [DONE]\n\n"
)

func streamMessagesAC102(c *gin.Context, body io.ReadCloser) (*OpenAIForwardResult, error) {
	return (&OpenAIGatewayService{}).handleAnthropicFromRawChatCompletionsStream(&http.Response{
		Header: http.Header{"X-Request-Id": {"req-ac102"}}, Body: body,
	}, c, "public-model", "billing-model", "upstream-model", time.Now())
}

func requireMessagesAC102Usage(t *testing.T, result *OpenAIForwardResult) {
	t.Helper()
	require.NotNil(t, result)
	require.Equal(t, "req-ac102", result.RequestID)
	require.Equal(t, "chatcmpl-ac102", result.ResponseID)
	require.Equal(t, "public-model", result.Model)
	require.Equal(t, "billing-model", result.BillingModel)
	require.Equal(t, "upstream-model", result.UpstreamModel)
	require.True(t, result.Stream)
	require.NotNil(t, result.FirstTokenMs)
	require.Equal(t, OpenAIUsage{InputTokens: 21, OutputTokens: 8, CacheReadInputTokens: 4}, result.Usage)
}

type ac102ReadError struct{ err error }

func (r ac102ReadError) Read([]byte) (int, error) { return 0, r.err }

func TestAnthropicChatFallbackAC102_CommittedFailuresPreservePartialResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	readErr := errors.New("upstream read failed")
	for _, tc := range []struct {
		name, suffix string
		tail         io.Reader
		want         string
	}{
		{"read", "", ac102ReadError{readErr}, "read chat completions stream"},
		{"read_after_empty_usage", ac102EmptyUsage, ac102ReadError{readErr}, "read chat completions stream"},
		{"parse", "", strings.NewReader("data: not-json\n\n"), "parse chat completions stream event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			result, err := streamMessagesAC102(c, io.NopCloser(io.MultiReader(strings.NewReader(ac102Text+ac102Usage+tc.suffix), tc.tail)))
			require.ErrorContains(t, err, "stream usage incomplete")
			require.ErrorContains(t, err, tc.want)
			if strings.HasPrefix(tc.name, "read") {
				require.ErrorIs(t, err, readErr)
			}
			requireMessagesAC102Usage(t, result)
			require.Contains(t, w.Body.String(), `"text":"first"`)
			require.NotContains(t, w.Body.String(), "event: message_delta")
			require.NotContains(t, w.Body.String(), "event: message_stop")
		})
	}
}

func TestAnthropicChatFallbackAC102_EmptyTrailingUsageKeepsTerminalUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	result, err := streamMessagesAC102(c, io.NopCloser(strings.NewReader(ac102Text+ac102Usage+ac102EmptyUsage+ac102Done)))
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_delta\n"))
	require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop\n"))
	_, terminal, ok := strings.Cut(w.Body.String(), "event: message_delta\n")
	require.True(t, ok)
	payload := strings.SplitN(strings.TrimPrefix(terminal, "data: "), "\n", 2)[0]
	require.EqualValues(t, 17, gjson.Get(payload, "usage.input_tokens").Int())
	require.EqualValues(t, 8, gjson.Get(payload, "usage.output_tokens").Int())
	require.EqualValues(t, 4, gjson.Get(payload, "usage.cache_read_input_tokens").Int())
	requireMessagesAC102Usage(t, result)
}

func TestAnthropicChatFallbackAC102_WriteFailureDrainsThroughDone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := &disconnectOnMarkerResponseWriter{ResponseRecorder: httptest.NewRecorder(), marker: `"text":"second"`}
	c, _ := gin.CreateTestContext(w)
	second := strings.Replace(ac102Text, `"first"`, `"second"`, 1)
	// Anything after DONE belongs outside this stream, even if already buffered.
	body := ac102Text + second + ac102Usage + ac102Done + "data: not-json\n\n"
	result, err := streamMessagesAC102(c, io.NopCloser(strings.NewReader(body)))
	require.NoError(t, err)
	requireMessagesAC102Usage(t, result)
	require.True(t, w.failed)
	require.Zero(t, w.writesAfterError)
	require.Zero(t, w.flushesAfterError)
	require.Contains(t, w.Body.String(), `"text":"first"`)
	require.NotContains(t, w.Body.String(), `"text":"second"`)
	require.NotContains(t, w.Body.String(), "event: message_stop")
}

type ac102FlushWriter struct {
	*httptest.ResponseRecorder
	flushed chan struct{}
}

func (w *ac102FlushWriter) Flush() {
	w.ResponseRecorder.Flush()
	select {
	case <-w.flushed:
	default:
		close(w.flushed)
	}
}

func TestAnthropicChatFallbackAC102_ClientCancellationDrainsUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &ac102FlushWriter{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{})}
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
	body, upstream := io.Pipe()
	defer body.Close()
	defer upstream.Close()
	go func() {
		defer upstream.Close()
		if _, err := io.WriteString(upstream, ac102Text); err != nil {
			return
		}
		select {
		case <-w.flushed:
		case <-time.After(3 * time.Second):
			_ = upstream.CloseWithError(errors.New("test timed out waiting for first flush"))
			return
		}
		cancel()
		second := strings.Replace(ac102Text, `"first"`, `"second"`, 1)
		_, _ = io.WriteString(upstream, second+ac102Usage+ac102Done)
	}()
	result, err := streamMessagesAC102(c, body)
	require.NoError(t, err)
	requireMessagesAC102Usage(t, result)
	require.Contains(t, w.Body.String(), `"text":"first"`)
	require.NotContains(t, w.Body.String(), `"text":"second"`)
	require.NotContains(t, w.Body.String(), "event: message_stop")
}

func TestAnthropicChatFallbackAC102_DisconnectDrainBound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalInterval := anthropicCompatDisconnectDrainInterval
	anthropicCompatDisconnectDrainInterval = 120 * time.Millisecond
	t.Cleanup(func() { anthropicCompatDisconnectDrainInterval = originalInterval })
	for _, tc := range []struct {
		name string
		busy bool
	}{{"stalled", false}, {"heartbeats", true}} {
		t.Run(tc.name, func(t *testing.T) {
			w := &disconnectOnMarkerResponseWriter{ResponseRecorder: httptest.NewRecorder(), marker: `"text":"second"`}
			c, _ := gin.CreateTestContext(w)
			body, upstream := io.Pipe()
			defer body.Close()
			defer upstream.Close()
			readClosed := make(chan struct{})
			guard := time.AfterFunc(3*time.Second, func() { _ = upstream.Close() })
			defer guard.Stop()
			go func() {
				defer close(readClosed)
				second := strings.Replace(ac102Text, `"first"`, `"second"`, 1)
				if _, err := io.WriteString(upstream, ac102Text+ac102Usage+second); err != nil {
					return
				}
				if !tc.busy {
					return
				}
				ticker := time.NewTicker(5 * time.Millisecond)
				defer ticker.Stop()
				for range ticker.C {
					if _, err := io.WriteString(upstream, ": keepalive\n\n"); err != nil {
						return
					}
				}
			}()
			result, err := streamMessagesAC102(c, body)
			require.ErrorIs(t, err, ErrAnthropicNativeStreamIdle)
			require.ErrorContains(t, err, "stream usage incomplete")
			requireMessagesAC102Usage(t, result)
			require.True(t, w.failed)
			require.Zero(t, w.writesAfterError)
			require.Zero(t, w.flushesAfterError)
			require.NotContains(t, w.Body.String(), "event: message_stop")
			select {
			case <-readClosed:
			case <-time.After(time.Second):
				t.Fatal("drain timeout did not close the upstream body")
			}
		})
	}
}

func TestAnthropicChatFallbackAC102_FinalizesToolsAndCleanEOF(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, done := range []bool{true, false} {
		name := "clean EOF"
		if done {
			name = "DONE"
		}
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			firstArgs := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_ac102","type":"function","function":{"name":"lookup","arguments":"{\"q\":"}}]}}]}`
			lastArgs := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ok\"}"}}]},"finish_reason":"length"}]}`
			wire := ac102Text + firstArgs + "\n\n" + lastArgs + "\n\n" + ac102Usage
			if done {
				wire += ac102Done
			}
			result, err := streamMessagesAC102(c, io.NopCloser(strings.NewReader(wire)))
			require.NoError(t, err)
			requireMessagesAC102Usage(t, result)
			var eventTypes []string
			var arguments strings.Builder
			for _, line := range strings.Split(w.Body.String(), "\n") {
				if data, ok := extractOpenAISSEDataLine(line); ok {
					event := gjson.Parse(data)
					kind := event.Get("type").String()
					eventTypes = append(eventTypes, kind)
					arguments.WriteString(event.Get("delta.partial_json").String())
					if kind == "message_start" {
						require.Equal(t, "public-model", event.Get("message.model").String())
					}
					if kind == "message_delta" {
						require.Equal(t, "max_tokens", event.Get("delta.stop_reason").String())
						require.EqualValues(t, 8, event.Get("usage.output_tokens").Int())
					}
				}
			}
			require.Equal(t, []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop",
				"content_block_start", "content_block_delta", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}, eventTypes)
			require.JSONEq(t, `{"q":"ok"}`, arguments.String())
		})
	}
}

func TestAnthropicChatFallbackAC102_EmptyDoneFramesWithoutMoreReads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	wire := io.MultiReader(strings.NewReader(ac102Done), ac102ReadError{errors.New("must not read past DONE")})
	result, err := streamMessagesAC102(c, io.NopCloser(wire))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Nil(t, result.FirstTokenMs)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_start"))
	require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop"))
}
