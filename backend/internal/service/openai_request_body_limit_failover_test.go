//go:build unit

package service

import (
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

func TestBodyLimit413_FailoverDisablesSameAccountRetryAndSanitizesClientMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	html413 := `<html><head><title>413 Request Entity Too Large</title></head><body>nginx/1.25.0</body></html>`

	t.Run("forward_http_413_fails_over_without_same_account_retry", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		reqBody := []byte(`{"model":"gpt-5.4","stream":false,"input":"hello"}`)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusRequestEntityTooLarge,
			Header:     http.Header{"Content-Type": {"text/html"}},
			Body:       io.NopCloser(strings.NewReader(html413)),
		}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		account := &Account{
			ID: 4131, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1", "pool_mode": true},
		}

		res, err := svc.Forward(context.Background(), c, account, reqBody)
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.True(t, failoverErr.IsOpenAIRequestBodyTooLarge())
		require.Equal(t, http.StatusRequestEntityTooLarge, failoverErr.StatusCode)
		require.Equal(t, http.StatusRequestEntityTooLarge, failoverErr.ClientStatusCode)
		require.Equal(t, OpenAIRequestBodyTooLargeClientMessage, failoverErr.ClientMessage)
		require.False(t, failoverErr.RetryableOnSameAccount)
		require.True(t, failoverErr.SameAccountRetryBudgetExhausted)
		require.False(t, c.Writer.Written())
	})

	t.Run("passthrough_413_fails_over_without_same_account_retry", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		reqBody := []byte(`{"model":"gpt-5.4","stream":false,"input":"hello"}`)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusRequestEntityTooLarge,
			Header:     http.Header{"Content-Type": {"text/html"}},
			Body:       io.NopCloser(strings.NewReader(html413)),
		}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		account := &Account{
			ID: 4132, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "oauth-tok", "chatgpt_account_id": "acc-1"},
			Extra:       map[string]any{"openai_passthrough": true},
		}

		res, err := svc.Forward(context.Background(), c, account, reqBody)
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.True(t, failoverErr.IsOpenAIRequestBodyTooLarge())
		require.Equal(t, http.StatusRequestEntityTooLarge, failoverErr.ClientStatusCode)
		require.Equal(t, OpenAIRequestBodyTooLargeClientMessage, failoverErr.ClientMessage)
		require.False(t, failoverErr.RetryableOnSameAccount)
		require.True(t, failoverErr.SameAccountRetryBudgetExhausted)
	})

	t.Run("chat_and_raw_chat_413_fail_over", func(t *testing.T) {
		for _, mode := range []string{"responses_bridge", "raw_chat"} {
			t.Run(mode, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				reqBody := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}]}`)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
				upstream := &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusRequestEntityTooLarge,
					Header:     http.Header{"Content-Type": {"text/html"}},
					Body:       io.NopCloser(strings.NewReader(html413)),
				}}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				account := &Account{
					ID: 4133, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
					Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
				}
				var err error
				if mode == "raw_chat" {
					_, err = svc.forwardAsRawChatCompletions(context.Background(), c, account, reqBody, "")
				} else {
					_, err = svc.ForwardAsChatCompletions(context.Background(), c, account, reqBody, "", "")
				}
				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				require.True(t, failoverErr.IsOpenAIRequestBodyTooLarge())
				require.False(t, failoverErr.RetryableOnSameAccount)
				require.True(t, failoverErr.SameAccountRetryBudgetExhausted)
			})
		}
	})
}

func TestContextWindow_DeterministicNoFailoverAcrossAllOpenAIPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctxBodies := []string{
		`{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}}`,
		`{"error":{"type":"invalid_request_error","code":"context_too_large","message":"Context is too large"}}`,
		`{"error":{"message":"This model's maximum context length is 128000 tokens."}}`,
	}

	for _, raw := range ctxBodies {
		body := []byte(raw)
		require.True(t, isOpenAIContextWindowError("", body))
		require.False(t, isOpenAIRequestBodyTooLargeError(http.StatusRequestEntityTooLarge, "", body))
		require.False(t, (&OpenAIGatewayService{}).shouldFailoverOpenAIUpstreamResponse(context.Background(), http.StatusRequestEntityTooLarge, "", body))
		require.False(t, shouldFailoverOpenAIPassthroughResponse(&Account{Type: AccountTypeOAuth}, http.StatusRequestEntityTooLarge, body))
		require.False(t, openAIStreamFailedEventShouldFailover(body, ""))
	}

	t.Run("runtime_fastpath_never_degrades_account_health", func(t *testing.T) {
		repo := &capacityShedModelRuleRepoStub{}
		svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
		account := &Account{ID: 4140, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		disabled := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusRequestEntityTooLarge, http.Header{}, []byte(ctxBodies[0]), "gpt-5.4")
		require.False(t, disabled)
		require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
		require.Empty(t, repo.modelRateLimitCalls)
		require.Zero(t, repo.tempCalls)
	})

	t.Run("http_413_context_window_commits_response_without_failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		reqBody := []byte(`{"model":"gpt-5.4","stream":false,"input":"huge"}`)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusRequestEntityTooLarge,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(ctxBodies[0])),
		}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		account := &Account{
			ID: 4141, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
		}
		res, err := svc.Forward(context.Background(), c, account, reqBody)
		require.Nil(t, res)
		require.Error(t, err)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr), "context window 413 must never fail over")
		require.True(t, IsResponseCommitted(c))
		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		require.Contains(t, rec.Body.String(), "exceeds the context window")
	})

	t.Run("chat_buffered_and_streaming_response_failed_context_window_never_fails_over", func(t *testing.T) {
		sse := "event: response.failed\ndata: " +
			`{"type":"response.failed","response":{"status":"failed","error":{"code":"context_length_exceeded","message":"Your input exceeds the context window"}}}` + "\n\n"
		for _, stream := range []bool{false, true} {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			account := &Account{ID: 4142, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			var err error
			if stream {
				_, err = svc.handleChatStreamingResponse(resp, c, account, "gpt-5.4", "gpt-5.4", "gpt-5.4", false, time.Now())
			} else {
				_, err = svc.handleChatBufferedStreamingResponse(resp, c, account, "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now())
			}
			require.Error(t, err)
			var failoverErr *UpstreamFailoverError
			require.False(t, errors.As(err, &failoverErr), "chat context window failed event must never fail over")
			require.True(t, IsResponseCommitted(c))
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Equal(t, "context_length_exceeded", gjson.Get(rec.Body.String(), "error.code").String())
		}
	})
}

func TestStreamReadError_ResponsesMidStreamEmitsTopLevelEventErrorOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body: &openAIChatStreamReadErrorCloser{
			payload: []byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"),
			err:     errors.New("stream error: stream ID 9; INTERNAL_ERROR; received from peer"),
		},
	}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
	account := &Account{ID: 4150, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
	require.Error(t, err)
	code, msg, ok := OpenAIUpstreamStreamReadErrorDetails(err)
	require.True(t, ok)
	require.Equal(t, OpenAIUpstreamHTTP2StreamErrorCode, code)
	require.NotContains(t, msg, "stream ID")
	require.True(t, IsResponseCommitted(c))

	body := rec.Body.String()
	require.Equal(t, 1, strings.Count(body, "event: error\n"))
	require.NotContains(t, body, "response.completed")
	require.NotContains(t, body, "[DONE]")
	require.NotContains(t, body, "stream ID")

	idx := strings.Index(body, "event: error\ndata: ")
	require.GreaterOrEqual(t, idx, 0)
	jsonLine := strings.TrimSpace(strings.Split(body[idx+len("event: error\ndata: "):], "\n")[0])
	require.Equal(t, "error", gjson.Get(jsonLine, "type").String())
	require.Equal(t, OpenAIUpstreamHTTP2StreamErrorCode, gjson.Get(jsonLine, "code").String())
	require.NotEmpty(t, gjson.Get(jsonLine, "message").String())
	require.Equal(t, gjson.Null, gjson.Get(jsonLine, "param").Type)

	opsErr, ok := GetOpsStreamError(c)
	require.True(t, ok)
	require.True(t, opsErr.CountTowardsSLA)
	require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
}
