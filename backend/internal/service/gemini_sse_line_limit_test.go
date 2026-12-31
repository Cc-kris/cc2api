package service

import (
	"bufio"
	"bytes"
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

type geminiFailAfterPayloadReader struct {
	data *bytes.Reader
	err  error
}

func (r *geminiFailAfterPayloadReader) Read(p []byte) (int, error) {
	n, err := r.data.Read(p)
	if err == io.EOF {
		return n, r.err
	}
	return n, err
}

func (r *geminiFailAfterPayloadReader) Close() error { return nil }

func newGeminiSSETestResponse(body io.ReadCloser) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       body,
	}
}

func runGeminiStreamingPath(svc *GeminiMessagesCompatService, name string, c *gin.Context, resp *http.Response) error {
	switch name {
	case "native":
		_, err := svc.handleNativeStreamingResponse(c, resp, time.Now(), false, 0, &Account{ID: 1}, "")
		return err
	case "native_oauth":
		_, err := svc.handleNativeStreamingResponse(c, resp, time.Now(), true, 0, &Account{ID: 1}, "")
		return err
	case "messages":
		_, err := svc.handleStreamingResponse(c, resp, time.Now(), "gemini-2.5-pro")
		return err
	case "chat_completions":
		_, err := svc.handleChatCompletionsStreamingResponseFromGemini(c, resp, time.Now(), "gemini-2.5-pro", false, false)
		return err
	default:
		panic("unknown gemini streaming path: " + name)
	}
}

// Upstreams behind a custom base_url can stream a line that never ends. Every
// Gemini stream reader must stop at the configured line limit instead of
// buffering it, and must not forward a truncated prefix or fabricate a terminal.
func TestGeminiStreamsRejectOversizedUpstreamLines(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 256}}
	svc := &GeminiMessagesCompatService{cfg: cfg}
	oversized := `data: {"candidates":[{"content":{"parts":[{"text":"` + strings.Repeat("x", 4096)

	for _, name := range []string{"native", "native_oauth", "messages", "chat_completions"} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
			resp := newGeminiSSETestResponse(io.NopCloser(strings.NewReader(oversized)))

			err := runGeminiStreamingPath(svc, name, c, resp)
			require.Error(t, err)
			require.ErrorIs(t, err, bufio.ErrTooLong)
			require.ErrorIs(t, err, errSSETransportLimit)
			require.NotContains(t, w.Body.String(), "xxxx")
			require.NotContains(t, w.Body.String(), "message_stop")
			require.NotContains(t, w.Body.String(), "[DONE]")
		})
	}

	t.Run("collector_observed", func(t *testing.T) {
		var observed []string
		collected, usage, _, err := collectGeminiSSEObserved(cfg, strings.NewReader(oversized), false, func(raw []byte) {
			observed = append(observed, string(raw))
		})
		require.Error(t, err)
		require.ErrorIs(t, err, bufio.ErrTooLong)
		require.ErrorIs(t, err, errSSETransportLimit)
		require.Nil(t, collected)
		require.Nil(t, usage)
		require.Empty(t, observed)
	})

	t.Run("collector_wrapper", func(t *testing.T) {
		collected, usage, err := collectGeminiSSE(cfg, strings.NewReader(oversized), false)
		require.Error(t, err)
		require.ErrorIs(t, err, bufio.ErrTooLong)
		require.ErrorIs(t, err, errSSETransportLimit)
		require.Nil(t, collected)
		require.Nil(t, usage)
	})
}

// Oversized multi-line SSE events (exceeding SSEEventMaxLines or cumulative
// SSEEventMaxBytes where every single line is individually within MaxLineSize)
// must never leak earlier lines of the offending event to downstream or to the
// collector observer, while already-closed valid events remain intact.
func TestGeminiStreamsRejectOversizedUpstreamEventsWithoutLeakingPrefix(t *testing.T) {
	gin.SetMode(gin.TestMode)

	validClosedEvent := `data: {"candidates":[{"content":{"parts":[{"text":"valid-first"}],"role":"model"}}]}` + "\n\n"
	leakedPrefixLine := `data: {"candidates":[{"content":{"parts":[{"text":"leaked-prefix"}],"role":"model"}}]}` + "\n"
	afterLimitEvent := `data: {"candidates":[{"content":{"parts":[{"text":"after-limit"}],"role":"model"},"finishReason":"STOP"}]}` + "\n\n"

	cases := []struct {
		name string
		cfg  *config.Config
		wire string
	}{
		{
			name: "exceeds_event_max_lines",
			cfg:  &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 1024, SSEEventMaxLines: 4, SSEEventMaxBytes: 4096}},
			// E1 closed; E2 has 1 valid data line + 4 short keepalive lines (=5 > 4) before blank line.
			wire: validClosedEvent +
				leakedPrefixLine +
				strings.Repeat(": keepalive-line\n", 4) +
				"\n" +
				afterLimitEvent,
		},
		{
			name: "exceeds_event_max_bytes_with_individually_valid_lines",
			cfg:  &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 256, SSEEventMaxLines: 16, SSEEventMaxBytes: 180}},
			// E1 closed (~90B < 180B); E2 line 1 (~90B < 256B) + line 2 (~115B < 256B) => ~205B > 180B.
			wire: validClosedEvent +
				leakedPrefixLine +
				": " + strings.Repeat("p", 112) + "\n" +
				"\n" +
				afterLimitEvent,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &GeminiMessagesCompatService{cfg: tc.cfg}

			for _, pathName := range []string{"native", "native_oauth", "messages", "chat_completions"} {
				t.Run(pathName, func(t *testing.T) {
					w := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(w)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
					resp := newGeminiSSETestResponse(io.NopCloser(strings.NewReader(tc.wire)))

					err := runGeminiStreamingPath(svc, pathName, c, resp)
					require.Error(t, err)
					require.ErrorIs(t, err, bufio.ErrTooLong)
					require.ErrorIs(t, err, errSSETransportLimit)

					body := w.Body.String()
					require.Contains(t, body, "valid-first", "previously closed valid event must still be committed")
					require.NotContains(t, body, "leaked-prefix", "prefix of oversized unclosed event must never leak downstream")
					require.NotContains(t, body, "keepalive-line")
					require.NotContains(t, body, "after-limit")
					require.NotContains(t, body, "message_stop")
					require.NotContains(t, body, "[DONE]")
				})
			}

			t.Run("collector_observed", func(t *testing.T) {
				var observed []string
				collected, usage, _, err := collectGeminiSSEObserved(tc.cfg, strings.NewReader(tc.wire), false, func(raw []byte) {
					observed = append(observed, string(raw))
				})
				require.Error(t, err)
				require.ErrorIs(t, err, bufio.ErrTooLong)
				require.ErrorIs(t, err, errSSETransportLimit)
				require.Nil(t, collected)
				require.Nil(t, usage)
				require.Len(t, observed, 1)
				require.Contains(t, observed[0], "valid-first")
				require.NotContains(t, strings.Join(observed, "\n"), "leaked-prefix")
			})

			t.Run("collector_wrapper", func(t *testing.T) {
				collected, usage, err := collectGeminiSSE(tc.cfg, strings.NewReader(tc.wire), false)
				require.Error(t, err)
				require.ErrorIs(t, err, bufio.ErrTooLong)
				require.ErrorIs(t, err, errSSETransportLimit)
				require.Nil(t, collected)
				require.Nil(t, usage)
			})
		})
	}
}

// If a [DONE] line is followed within the SAME unclosed SSE event by lines that
// exceed event limits or a non-EOF read error, no path (especially the collector)
// may treat [DONE] as an early successful completion.
func TestGeminiStreamsRejectUnclosedDoneFollowedByLimitOrReadError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	validClosedEvent := `data: {"candidates":[{"content":{"parts":[{"text":"valid-first"}],"role":"model"}}]}` + "\n\n"
	unclosedDone := "data: [DONE]\n"

	cases := []struct {
		name      string
		cfg       *config.Config
		newReader func() io.ReadCloser
		wantErr   error
	}{
		{
			name: "done_then_exceeds_event_max_lines",
			cfg:  &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 1024, SSEEventMaxLines: 4, SSEEventMaxBytes: 4096}},
			newReader: func() io.ReadCloser {
				return io.NopCloser(strings.NewReader(validClosedEvent + unclosedDone + strings.Repeat(": extra\n", 4) + "\n"))
			},
			wantErr: errSSETransportLimit,
		},
		{
			name: "done_then_exceeds_event_max_bytes",
			cfg:  &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 256, SSEEventMaxLines: 16, SSEEventMaxBytes: 120}},
			newReader: func() io.ReadCloser {
				return io.NopCloser(strings.NewReader(validClosedEvent + unclosedDone + ": " + strings.Repeat("b", 120) + "\n\n"))
			},
			wantErr: errSSETransportLimit,
		},
		{
			name: "done_then_non_eof_read_error",
			cfg:  &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 1024}},
			newReader: func() io.ReadCloser {
				return &geminiFailAfterPayloadReader{
					data: bytes.NewReader([]byte(validClosedEvent + unclosedDone)),
					err:  io.ErrUnexpectedEOF,
				}
			},
			wantErr: io.ErrUnexpectedEOF,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &GeminiMessagesCompatService{cfg: tc.cfg}

			for _, pathName := range []string{"native", "native_oauth", "messages", "chat_completions"} {
				t.Run(pathName, func(t *testing.T) {
					w := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(w)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
					resp := newGeminiSSETestResponse(tc.newReader())

					err := runGeminiStreamingPath(svc, pathName, c, resp)
					require.Error(t, err)
					require.ErrorIs(t, err, tc.wantErr)
					if errors.Is(tc.wantErr, errSSETransportLimit) {
						require.ErrorIs(t, err, bufio.ErrTooLong)
					}

					body := w.Body.String()
					require.Contains(t, body, "valid-first")
					require.NotContains(t, body, "[DONE]")
					require.NotContains(t, body, "message_stop")
				})
			}

			t.Run("collector_observed", func(t *testing.T) {
				var observed []string
				collected, usage, _, err := collectGeminiSSEObserved(tc.cfg, tc.newReader(), false, func(raw []byte) {
					observed = append(observed, string(raw))
				})
				require.Error(t, err)
				require.ErrorIs(t, err, tc.wantErr)
				if errors.Is(tc.wantErr, errSSETransportLimit) {
					require.ErrorIs(t, err, bufio.ErrTooLong)
				}
				require.Nil(t, collected)
				require.Nil(t, usage)
				require.Len(t, observed, 1)
				require.Contains(t, observed[0], "valid-first")
			})

			t.Run("collector_wrapper", func(t *testing.T) {
				collected, usage, err := collectGeminiSSE(tc.cfg, tc.newReader(), false)
				require.Error(t, err)
				require.ErrorIs(t, err, tc.wantErr)
				require.Nil(t, collected)
				require.Nil(t, usage)
			})
		})
	}
}

// On a non-EOF upstream read error during an unclosed event (even when valid
// lines of that event were already read plus a trailing partial fragment), all
// four paths must discard the unclosed event and never synthesize a terminal.
func TestGeminiStreamsDiscardUnclosedEventOnNonEOFReadError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 4096}}
	svc := &GeminiMessagesCompatService{cfg: cfg}

	payload := `data: {"candidates":[{"content":{"parts":[{"text":"valid-first"}],"role":"model"}}]}` + "\n\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"unclosed-prefix"}],"role":"model"}}]}` + "\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"half-line`

	newFailingBody := func() io.ReadCloser {
		return &geminiFailAfterPayloadReader{
			data: bytes.NewReader([]byte(payload)),
			err:  io.ErrUnexpectedEOF,
		}
	}

	for _, pathName := range []string{"native", "native_oauth", "messages", "chat_completions"} {
		t.Run(pathName, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
			resp := newGeminiSSETestResponse(newFailingBody())

			err := runGeminiStreamingPath(svc, pathName, c, resp)
			require.Error(t, err)
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)

			body := w.Body.String()
			require.Contains(t, body, "valid-first")
			require.NotContains(t, body, "unclosed-prefix")
			require.NotContains(t, body, "half-line")
			require.NotContains(t, body, "message_stop")
			require.NotContains(t, body, "[DONE]")
		})
	}

	t.Run("collector_observed", func(t *testing.T) {
		var observed []string
		collected, usage, _, err := collectGeminiSSEObserved(cfg, newFailingBody(), false, func(raw []byte) {
			observed = append(observed, string(raw))
		})
		require.Error(t, err)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Nil(t, collected)
		require.Nil(t, usage)
		require.Len(t, observed, 1)
		require.Contains(t, observed[0], "valid-first")
		require.NotContains(t, strings.Join(observed, "\n"), "unclosed-prefix")
		require.NotContains(t, strings.Join(observed, "\n"), "half-line")
	})
}

func TestGeminiStreamsPreserveCRLFAndUnterminatedEOFLine(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: 4096}}
	svc := &GeminiMessagesCompatService{cfg: cfg}
	// First event closed with CRLF blank line; final event has no trailing newline before clean EOF.
	wire := `data: {"candidates":[{"content":{"parts":[{"text":"hello"}],"role":"model"}}]}` + "\r\n\r\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":" world"}],"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":7,"totalTokenCount":19}}`

	t.Run("native", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
		resp := newGeminiSSETestResponse(io.NopCloser(strings.NewReader(wire)))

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
		resp := newGeminiSSETestResponse(io.NopCloser(strings.NewReader(wire)))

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
		resp := newGeminiSSETestResponse(io.NopCloser(strings.NewReader(wire)))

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

	t.Run("collector_clean_eof", func(t *testing.T) {
		collected, usage, err := collectGeminiSSE(cfg, strings.NewReader(wire), false)
		require.NoError(t, err)
		require.Equal(t, 12, usage.InputTokens)
		require.Equal(t, 7, usage.OutputTokens)
		raw, err := json.Marshal(collected)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"text":"hello world"`)
	})

	t.Run("collector_closed_done", func(t *testing.T) {
		wireWithDone := wire + "\r\n\r\ndata: [DONE]\r\n\r\n"
		collected, usage, err := collectGeminiSSE(cfg, strings.NewReader(wireWithDone), false)
		require.NoError(t, err)
		require.Equal(t, 12, usage.InputTokens)
		require.Equal(t, 7, usage.OutputTokens)
		raw, err := json.Marshal(collected)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"text":"hello world"`)
	})
}
