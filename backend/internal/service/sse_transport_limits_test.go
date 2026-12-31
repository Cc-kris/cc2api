package service

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSSEQueueBudgetBackpressureAndCancellation(t *testing.T) {
	cfg := &config.Config{Gateway: config.GatewayConfig{SSEQueueMaxBytes: 64}}
	budget := newSSEQueueBudget(cfg)
	done := make(chan struct{})
	require.True(t, budget.acquire(48, done))
	acquired := make(chan bool, 1)
	go func() { acquired <- budget.acquire(32, done) }()
	select {
	case <-acquired:
		t.Fatal("queue accepted more bytes than its budget")
	case <-time.After(20 * time.Millisecond):
	}
	budget.release(48)
	require.True(t, <-acquired)
	budget.release(32)

	// Large image frames may occupy the budget alone, without reducing the
	// configured per-line limit to the (much smaller) queue budget.
	require.True(t, budget.acquire(1024, done))
	require.Equal(t, int64(64), budget.used.Load())
	go func() { acquired <- budget.acquire(1, done) }()
	select {
	case <-acquired:
		t.Fatal("queued another payload alongside an oversized frame")
	case <-time.After(20 * time.Millisecond):
	}
	close(done)
	select {
	case ok := <-acquired:
		require.False(t, ok)
	case <-time.After(time.Second):
		t.Fatal("cancellation did not release queue producer")
	}
	budget.release(1024)
	require.Zero(t, budget.used.Load())
	require.False(t, budget.acquire(1, done))
}

func TestBoundedSSESplitRejectsUndelimitedEvents(t *testing.T) {
	for _, tc := range []struct {
		name    string
		gateway config.GatewayConfig
		wire    string
	}{
		{"lines", config.GatewayConfig{SSEEventMaxLines: 4}, strings.Repeat(": keepalive\n", 5)},
		{"bytes", config.GatewayConfig{SSEEventMaxBytes: 20}, strings.Repeat("data: abcd\n", 3)},
		{"incomplete_line", config.GatewayConfig{SSEEventMaxBytes: 20}, "data: " + strings.Repeat("a", 32)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scanner := bufio.NewScanner(strings.NewReader(tc.wire))
			scanner.Split(newBoundedSSESplit(&config.Config{Gateway: tc.gateway}, 1<<20, nil))
			for scanner.Scan() {
			}
			require.ErrorIs(t, scanner.Err(), errSSETransportLimit)
			require.ErrorIs(t, scanner.Err(), bufio.ErrTooLong)
		})
	}
}

func TestBoundedSSESplitResetsAtEventBoundaryAndPreservesEOF(t *testing.T) {
	cfg := &config.Config{Gateway: config.GatewayConfig{SSEEventMaxBytes: 11, SSEEventMaxLines: 1}}
	scanner := bufio.NewScanner(strings.NewReader("data: abcd\n\ndata: last"))
	scanner.Split(newBoundedSSESplit(cfg, 1<<20, nil))
	var lines []string
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	require.NoError(t, scanner.Err())
	require.Equal(t, []string{"data: abcd", "", "data: last"}, lines)
}

func TestBoundedSSELineReaderPreservesLargeImageFrame(t *testing.T) {
	payload := "data: {\"b64_json\":\"" + strings.Repeat("A", 128<<10) + "\"}\r\n"
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 256 << 10, SSEQueueMaxBytes: 1024}}
	reader := newBoundedSSELineReader(strings.NewReader(payload+"\r\n"+"data: [DONE]"), cfg)
	line, err := reader.ReadLine()
	require.NoError(t, err)
	require.Equal(t, payload, string(line))
	line, err = reader.ReadLine()
	require.NoError(t, err)
	require.Equal(t, "\r\n", string(line))
	line, err = reader.ReadLine()
	require.ErrorIs(t, err, io.EOF)
	require.Equal(t, "data: [DONE]", string(line))
}

func TestBoundedSSELineReaderRejectsOversizeWithoutTruncatedPrefix(t *testing.T) {
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 4096, SSEEventMaxBytes: 8192}}
	reader := newBoundedSSELineReader(strings.NewReader("data: "+strings.Repeat("A", 64<<10)), cfg)
	line, err := reader.ReadLine()
	require.Nil(t, line)
	require.ErrorIs(t, err, errSSETransportLimit)
}

func TestGatewayStreamingUndelimitedEventFailsWithoutSuccessfulTerminal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newStreamingResponseTestGatewayService()
	svc.cfg.Gateway.SSEEventMaxLines = 4
	svc.cfg.Gateway.SSEQueueMaxBytes = 128
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	wire := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3}}}\n\n" + strings.Repeat(": malformed event\n", 5) + "\ndata: {\"type\":\"message_stop\"}\n\n"
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))}
	defer func() { _ = resp.Body.Close() }()
	result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	require.ErrorIs(t, err, errSSETransportLimit)
	require.NotNil(t, result)
	require.Equal(t, 3, result.usage.InputTokens)
	require.Contains(t, rec.Body.String(), "response_too_large")
	require.NotContains(t, rec.Body.String(), "message_stop")
}

func TestAnthropicNativePumpLargeLineBudgetAndStop(t *testing.T) {
	cfg := &config.Config{Gateway: config.GatewayConfig{SSEQueueMaxBytes: 64}}
	body := io.NopCloser(strings.NewReader(strings.Repeat(strings.Repeat("x", 1024)+"\n", 32)))
	scanner := bufio.NewScanner(body)
	pump := newAnthropicNativeLinePump(scanner, body, time.Second, cfg)
	require.True(t, pump.Scan())
	require.Len(t, pump.Text(), 1024)
	require.Zero(t, pump.queueBudget.used.Load())
	pump.stop()
}

func TestSSETransportDefaultsAndFirstOutputGuardCompose(t *testing.T) {
	require.Equal(t, int64(defaultSSEQueueMaxBytes), newSSEQueueBudget(&config.Config{}).limit)
	limits := newSSEEventLimits(&config.Config{}, 1234)
	require.Equal(t, int64(1234), limits.maxBytes)
	require.Equal(t, defaultSSEEventMaxLines, limits.maxLines)
	innerErr := errors.New("pre-output guard")
	scanner := bufio.NewScanner(strings.NewReader("data: test\n"))
	scanner.Split(newBoundedSSESplit(nil, 1024, func([]byte, bool) (int, []byte, error) { return 0, nil, innerErr }))
	require.False(t, scanner.Scan())
	require.ErrorIs(t, scanner.Err(), innerErr)
}

func TestSSEConfiguredLargeFrameLimitRemainsAvailable(t *testing.T) {
	defaults := newBoundedSSELineReader(strings.NewReader(""), nil)
	require.Equal(t, 500<<20, defaults.maxLineSize)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 64 << 20}}
	configured := newBoundedSSELineReader(strings.NewReader(""), cfg)
	require.Equal(t, 64<<20, configured.maxLineSize)
	require.Equal(t, int64(64<<20), configured.limits.maxBytes)
}

type sseTransportFailureReader struct{ err error }

func (r sseTransportFailureReader) Read([]byte) (int, error) { return 0, r.err }

func TestAnthropicCompatTransportFailureNeverFinalizesSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxLines: 4, SSEQueueMaxBytes: 128}}
	gateway := &GatewayService{cfg: cfg}
	openai := &OpenAIGatewayService{cfg: cfg}
	mapping := apicompat.ResponsesClientToolMapping{}
	calls := []struct {
		name           string
		stream         bool
		expectResUsage bool
		call           func(*http.Response, *gin.Context) (int, error)
	}{
		{"gateway_cc_buffered", false, true, func(resp *http.Response, c *gin.Context) (int, error) {
			r, e := gateway.handleCCBufferedFromAnthropic(resp, c, "m", "m", nil, time.Now())
			if r == nil {
				return 0, e
			}
			return r.Usage.InputTokens, e
		}},
		{"gateway_responses_buffered", false, true, func(resp *http.Response, c *gin.Context) (int, error) {
			r, e := gateway.handleResponsesBufferedStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
			if r == nil {
				return 0, e
			}
			return r.Usage.InputTokens, e
		}},
		{"gateway_cc_stream", true, true, func(resp *http.Response, c *gin.Context) (int, error) {
			r, e := gateway.handleCCStreamingFromAnthropic(resp, c, "m", "m", nil, time.Now(), true)
			if r == nil {
				return 0, e
			}
			return r.Usage.InputTokens, e
		}},
		{"gateway_responses_stream", true, true, func(resp *http.Response, c *gin.Context) (int, error) {
			r, e := gateway.handleResponsesStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
			if r == nil {
				return 0, e
			}
			return r.Usage.InputTokens, e
		}},
		{"native_cc_stream", true, false, func(resp *http.Response, c *gin.Context) (int, error) {
			r, e := openai.streamNativeAnthropicToChat(context.Background(), c, resp, "m", "m", "m", time.Now())
			if r == nil {
				return 0, e
			}
			return r.Usage.InputTokens, e
		}},
		{"native_responses_stream", true, false, func(resp *http.Response, c *gin.Context) (int, error) {
			r, e := openai.streamNativeAnthropicToResponses(context.Background(), c, resp, "m", "m", "m", time.Now())
			if r == nil {
				return 0, e
			}
			return r.Usage.InputTokens, e
		}},
	}
	prefix := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_test\",\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n"
	for _, call := range calls {
		for _, failure := range []string{"event_limit", "cancel", "truncated"} {
			t.Run(call.name+"/"+failure, func(t *testing.T) {
				var tail io.Reader
				switch failure {
				case "event_limit":
					tail = strings.NewReader(strings.Repeat(": missing delimiter\n", 5))
				case "cancel":
					tail = sseTransportFailureReader{context.Canceled}
				default:
					tail = strings.NewReader("")
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(io.MultiReader(strings.NewReader(prefix), tail))}
				defer func() { _ = resp.Body.Close() }()
				usage, err := call.call(resp, c)
				require.Error(t, err)
				if failure == "event_limit" {
					require.ErrorIs(t, err, errSSETransportLimit)
				}
				if failure == "cancel" {
					require.ErrorIs(t, err, context.Canceled)
				}
				if call.expectResUsage {
					require.Equal(t, 3, usage)
				}
				if !call.stream {
					require.Equal(t, http.StatusBadGateway, rec.Code)
				}
				require.NotContains(t, rec.Body.String(), "response.completed")
				require.NotContains(t, rec.Body.String(), "data: [DONE]")
			})
		}
	}
}

func TestImageStreamLimitDoesNotFinalizePendingTerminal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, async := range []bool{false, true} {
		for _, oauth := range []bool{false, true} {
			name := "direct"
			if oauth {
				name = "responses"
			}
			if async {
				name += "_async"
			} else {
				name += "_sync"
			}
			t.Run(name, func(t *testing.T) {
				cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 1024, SSEQueueMaxBytes: 128}}
				if async {
					cfg.Gateway.ImageStreamDataIntervalTimeout = 1
				}
				svc := &OpenAIGatewayService{cfg: cfg}
				wire := "data: {\"type\":\"image_generation.completed\",\"b64_json\":\"AA==\"}\n"
				if oauth {
					wire = "data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\"}]}}\n"
				}
				wire += ":" + strings.Repeat("x", 2048)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))}
				defer func() { _ = resp.Body.Close() }()
				var err error
				if oauth {
					_, _, _, _, err = svc.handleOpenAIImagesOAuthStreamingResponse(resp, c, time.Now(), "b64_json", "image_generation", "gpt-image-2")
				} else {
					_, _, _, _, err = svc.handleOpenAIImagesStreamingResponse(resp, c, time.Now(), &OpenAIImagesRequest{Model: "gpt-image-2", ResponseFormat: "b64_json"})
				}
				require.ErrorIs(t, err, errSSETransportLimit)
				require.NotContains(t, rec.Body.String(), "image_generation.completed")
				require.NotContains(t, rec.Body.String(), "response.completed")
			})
		}
	}
}

func TestSSEDetachUpstreamContextWiresBoundedDrain(t *testing.T) {
	t.Run("stream_detach_starts_drain_only_after_client_cancel", func(t *testing.T) {
		clientCtx, cancelClient := context.WithCancel(context.Background())
		defer cancelClient()

		upstreamCtx, release := detachUpstreamContext(clientCtx, 40*time.Millisecond)
		defer release()
		defer ReleaseDetachedUpstreamContext(upstreamCtx)

		trace := httptrace.ContextClientTrace(upstreamCtx)
		require.NotNil(t, trace)
		require.NotNil(t, trace.GotFirstResponseByte)
		trace.GotFirstResponseByte()

		attemptCtx, cancelAttempt := pkghttputil.NewUpstreamAttemptContext(upstreamCtx, time.Second)
		defer cancelAttempt()

		// While the client stays connected, the drain budget does not start.
		time.Sleep(60 * time.Millisecond)
		require.NoError(t, attemptCtx.Err())

		// Once the client disconnects, the bounded drain window cancels the attempt.
		cancelClient()
		select {
		case <-attemptCtx.Done():
		case <-time.After(time.Second):
			t.Fatal("attempt context was not cancelled when bounded drain expired")
		}
	})

	t.Run("image_detach_starts_drain_only_after_client_cancel", func(t *testing.T) {
		clientCtx, cancelClient := context.WithCancel(context.Background())
		defer cancelClient()

		upstreamCtx, release := openAIImagesDetachUpstreamContext(clientCtx, 40*time.Millisecond)
		defer release()

		attemptCtx, cancelAttempt := pkghttputil.NewUpstreamAttemptContext(upstreamCtx, time.Second)
		defer cancelAttempt()

		// Live image generation is not killed by the drain window while client stays connected.
		time.Sleep(60 * time.Millisecond)
		require.NoError(t, attemptCtx.Err())

		// After client disconnects, the image drain window cancels the attempt.
		cancelClient()
		select {
		case <-attemptCtx.Done():
		case <-time.After(time.Second):
			t.Fatal("image attempt context was not cancelled when bounded drain expired")
		}
	})
}

func TestAnthropicCompatTerminalResetAndExplicitErrorPriority(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxLines: 4, SSEQueueMaxBytes: 128}}
	gateway := &GatewayService{cfg: cfg}
	mapping := apicompat.ResponsesClientToolMapping{}

	t.Run("message_start_resets_sawTerminal", func(t *testing.T) {
		wire := "" +
			"event: message_start\n" +
			"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_a\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n" +
			"event: message_delta\n" +
			"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
			"event: message_start\n" +
			"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_b\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":4}}}\n\n" +
			"event: content_block_start\n" +
			"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\n" +
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n"

		for _, tc := range []struct {
			name   string
			stream bool
			call   func(*http.Response, *gin.Context) (*ForwardResult, error)
		}{
			{"cc_buffered", false, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleCCBufferedFromAnthropic(resp, c, "m", "m", nil, time.Now())
			}},
			{"responses_buffered", false, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleResponsesBufferedStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
			}},
			{"cc_stream", true, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleCCStreamingFromAnthropic(resp, c, "m", "m", nil, time.Now(), true)
			}},
			{"responses_stream", true, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleResponsesStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))}
				defer func() { _ = resp.Body.Close() }()

				res, err := tc.call(resp, c)
				require.Error(t, err)
				require.NotNil(t, res)
				if !tc.stream {
					require.Equal(t, http.StatusBadGateway, rec.Code)
				}
				require.NotContains(t, rec.Body.String(), "response.completed")
				require.NotContains(t, rec.Body.String(), "data: [DONE]")
			})
		}
	})

	t.Run("explicit_error_after_stop_reason_takes_precedence", func(t *testing.T) {
		wire := "" +
			"event: message_start\n" +
			"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_err\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n" +
			"event: content_block_start\n" +
			"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\n" +
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n" +
			"event: message_delta\n" +
			"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
			"event: error\n" +
			"data: {\"error\":{\"type\":\"overloaded_error\",\"message\":\"upstream overloaded\"}}\n\n"

		for _, tc := range []struct {
			name   string
			stream bool
			call   func(*http.Response, *gin.Context) (*ForwardResult, error)
		}{
			{"cc_buffered", false, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleCCBufferedFromAnthropic(resp, c, "m", "m", nil, time.Now())
			}},
			{"responses_buffered", false, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleResponsesBufferedStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
			}},
			{"cc_stream", true, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleCCStreamingFromAnthropic(resp, c, "m", "m", nil, time.Now(), true)
			}},
			{"responses_stream", true, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleResponsesStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))}
				defer func() { _ = resp.Body.Close() }()

				_, err := tc.call(resp, c)
				require.Error(t, err)
				var sseErr *sseStreamErrorEventError
				require.ErrorAs(t, err, &sseErr)
				if !tc.stream {
					require.Equal(t, http.StatusBadGateway, rec.Code)
				} else if tc.name == "responses_stream" {
					require.Contains(t, rec.Body.String(), "response.failed")
				}
				require.NotContains(t, rec.Body.String(), "response.completed")
				require.NotContains(t, rec.Body.String(), "data: [DONE]")
			})
		}
	})

	t.Run("transport_limit_after_closed_stop_reason_takes_precedence", func(t *testing.T) {
		wire := "" +
			"event: message_start\n" +
			"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_lim_after_term\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n" +
			"event: content_block_start\n" +
			"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\n" +
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n" +
			"event: message_delta\n" +
			"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
			": x1\n: x2\n: x3\n: x4\n: x5\n\n"

		for _, tc := range []struct {
			name   string
			stream bool
			call   func(*http.Response, *gin.Context) (*ForwardResult, error)
		}{
			{"cc_buffered", false, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleCCBufferedFromAnthropic(resp, c, "m", "m", nil, time.Now())
			}},
			{"responses_buffered", false, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleResponsesBufferedStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
			}},
			{"cc_stream", true, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleCCStreamingFromAnthropic(resp, c, "m", "m", nil, time.Now(), true)
			}},
			{"responses_stream", true, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
				return gateway.handleResponsesStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))}
				defer func() { _ = resp.Body.Close() }()

				_, err := tc.call(resp, c)
				require.ErrorIs(t, err, errSSETransportLimit)
				if !tc.stream {
					require.Equal(t, http.StatusBadGateway, rec.Code)
				}
				require.Contains(t, rec.Body.String(), "response_too_large")
				require.NotContains(t, rec.Body.String(), "response.completed")
				require.NotContains(t, rec.Body.String(), "data: [DONE]")
			})
		}
	})

	t.Run("unterminated_and_oversized_terminal_frames_rejected", func(t *testing.T) {
		head := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_f\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\n\n"
		for _, sub := range []struct {
			name      string
			tail      string
			wantLimit bool
		}{
			{"message_stop_single_newline_no_blank_line", "event: message_stop\ndata: {\"type\":\"message_stop\"}\n", false},
			{"message_stop_no_newline_eof", "event: message_stop\ndata: {\"type\":\"message_stop\"}", false},
			{"stop_reason_single_newline_no_blank_line", "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n", false},
			{"done_single_newline_no_blank_line", "data: [DONE]\n", false},
			{"same_frame_exceeds_line_limit", "event: message_stop\ndata: {\"type\":\"message_stop\"}\n: x1\n: x2\n: x3\n\n", true},
		} {
			for _, tc := range []struct {
				name   string
				stream bool
				call   func(*http.Response, *gin.Context) (*ForwardResult, error)
			}{
				{"cc_buffered", false, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
					return gateway.handleCCBufferedFromAnthropic(resp, c, "m", "m", nil, time.Now())
				}},
				{"responses_buffered", false, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
					return gateway.handleResponsesBufferedStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
				}},
				{"cc_stream", true, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
					return gateway.handleCCStreamingFromAnthropic(resp, c, "m", "m", nil, time.Now(), true)
				}},
				{"responses_stream", true, func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
					return gateway.handleResponsesStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
				}},
			} {
				t.Run(tc.name+"/"+sub.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
					resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(head + sub.tail))}
					defer func() { _ = resp.Body.Close() }()

					_, err := tc.call(resp, c)
					require.Error(t, err)
					if sub.wantLimit {
						require.ErrorIs(t, err, errSSETransportLimit)
					} else {
						require.ErrorContains(t, err, "missing terminal event")
					}
					if !tc.stream {
						require.Equal(t, http.StatusBadGateway, rec.Code)
					} else if !sub.wantLimit {
						require.Contains(t, rec.Body.String(), "stream_incomplete")
					}
					require.NotContains(t, rec.Body.String(), "response.completed")
					require.NotContains(t, rec.Body.String(), "data: [DONE]")
				})
			}
		}
	})
}

func TestAnthropicBufferedFailureZeroUsageReturnsNilResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxLines: 4}}
	gateway := &GatewayService{cfg: cfg}
	mapping := apicompat.ResponsesClientToolMapping{}

	zeroUsageWire := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_z\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":0,\"output_tokens\":0}}}\n\n"
	nonzeroUsageWire := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_nz\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n"

	for _, route := range []struct {
		name string
		call func(*http.Response, *gin.Context) (*ForwardResult, error)
	}{
		{"cc_buffered", func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
			return gateway.handleCCBufferedFromAnthropic(resp, c, "m", "m", nil, time.Now())
		}},
		{"responses_buffered", func(resp *http.Response, c *gin.Context) (*ForwardResult, error) {
			return gateway.handleResponsesBufferedStreamingResponse(resp, c, "m", "m", nil, time.Now(), mapping)
		}},
	} {
		t.Run(route.name+"/zero_usage_returns_nil_result", func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(zeroUsageWire))}
			defer func() { _ = resp.Body.Close() }()

			res, err := route.call(resp, c)
			require.Error(t, err)
			require.Nil(t, res, "buffered failure with zero observed tokens must return nil result")
			require.Equal(t, http.StatusBadGateway, rec.Code)
		})

		t.Run(route.name+"/partial_usage_returns_result", func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(nonzeroUsageWire))}
			defer func() { _ = resp.Body.Close() }()

			res, err := route.call(resp, c)
			require.Error(t, err)
			require.NotNil(t, res, "buffered failure with observed tokens must preserve partial usage")
			require.Equal(t, 5, res.Usage.InputTokens)
			require.Equal(t, http.StatusBadGateway, rec.Code)
		})
	}
}
