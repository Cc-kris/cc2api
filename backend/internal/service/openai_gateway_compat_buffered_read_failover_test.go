//go:build unit

package service

import (
	"bufio"
	"bytes"
	"context"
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
	"github.com/tidwall/gjson"
)

type openAIChatStreamReadErrorCloser struct {
	payload []byte
	err     error
	sent    bool
}

func (r *openAIChatStreamReadErrorCloser) Read(p []byte) (int, error) {
	if !r.sent && len(r.payload) > 0 {
		r.sent = true
		return copy(p, r.payload), nil
	}
	return 0, r.err
}

func (r *openAIChatStreamReadErrorCloser) Close() error { return nil }

type openAIRawStreamDisconnectedWriter struct {
	gin.ResponseWriter
}

func (w *openAIRawStreamDisconnectedWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed: client disconnected")
}

func (w *openAIRawStreamDisconnectedWriter) WriteString(string) (int, error) {
	return 0, errors.New("write failed: client disconnected")
}

func TestStreamReadError_ChatStreamingClassifiesHTTP2AndGenericErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("http2_stream_reset", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "x-request-id": {"rid-h2"}},
			Body: &openAIChatStreamReadErrorCloser{
				payload: []byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"),
				err:     errors.New("stream error: stream ID 5; INTERNAL_ERROR; received from peer"),
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		result, err := svc.handleChatStreamingResponse(resp, c, &Account{ID: 1, Platform: PlatformOpenAI}, "gpt-5.4", "gpt-5.4", "gpt-5.4", false, time.Now())
		require.Error(t, err)
		require.NotNil(t, result)
		require.True(t, c.Writer.Written())
		code, message, ok := OpenAIUpstreamStreamReadErrorDetails(err)
		require.True(t, ok)
		require.Equal(t, OpenAIUpstreamHTTP2StreamErrorCode, code)
		require.Equal(t, "Upstream HTTP/2 stream failed", message)
		require.NotContains(t, message, "stream ID")
	})

	t.Run("client_cancel_not_classified_as_upstream", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body: &openAIChatStreamReadErrorCloser{
				payload: []byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"),
				err:     io.ErrUnexpectedEOF,
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		_, err := svc.handleChatStreamingResponse(resp, c, &Account{ID: 1, Platform: PlatformOpenAI}, "gpt-5.4", "gpt-5.4", "gpt-5.4", false, time.Now())
		require.Error(t, err)
		_, _, ok := OpenAIUpstreamStreamReadErrorDetails(err)
		require.False(t, ok)
	})
}

func TestStreamReadError_ChatBufferedReadErrorFailoverAndBoundaries(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name     string
		err      error
		wantCode string
	}{
		{"unexpected_eof", io.ErrUnexpectedEOF, OpenAIUpstreamStreamReadErrorCode},
		{"http2_reset", errors.New("stream error: stream ID 7; INTERNAL_ERROR; received from peer"), OpenAIUpstreamHTTP2StreamErrorCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"upstream-rid"}},
				Body:       &openAIChatStreamReadErrorCloser{err: tc.err},
			}
			result, err := (&OpenAIGatewayService{}).handleChatBufferedStreamingResponse(
				resp, c, &Account{ID: 40, Platform: PlatformOpenAI}, "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now(),
			)
			require.Nil(t, result)
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
			require.Equal(t, "upstream-rid", failoverErr.ResponseHeaders.Get("x-request-id"))
			require.Equal(t, tc.wantCode, gjson.GetBytes(failoverErr.ResponseBody, "error.code").String())
			require.False(t, c.Writer.Written())
		})
	}

	t.Run("client_cancel_does_not_failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: &openAIChatStreamReadErrorCloser{err: io.ErrUnexpectedEOF}}
		_, err := (&OpenAIGatewayService{}).handleChatBufferedStreamingResponse(resp, c, &Account{ID: 40, Platform: PlatformOpenAI}, "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now())
		var failoverErr *UpstreamFailoverError
		require.NotErrorAs(t, err, &failoverErr)
	})

	t.Run("bufio_err_too_long_does_not_failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: &openAIChatStreamReadErrorCloser{err: bufio.ErrTooLong}}
		_, err := (&OpenAIGatewayService{}).handleChatBufferedStreamingResponse(resp, c, &Account{ID: 40, Platform: PlatformOpenAI}, "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now())
		require.ErrorIs(t, err, bufio.ErrTooLong)
		var failoverErr *UpstreamFailoverError
		require.NotErrorAs(t, err, &failoverErr)
	})

	t.Run("messages_buffered_keeps_raw_error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: &openAIChatStreamReadErrorCloser{err: io.ErrUnexpectedEOF}}
		_, err := (&OpenAIGatewayService{}).handleAnthropicBufferedStreamingResponse(resp, c, "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now(), &Account{ID: 40, Platform: PlatformOpenAI})
		require.Equal(t, io.ErrUnexpectedEOF, err)
		var failoverErr *UpstreamFailoverError
		require.NotErrorAs(t, err, &failoverErr)
	})
}

func TestRawStreamTruncation_PreOutputFailoverPostOutputTypedAndBoundaries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newSvc := func(resp *http.Response) *OpenAIGatewayService {
		return &OpenAIGatewayService{
			cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
			httpUpstream: &httpUpstreamRecorder{resp: resp},
		}
	}
	account := &Account{
		ID: 501, Name: "raw-cc", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
	}
	reqBody := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":true}`)

	t.Run("empty_stream_before_output_triggers_502_failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
		svc := newSvc(&http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}, "x-request-id": {"rid_empty"}}, Body: io.NopCloser(strings.NewReader(""))})
		res, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, reqBody, "")
		require.Nil(t, res)
		var fo *UpstreamFailoverError
		require.ErrorAs(t, err, &fo)
		require.Equal(t, http.StatusBadGateway, fo.StatusCode)
		require.Equal(t, OpenAIUpstreamStreamTruncatedCode, gjson.GetBytes(fo.ResponseBody, "error.code").String())
		require.False(t, c.Writer.Written())
	})

	t.Run("clean_eof_after_output_returns_typed_truncated_error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
		body := "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5.4\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"half\"},\"finish_reason\":null}]}\n\n"
		svc := newSvc(&http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}, "x-request-id": {"rid_cut"}}, Body: io.NopCloser(strings.NewReader(body))})
		res, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, reqBody, "")
		require.NotNil(t, res)
		require.Error(t, err)
		var fo *UpstreamFailoverError
		require.False(t, errors.As(err, &fo))
		code, _, ok := OpenAIUpstreamStreamReadErrorDetails(err)
		require.True(t, ok)
		require.Equal(t, OpenAIUpstreamStreamTruncatedCode, code)
	})

	t.Run("missing_done_with_usage_or_finish_reason_succeeds", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			sse  string
		}{
			{"usage_object", "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n"},
			{"finish_reason", "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
				svc := newSvc(&http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(tc.sse))})
				res, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, reqBody, "")
				require.NoError(t, err)
				require.NotNil(t, res)
			})
		}
	})

	t.Run("client_cancel_and_disconnect_preserve_usage_without_failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Writer = &openAIRawStreamDisconnectedWriter{ResponseWriter: c.Writer}
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
		sse := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"
		svc := newSvc(&http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))})
		res, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, reqBody, "")
		require.NoError(t, err)
		require.NotNil(t, res)

		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		ctx2, cancel2 := context.WithCancel(context.Background())
		cancel2()
		c2.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody)).WithContext(ctx2)
		svc2 := newSvc(&http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body: &openAIChatStreamReadErrorCloser{
				payload: []byte(sse),
				err:     context.Canceled,
			},
		})
		res2, err2 := svc2.forwardAsRawChatCompletions(ctx2, c2, account, reqBody, "")
		require.NoError(t, err2)
		require.NotNil(t, res2)
	})
}

func TestStreamReadError_ResponsesAfterOutputUsesTopLevelErrorSchema(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name  string
		cause error
		code  string
	}{
		{"reset", errors.New("read tcp 192.0.2.1:1234->192.0.2.2:443: connection reset by peer"), OpenAIUpstreamStreamReadErrorCode},
		{"http2", errors.New("stream error: stream ID 3; INTERNAL_ERROR; received from peer"), OpenAIUpstreamHTTP2StreamErrorCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body: &openAIChatStreamReadErrorCloser{
					payload: []byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"),
					err:     tc.cause,
				},
			}
			_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 620, Platform: PlatformOpenAI}, time.Now(), "gpt-5.4", "gpt-5.4")
			require.ErrorIs(t, err, tc.cause)
			body := rec.Body.String()
			require.Contains(t, body, "partial")
			require.NotContains(t, body, "192.0.2.")
			require.NotContains(t, body, "stream ID")
			require.NotContains(t, body, "response.completed")
			require.NotContains(t, body, "[DONE]")
			require.Equal(t, 1, strings.Count(body, "event: error\n"))
			require.True(t, IsResponseCommitted(c))
			var events []gjson.Result
			for _, line := range strings.Split(body, "\n") {
				if strings.HasPrefix(line, "data: ") {
					event := gjson.Parse(strings.TrimPrefix(line, "data: "))
					if event.Get("type").String() == "error" {
						events = append(events, event)
					}
				}
			}
			require.Len(t, events, 1)
			require.Equal(t, tc.code, events[0].Get("code").String())
			require.NotEmpty(t, events[0].Get("message").String())
			require.False(t, events[0].Get("error").Exists())
			require.True(t, events[0].Get("param").Exists())
		})
	}
}
