package service

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type v14RawChatTestUpstream struct {
	resp *http.Response
}

func (u *v14RawChatTestUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.resp, nil
}

func (u *v14RawChatTestUpstream) DoWithTLS(_ *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.resp, nil
}

type v14RawChatErrReadCloser struct {
	reader *strings.Reader
	err    error
}

func (r *v14RawChatErrReadCloser) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if errors.Is(err, io.EOF) && r.err != nil {
		return n, r.err
	}
	return n, err
}

func (r *v14RawChatErrReadCloser) Close() error { return nil }

func newV14RawChatTestService(cfg *config.Config, body io.ReadCloser, contentType string) *OpenAIGatewayService {
	if cfg == nil {
		cfg = &config.Config{}
	}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	if contentType == "" {
		contentType = "text/event-stream"
	}
	return &OpenAIGatewayService{
		cfg: cfg,
		httpUpstream: &v14RawChatTestUpstream{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type": []string{contentType},
					"x-request-id": []string{"rid-v14-t13-bugfix"},
				},
				Body: body,
			},
		},
	}
}

func newV14RawChatTestAccount() *Account {
	return &Account{
		ID:          14013,
		Name:        "raw-chat-v14-t13",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-v14-test",
			"base_url": "http://upstream.example/v1",
		},
	}
}

func TestStreamRawChatCompletions_V14_StopNoBlank(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		deltaChunk  = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`
		stopChunk   = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
		singleChunk = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}]}`
	)
	reqBody := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	t.Run("after_delta_and_stop_unclosed_done_errors_and_never_emits_done", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			sse      string
			readErr  error
			wantCode string
		}{
			{
				name:     "unexpected_eof_no_trailing_newline",
				sse:      deltaChunk + "\n\n" + stopChunk + "\n\ndata: [DONE]",
				readErr:  io.ErrUnexpectedEOF,
				wantCode: OpenAIUpstreamStreamReadErrorCode,
			},
			{
				name:     "unexpected_eof_single_trailing_newline",
				sse:      deltaChunk + "\n\n" + stopChunk + "\n\ndata: [DONE]\n",
				readErr:  io.ErrUnexpectedEOF,
				wantCode: OpenAIUpstreamStreamReadErrorCode,
			},
			{
				name:     "clean_eof_no_trailing_newline",
				sse:      deltaChunk + "\n\n" + stopChunk + "\n\ndata: [DONE]",
				readErr:  nil,
				wantCode: OpenAIUpstreamStreamTruncatedCode,
			},
			{
				name:     "clean_eof_single_trailing_newline",
				sse:      deltaChunk + "\n\n" + stopChunk + "\n\ndata: [DONE]\n",
				readErr:  nil,
				wantCode: OpenAIUpstreamStreamTruncatedCode,
			},
			{
				name:     "single_content_stop_chunk_clean_eof_unclosed_done",
				sse:      singleChunk + "\n\ndata: [DONE]",
				readErr:  nil,
				wantCode: OpenAIUpstreamStreamTruncatedCode,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

				svc := newV14RawChatTestService(nil, &v14RawChatErrReadCloser{
					reader: strings.NewReader(tc.sse),
					err:    tc.readErr,
				}, "text/event-stream")

				res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
				require.NotNil(t, res)
				require.Error(t, err)
				var failoverErr *UpstreamFailoverError
				require.False(t, errors.As(err, &failoverErr), "post-output truncation must not fail over")

				code, msg, ok := OpenAIUpstreamStreamReadErrorDetails(err)
				require.True(t, ok)
				require.Equal(t, tc.wantCode, code)
				require.NotEmpty(t, msg)
				require.Equal(t, "stop", res.UpstreamTerminalEvent, "unclosed [DONE] must never set terminal event to [DONE]")

				wire := rec.Body.String()
				require.Contains(t, wire, `"content":"hello"`)
				require.Contains(t, wire, `"finish_reason":"stop"`)
				require.NotContains(t, wire, "[DONE]", "unclosed [DONE] frame must never leak onto client wire")

				opsErr, hasOps := GetOpsStreamError(c)
				require.True(t, hasOps)
				require.True(t, opsErr.CountTowardsSLA)
				require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
				require.Equal(t, tc.wantCode, opsErr.Code)
			})
		}
	})

	t.Run("stop_only_without_content_unclosed_done_triggers_pre_output_failover_without_done", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			readErr  error
			wantCode string
		}{
			{name: "unexpected_eof", readErr: io.ErrUnexpectedEOF, wantCode: OpenAIUpstreamStreamReadErrorCode},
			{name: "clean_eof", readErr: nil, wantCode: OpenAIUpstreamStreamTruncatedCode},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

				svc := newV14RawChatTestService(nil, &v14RawChatErrReadCloser{
					reader: strings.NewReader(stopChunk + "\n\ndata: [DONE]"),
					err:    tc.readErr,
				}, "text/event-stream")

				res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
				require.Nil(t, res)
				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
				require.Equal(t, tc.wantCode, gjson.GetBytes(failoverErr.ResponseBody, "error.code").String())
				require.False(t, IsOpenAISilentRefusalErrorBody(failoverErr.ResponseBody), "unclosed SSE must classify as truncation/read error rather than silent refusal")
				require.False(t, c.Writer.Written())
				require.Empty(t, rec.Body.String())
			})
		}
	})
}

func TestStreamRawChatCompletions_V14_OverLinesNeverLeaksPartialEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		deltaChunk = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"valid-first-delta"},"finish_reason":null}]}`
		stopChunk  = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	)
	reqBody := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	buildOversizedEvent := func(lines int, prefixData bool) string {
		var sb strings.Builder
		for i := 0; i < lines; i++ {
			if i == 0 || prefixData {
				fmt.Fprintf(&sb, "data: z%d\n", i)
			} else {
				fmt.Fprintf(&sb, "z%d\n", i)
			}
		}
		sb.WriteString("\n")
		return sb.String()
	}

	for _, tc := range []struct {
		name       string
		prefix     string
		prefixData bool
	}{
		{name: "after_valid_delta_bare_continuation_lines", prefix: deltaChunk + "\n\n", prefixData: false},
		{name: "after_valid_delta_data_lines", prefix: deltaChunk + "\n\n", prefixData: true},
		{name: "after_finish_reason_stop_still_surfaces_error", prefix: deltaChunk + "\n\n" + stopChunk + "\n\n", prefixData: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

			cfg := &config.Config{
				Gateway: config.GatewayConfig{
					SSEEventMaxLines: 50,
				},
			}
			body := tc.prefix + buildOversizedEvent(200, tc.prefixData)
			svc := newV14RawChatTestService(cfg, io.NopCloser(strings.NewReader(body)), "text/event-stream")

			res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
			require.NotNil(t, res)
			require.Error(t, err)
			require.ErrorIs(t, err, errSSETransportLimit)
			require.ErrorIs(t, err, bufio.ErrTooLong)

			code, msg, ok := OpenAIUpstreamStreamReadErrorDetails(err)
			require.True(t, ok)
			require.Equal(t, OpenAIUpstreamStreamReadErrorCode, code)
			require.NotEmpty(t, msg)

			wire := rec.Body.String()
			require.Equal(t, tc.prefix, wire, "only already-closed events may be written; 0 lines of oversized event may leak")
			for i := 0; i < 60; i++ {
				require.NotContains(t, wire, fmt.Sprintf("z%d", i))
			}

			opsErr, hasOps := GetOpsStreamError(c)
			require.True(t, hasOps)
			require.True(t, opsErr.CountTowardsSLA)
			require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
			require.Equal(t, OpenAIUpstreamStreamReadErrorCode, opsErr.Code)
		})
	}

	t.Run("oversized_first_event_fails_over_without_writing_client", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

		cfg := &config.Config{
			Gateway: config.GatewayConfig{
				SSEEventMaxLines: 50,
			},
		}
		svc := newV14RawChatTestService(cfg, io.NopCloser(strings.NewReader(buildOversizedEvent(200, false))), "text/event-stream")

		res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
		require.Equal(t, OpenAIUpstreamStreamReadErrorCode, gjson.GetBytes(failoverErr.ResponseBody, "error.code").String())
		require.False(t, c.Writer.Written())
		require.Empty(t, rec.Body.String())
	})

	t.Run("cr_only_blank_line_matches_sse_event_limit_reset_boundary", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

		cfg := &config.Config{
			Gateway: config.GatewayConfig{
				SSEEventMaxLines: 50,
			},
		}
		body := deltaChunk + "\n\r\r\n" + strings.Repeat("\r\r\n", 80) + stopChunk + "\n\r\r\n" + "data: [DONE]\n\r\r\n"
		svc := newV14RawChatTestService(cfg, io.NopCloser(strings.NewReader(body)), "text/event-stream")

		res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, "[DONE]", res.UpstreamTerminalEvent)
	})
}

func TestStreamRawChatCompletions_V14_TruncSSEAfterFinishReasonOrUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		deltaChunk = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}`
		stopChunk  = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
		usageChunk = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":7,"total_tokens":19}}`
	)
	reqBody := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	t.Run("unexpected_eof_after_finish_reason_stop_before_done_errors", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

		svc := newV14RawChatTestService(nil, &v14RawChatErrReadCloser{
			reader: strings.NewReader(deltaChunk + "\n\n" + stopChunk + "\n\n"),
			err:    io.ErrUnexpectedEOF,
		}, "text/event-stream")

		res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
		require.NotNil(t, res)
		require.Error(t, err)
		code, _, ok := OpenAIUpstreamStreamReadErrorDetails(err)
		require.True(t, ok)
		require.Equal(t, OpenAIUpstreamStreamReadErrorCode, code)
		require.NotContains(t, rec.Body.String(), "[DONE]")

		opsErr, hasOps := GetOpsStreamError(c)
		require.True(t, hasOps)
		require.True(t, opsErr.CountTowardsSLA)
		require.Equal(t, OpenAIUpstreamStreamReadErrorCode, opsErr.Code)
	})

	t.Run("unexpected_eof_after_usage_chunk_before_done_errors_and_keeps_usage", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

		svc := newV14RawChatTestService(nil, &v14RawChatErrReadCloser{
			reader: strings.NewReader(deltaChunk + "\n\n" + usageChunk + "\n\n"),
			err:    io.ErrUnexpectedEOF,
		}, "text/event-stream")

		res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
		require.NotNil(t, res)
		require.Error(t, err)
		require.Equal(t, 12, res.Usage.InputTokens)
		require.Equal(t, 7, res.Usage.OutputTokens)
		code, _, ok := OpenAIUpstreamStreamReadErrorDetails(err)
		require.True(t, ok)
		require.Equal(t, OpenAIUpstreamStreamReadErrorCode, code)
	})

	t.Run("unexpected_eof_after_closed_done_still_succeeds", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

		svc := newV14RawChatTestService(nil, &v14RawChatErrReadCloser{
			reader: strings.NewReader(deltaChunk + "\n\n" + stopChunk + "\n\ndata: [DONE]\n\n"),
			err:    io.ErrUnexpectedEOF,
		}, "text/event-stream")

		res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, "[DONE]", res.UpstreamTerminalEvent)
		require.Contains(t, rec.Body.String(), "data: [DONE]\n\n")
	})

	t.Run("upstream_context_timeout_or_cancel_with_live_client_surfaces_read_error", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			readErr error
		}{
			{name: "upstream_deadline_exceeded", readErr: context.DeadlineExceeded},
			{name: "upstream_context_canceled", readErr: context.Canceled},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

				svc := newV14RawChatTestService(nil, &v14RawChatErrReadCloser{
					reader: strings.NewReader(deltaChunk + "\n\n"),
					err:    tc.readErr,
				}, "text/event-stream")

				res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
				require.NotNil(t, res)
				require.Error(t, err)
				require.False(t, res.ClientDisconnect)
				code, _, ok := OpenAIUpstreamStreamReadErrorDetails(err)
				require.True(t, ok)
				require.Equal(t, OpenAIUpstreamStreamReadErrorCode, code)

				opsErr, hasOps := GetOpsStreamError(c)
				require.True(t, hasOps)
				require.True(t, opsErr.CountTowardsSLA)
				require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
				require.Equal(t, OpenAIUpstreamStreamReadErrorCode, opsErr.Code)
			})
		}
	})

	t.Run("genuine_client_cancel_marks_disconnect_without_ops_502", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody)).WithContext(ctx)

		svc := newV14RawChatTestService(nil, &v14RawChatErrReadCloser{
			reader: strings.NewReader(deltaChunk + "\n\n"),
			err:    context.Canceled,
		}, "text/event-stream")

		res, err := svc.forwardAsRawChatCompletions(ctx, c, newV14RawChatTestAccount(), reqBody, "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.True(t, res.ClientDisconnect)
		_, hasOps := GetOpsStreamError(c)
		require.False(t, hasOps)
	})
}

func TestStreamRawChatCompletions_V14_HealthySSEAndNonSSEBareJSONFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reqBody := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	t.Run("healthy_blank_line_closed_sse", func(t *testing.T) {
		for _, sep := range []string{"\n", "\r\n"} {
			t.Run(fmt.Sprintf("sep_%q", sep), func(t *testing.T) {
				sse := `data: {"id":"chatcmpl-ok","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}` + sep + sep +
					`data: {"id":"chatcmpl-ok","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + sep + sep +
					`data: {"id":"chatcmpl-ok","object":"chat.completion.chunk","model":"gpt-5.4","choices":[],"usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}}` + sep + sep +
					`data: [DONE]` + sep + sep

				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

				svc := newV14RawChatTestService(nil, io.NopCloser(strings.NewReader(sse)), "text/event-stream")
				res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
				require.NoError(t, err)
				require.NotNil(t, res)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, 8, res.Usage.InputTokens)
				require.Equal(t, 3, res.Usage.OutputTokens)
				require.Equal(t, "[DONE]", res.UpstreamTerminalEvent)
				require.True(t, res.SucceededForScheduling())
				require.Contains(t, rec.Body.String(), `"content":"hello"`)
				require.Contains(t, rec.Body.String(), `"finish_reason":"stop"`)
				require.Contains(t, rec.Body.String(), "data: [DONE]\n\n")
				_, hasOps := GetOpsStreamError(c)
				require.False(t, hasOps)
			})
		}
	})

	t.Run("non_sse_raw_json_body_passthrough", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{
				name: "single_line_json",
				body: `{"id":"chatcmpl-json-1","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`,
			},
			{
				name: "multiline_json",
				body: "{\n  \"id\": \"chatcmpl-json-2\",\n  \"object\": \"chat.completion\",\n  \"choices\": [{\"index\": 0, \"message\": {\"role\": \"assistant\", \"content\": \"ok\"}, \"finish_reason\": \"stop\"}]\n}",
			},
			{
				name: "multiline_json_with_internal_blank_lines",
				body: "{\n  \"id\":\n\n  \"chatcmpl-json-3\",\n  \"object\": \"chat.completion\",\n\n  \"choices\": [{\"index\": 0, \"message\": {\"role\": \"assistant\", \"content\": \"ok\"}, \"finish_reason\": \"stop\"}]\n}",
			},
			{
				name: "leading_whitespace_line_then_bare_json",
				body: "  \n{\"id\":\"chatcmpl-json-4\",\"choices\":[{\"message\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

				svc := newV14RawChatTestService(nil, io.NopCloser(strings.NewReader(tc.body)), "application/json")
				res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
				require.NoError(t, err)
				require.NotNil(t, res)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Contains(t, rec.Body.String(), "chatcmpl-json-")
			})
		}
	})

	t.Run("first_frame_truncated_field_name_rejected_as_truncated", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			body        string
			contentType string
		}{
			{name: "dat_sse_eof", body: "dat", contentType: "text/event-stream"},
			{name: "dat_json_eof", body: "dat", contentType: "application/json"},
			{name: "dat_trailing_blank_sse", body: "dat\n\n", contentType: "text/event-stream"},
			{name: "dat_trailing_blank_json", body: "dat\n\n", contentType: "application/json"},
			{name: "invalid_json_trailing_blank", body: "{\"id\":\n\n", contentType: "application/json"},
			{name: "leading_whitespace_then_garbage_then_json", body: "  \ndat\n\n{}", contentType: "application/json"},
			{name: "trailing_nbsp_invalid_json", body: "{}\u00a0", contentType: "application/json"},
			{name: "leading_nbsp_invalid_json", body: "\u00a0{}", contentType: "application/json"},
			{name: "leading_vtab_invalid_json", body: "\v{}", contentType: "application/json"},
			{name: "trailing_formfeed_invalid_json", body: "{}\f", contentType: "application/json"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

				svc := newV14RawChatTestService(nil, io.NopCloser(strings.NewReader(tc.body)), tc.contentType)
				res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
				require.Nil(t, res)
				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
				require.Equal(t, OpenAIUpstreamStreamTruncatedCode, gjson.GetBytes(failoverErr.ResponseBody, "error.code").String())
				require.False(t, c.Writer.Written())
				require.Empty(t, rec.Body.String())
			})
		}
	})

	t.Run("utf8_bom_first_frame_unclosed_done_rejected_and_closed_sse_succeeds", func(t *testing.T) {
		t.Run("bom_unclosed_done_rejected", func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

			svc := newV14RawChatTestService(nil, io.NopCloser(strings.NewReader("\xef\xbb\xbfdata: [DONE]")), "text/event-stream")
			res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
			require.Nil(t, res)
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
			require.Equal(t, OpenAIUpstreamStreamTruncatedCode, gjson.GetBytes(failoverErr.ResponseBody, "error.code").String())
			require.False(t, c.Writer.Written())
			require.NotContains(t, rec.Body.String(), "[DONE]")
		})

		t.Run("bom_closed_sse_succeeds", func(t *testing.T) {
			sse := "\xef\xbb\xbf" +
				`data: {"id":"chatcmpl-bom","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"hello-bom"},"finish_reason":null}]}` + "\n\n" +
				`data: {"id":"chatcmpl-bom","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
				"data: [DONE]\n\n"

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

			svc := newV14RawChatTestService(nil, io.NopCloser(strings.NewReader(sse)), "text/event-stream")
			res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "[DONE]", res.UpstreamTerminalEvent)
			require.Contains(t, rec.Body.String(), `"content":"hello-bom"`)
			require.Contains(t, rec.Body.String(), "data: [DONE]\n\n")
		})
	})

	t.Run("bare_json_exact_wire_byte_limit_boundaries", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			body      string
			exactSize int64
		}{
			{name: "no_trailing_newline", body: "{}", exactSize: 2},
			{name: "crlf_internal_blank_line", body: "[\r\n\r\n]", exactSize: 6},
			{name: "leading_whitespace_and_blank_lines", body: "  \n\n{}", exactSize: 6},
		} {
			require.EqualValues(t, tc.exactSize, len(tc.body), tc.name)
			for _, delta := range []int64{-1, 0, 1} {
				limit := tc.exactSize + delta
				wantPass := delta >= 0
				t.Run(fmt.Sprintf("%s_limit_%d", tc.name, limit), func(t *testing.T) {
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))

					cfg := &config.Config{
						Gateway: config.GatewayConfig{
							UpstreamResponseReadMaxBytes: limit,
						},
					}
					svc := newV14RawChatTestService(cfg, io.NopCloser(strings.NewReader(tc.body)), "application/json")
					res, err := svc.forwardAsRawChatCompletions(context.Background(), c, newV14RawChatTestAccount(), reqBody, "")
					if wantPass {
						require.NoError(t, err)
						require.NotNil(t, res)
						require.Equal(t, http.StatusOK, rec.Code)
						return
					}
					require.Nil(t, res)
					var failoverErr *UpstreamFailoverError
					require.ErrorAs(t, err, &failoverErr)
					require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
					require.False(t, c.Writer.Written())
					require.Empty(t, rec.Body.String())
				})
			}
		}
	})
}
