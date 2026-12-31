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
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type v12W3ReadErrorBody struct {
	err    error
	closed atomic.Bool
}

func (b *v12W3ReadErrorBody) Read([]byte) (int, error) {
	return 0, b.err
}

func (b *v12W3ReadErrorBody) Close() error {
	b.closed.Store(true)
	return nil
}

// 1. [Part A P1-1] Ordinary retryable Grok 429s must NOT be marked RequestScopedTransient;
// only narrowly classified Grok capacity-shed (and separately stream-idle) may set it.
func TestGrokTransient_OrdinaryPoolMode429NotRequestScopedTransient(t *testing.T) {
	gin.SetMode(gin.TestMode)

	poolGrok := &Account{
		ID:       9101,
		Name:     "grok-pool",
		Platform: PlatformGrok,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":                      "xai-test-key",
			"base_url":                     "https://api.x.ai/v1",
			"pool_mode":                    true,
			"pool_mode_retry_status_codes": []int{429, 502, 503},
		},
	}

	ordinary429Body := []byte(`{"error":{"code":"rate_limit_exceeded","message":"Rate limit reached for requests"}}`)
	capacity429Body := []byte(`{"error":{"code":"capacity_exceeded","message":"Upstream capacity limit reached"}}`)
	modelCap429Body := []byte(`{"error":{"code":"model_capacity","message":"The model is at capacity right now"}}`)

	t.Run("helper_distinguishes_ordinary_pool_429_from_capacity_shed", func(t *testing.T) {
		ordinary := newGrokUpstreamFailoverError(poolGrok, http.StatusTooManyRequests, http.Header{"Retry-After": {"5"}}, ordinary429Body)
		require.True(t, ordinary.RetryableOnSameAccount)
		require.False(t, ordinary.RequestScopedTransient, "ordinary pool-mode 429 must keep RequestScopedTransient=false")
		require.Empty(t, ordinary.Reason)
		require.Zero(t, ordinary.SameAccountRetryDelay)
		require.True(t, ordinary.SameAccountRetryDeadline.IsZero())

		capacity := newGrokUpstreamFailoverError(poolGrok, http.StatusTooManyRequests, http.Header{"Retry-After": {"5"}}, modelCap429Body)
		require.True(t, capacity.RetryableOnSameAccount)
		require.True(t, capacity.RequestScopedTransient, "narrowly classified Grok capacity-shed must set RequestScopedTransient=true")
		require.Equal(t, GrokModelCapacityFailureReason, capacity.Reason)
		require.Equal(t, 1, capacity.EffectiveSameAccountRetryCap())
		require.Equal(t, 500*time.Millisecond, capacity.SameAccountRetryDelay)
		require.False(t, capacity.SameAccountRetryDeadline.IsZero())
	})

	t.Run("grok_media_error_response", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: &config.Config{}}

		rec1 := httptest.NewRecorder()
		c1, _ := gin.CreateTestContext(rec1)
		c1.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		resp1 := &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(ordinary429Body)),
		}
		_, err1 := svc.handleGrokMediaErrorResponse(context.Background(), resp1, c1, poolGrok, "rid-ord", "grok-2-image")
		var fo1 *UpstreamFailoverError
		require.ErrorAs(t, err1, &fo1)
		require.True(t, fo1.RetryableOnSameAccount)
		require.False(t, fo1.RequestScopedTransient, "grok_media ordinary pool 429 must not suppress account health")
		require.Empty(t, fo1.Reason)

		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		resp2 := &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(capacity429Body)),
		}
		_, err2 := svc.handleGrokMediaErrorResponse(context.Background(), resp2, c2, poolGrok, "rid-cap", "grok-2-image")
		var fo2 *UpstreamFailoverError
		require.ErrorAs(t, err2, &fo2)
		require.True(t, fo2.RetryableOnSameAccount)
		require.True(t, fo2.RequestScopedTransient, "grok_media capacity_exceeded 429 should stay RequestScopedTransient=true")
		require.Equal(t, GrokModelCapacityFailureReason, fo2.Reason)
	})

	t.Run("grok_raw_chat_completions_and_stream_idle", func(t *testing.T) {
		reqBody := []byte(`{"model":"grok-3","messages":[{"role":"user","content":"hi"}],"stream":false}`)

		for _, tc := range []struct {
			name          string
			body          []byte
			wantTransient bool
			wantReason    GatewayFailureReason
		}{
			{"ordinary_pool_429", ordinary429Body, false, ""},
			{"capacity_shed_429", modelCap429Body, true, GrokModelCapacityFailureReason},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
				svc := &OpenAIGatewayService{
					cfg: &config.Config{},
					httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(bytes.NewReader(tc.body)),
					}},
				}
				_, err := svc.forwardAsRawChatCompletions(context.Background(), c, poolGrok, reqBody, "")
				var fo *UpstreamFailoverError
				require.ErrorAs(t, err, &fo)
				require.True(t, fo.RetryableOnSameAccount)
				require.Equal(t, tc.wantTransient, fo.RequestScopedTransient)
				require.Equal(t, tc.wantReason, fo.Reason)
			})
		}

		// Stream-idle continues to set RequestScopedTransient=true.
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		idleFO := (&OpenAIGatewayService{}).grokPreOutputIdleFailover(c, poolGrok, "rid-idle", 30*time.Second, false)
		require.NotNil(t, idleFO)
		require.True(t, idleFO.RequestScopedTransient)
	})
}

// 2. [Part A P2-1] Image 429 detection parses structured error fields and ignores echoed prompts.
func TestImageCapability_Image429IgnoresEchoedPromptAndRequiresStructuredSignal(t *testing.T) {
	t.Run("ignores_echoed_gpt_image_in_non_error_fields_and_non_limit_messages", func(t *testing.T) {
		nonMatches := []struct {
			name string
			body string
		}{
			{
				name: "echoed_prompt_field_on_text_model_429",
				body: `{"prompt":"draw a cat using gpt-image-1","error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-5.4 on tokens per min. Please try again in 5s."}}`,
			},
			{
				name: "echoed_for_limit_marker_in_non_error_data_field",
				body: `{"data":"for limit gpt-image on input-images per min","error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-5.4 on requests per min."}}`,
			},
			{
				name: "echoed_gpt_image_bare_in_text_rate_limit_message",
				body: `{"error":{"type":"rate_limit_exceeded","message":"Too many requests for gpt-5.4; user text referenced gpt-image"}}`,
			},
			{
				name: "non_rate_limit_invalid_request_mentioning_gpt_image",
				body: `{"error":{"type":"invalid_request_error","message":"Please use gpt-image-1 for image requests"}}`,
			},
			{
				name: "bare_top_level_message_without_rate_limit_signal",
				body: `{"message":"gpt-image"}`,
			},
			{
				name: "plain_text_echoed_prompt_only",
				body: `echoed user prompt: generate with gpt-image-1`,
			},
			{
				name: "plain_text_rate_limit_with_bare_echoed_gpt_image",
				body: `Too many requests; echoed prompt: gpt-image`,
			},
			{
				name: "text_quota_error_echoing_gpt_image_2_codex_in_prompt",
				body: `{"error":{"code":"rate_limit_exceeded","message":"Text token quota exhausted. Original prompt: explain gpt-image-2-codex"}}`,
			},
			{
				name: "text_quota_error_echoing_for_gpt_image_in_prompt",
				body: `{"error":{"code":"rate_limit_exceeded","message":"Text token quota exhausted. Original prompt: write docs for gpt-image-1"}}`,
			},
			{
				name: "text_quota_error_echoing_generating_images_in_prompt",
				body: `{"error":{"code":"rate_limit_exceeded","message":"Text token quota exhausted. Original prompt: explain generating images"}}`,
			},
			{
				name: "truncated_json_object_must_not_fallback_to_plain_text",
				body: `{"prompt":"Rate limit reached for gpt-image-2-codex on input-images per min.","error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-5.4`,
			},
			{
				name: "truncated_json_array_must_not_fallback_to_plain_text",
				body: `[{"prompt":"Rate limit reached for gpt-image-2-codex on input-images per min."`,
			},
			{
				name: "whitespace_prefixed_truncated_json_must_not_fallback",
				body: "  \n  " + `{"error":{"message":"image generation rate limit exceeded"`,
			},
		}

		for _, tc := range nonMatches {
			t.Run(tc.name, func(t *testing.T) {
				require.False(t, isOpenAIImageRateLimitError(http.StatusTooManyRequests, []byte(tc.body)))

				repo := &openAIImageRateLimitRepoStub{}
				svc := &RateLimitService{accountRepo: repo}
				account := &Account{ID: 9201, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				require.False(t, svc.HandleOpenAIImageRateLimit(context.Background(), account, http.StatusTooManyRequests, http.Header{}, []byte(tc.body)))
				require.Empty(t, repo.modelRateLimitCalls)
			})
		}
	})

	t.Run("matches_structured_error_fields_and_explicit_plain_text", func(t *testing.T) {
		matches := []struct {
			name string
			body string
		}{
			{
				name: "standard_error_message_with_gpt_image_2_codex",
				body: `{"error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-image-2-codex (for limit gpt-image) on input-images per min. Please try again in 2s."}}`,
			},
			{
				name: "standard_error_message_for_gpt_image_1_rpm",
				body: `{"error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-image-1 on requests per min."}}`,
			},
			{
				name: "explicit_image_rate_limit_error_code",
				body: `{"error":{"code":"image_generation_rate_limit_exceeded","message":"Too many requests"}}`,
			},
			{
				name: "top_level_structured_type_and_message",
				body: `{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-image-1 on images per min."}`,
			},
			{
				name: "responses_sse_nested_response_error",
				body: `{"type":"response.failed","response":{"error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-image-2-codex on input-images per min."}}}`,
			},
			{
				name: "explicit_plain_text_fallback",
				body: `Rate limit reached for gpt-image-2-codex on input-images per min. Please try again in 3s.`,
			},
			{
				name: "image_generation_rate_limit_phrase",
				body: `{"error":{"code":"rate_limit_exceeded","message":"You have hit the image generation rate limit. Please try again in 5s."}}`,
			},
			{
				name: "image_generation_limit_phrase",
				body: `{"error":{"code":"rate_limit_exceeded","message":"Image generation limit reached. Please try again later."}}`,
			},
			{
				name: "generating_images_rate_limit_phrase",
				body: `{"error":{"code":"rate_limit_exceeded","message":"Rate limit exceeded for generating images. Please wait."}}`,
			},
			{
				name: "generating_images_too_quickly_phrase",
				body: `{"error":{"code":"rate_limit_exceeded","message":"You are generating images too quickly. Please wait a moment."}}`,
			},
		}

		for _, tc := range matches {
			t.Run(tc.name, func(t *testing.T) {
				require.True(t, isOpenAIImageRateLimitError(http.StatusTooManyRequests, []byte(tc.body)))

				repo := &openAIImageRateLimitRepoStub{}
				svc := &RateLimitService{accountRepo: repo}
				account := &Account{ID: 9202, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				require.True(t, svc.HandleOpenAIImageRateLimit(context.Background(), account, http.StatusTooManyRequests, http.Header{}, []byte(tc.body)))
				require.Len(t, repo.modelRateLimitCalls, 1)
				require.Equal(t, openAIImageGenerationRateLimitKey, repo.modelRateLimitCalls[0].scope)
			})
		}
	})

	t.Run("try_again_duration_ignores_echoed_non_error_field", func(t *testing.T) {
		body := []byte(`{"prompt":"please try again in 15m","error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-image-2-codex on input-images per min. Please try again in 2s."}}`)
		require.Equal(t, 2*time.Second, parseOpenAIImageTryAgainCooldown(body))
		truncated := []byte(`{"prompt":"please try again in 15m","error":{"message":"truncated`)
		require.Equal(t, time.Duration(0), parseOpenAIImageTryAgainCooldown(truncated))
	})
}

// 3. [Part B1 P2-1] Explicit pre-commit compact 502/503/504 with error-body readErr
// must close resp.Body and return raw readErr without writing client or failing over.
func TestCompactPassthrough_PreCommit5xxBodyReadErrorReturnsRawErrorWithoutFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sentinelErr := errors.New("upstream compact error body reset")

	for _, statusCode := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		for _, poolMode := range []bool{false, true} {
			name := http.StatusText(statusCode)
			if poolMode {
				name += "_pool"
			}
			t.Run(name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				reqBody := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"compact me"}]}`)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", bytes.NewReader(reqBody))

				readErrBody := &v12W3ReadErrorBody{err: sentinelErr}
				svc := &OpenAIGatewayService{
					cfg: &config.Config{},
					httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: statusCode,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       readErrBody,
					}},
				}
				account := &Account{
					ID:       9301,
					Name:     "compact-pass",
					Platform: PlatformOpenAI,
					Type:     AccountTypeAPIKey,
					Credentials: map[string]any{
						"api_key":   "sk-test",
						"base_url":  "https://api.openai.com/v1",
						"pool_mode": poolMode,
					},
					Extra: map[string]any{"openai_passthrough": true},
				}

				res, err := svc.Forward(context.Background(), c, account, reqBody)
				require.Nil(t, res)
				require.ErrorIs(t, err, sentinelErr, "pre-commit compact body read failure must return raw readErr")
				var fo *UpstreamFailoverError
				require.False(t, errors.As(err, &fo), "must not convert body readErr into failover")
				require.True(t, readErrBody.closed.Load(), "resp.Body must be closed")
				require.False(t, c.Writer.Written(), "must not write to client")
				require.False(t, IsResponseCommitted(c), "must not mark response committed")
			})
		}
	}

	t.Run("clean_compact_502_body_still_triggers_failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		reqBody := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"compact me"}]}`)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", bytes.NewReader(reqBody))

		svc := &OpenAIGatewayService{
			cfg: &config.Config{},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusBadGateway,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"bad gateway"}}`)),
			}},
		}
		account := &Account{
			ID:       9302,
			Name:     "compact-pass-ok",
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"access_token":       "oauth-tok",
				"chatgpt_account_id": "acc-compact",
			},
			Extra: map[string]any{"openai_passthrough": true},
		}

		res, err := svc.Forward(context.Background(), c, account, reqBody)
		require.Nil(t, res)
		var fo *UpstreamFailoverError
		require.ErrorAs(t, err, &fo, "clean compact 502 pre-commit should still fail over")
		require.Equal(t, http.StatusBadGateway, fo.StatusCode)
	})
}

// 4. [Part B2 P1-1] All three Messages HTTP paths enforce context-window and 413 body-limit protections.
func TestMessagesBodyLimit413AndContextWindow_AllThreePoolGates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctxWindow413 := `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}}`
	htmlBody413 := `<html><head><title>413 Request Entity Too Large</title></head><body>nginx</body></html>`
	anthropicReqBody := []byte(`{"model":"gpt-5.4","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`)

	type pathCase struct {
		name string
		call func(svc *OpenAIGatewayService, c *gin.Context, account *Account) (*OpenAIForwardResult, error)
		acc  func() *Account
	}

	paths := []pathCase{
		{
			name: "responses_bridge",
			acc: func() *Account {
				return &Account{
					ID: 9401, Name: "msg-resp-pool", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
					Credentials: map[string]any{
						"api_key":                      "sk-test",
						"base_url":                     "https://api.openai.com/v1",
						"pool_mode":                    true,
						"pool_mode_retry_status_codes": []int{413, 429, 502},
					},
				}
			},
			call: func(svc *OpenAIGatewayService, c *gin.Context, account *Account) (*OpenAIForwardResult, error) {
				return svc.ForwardAsAnthropic(context.Background(), c, account, anthropicReqBody, "", "")
			},
		},
		{
			name: "native_messages",
			acc: func() *Account {
				return &Account{
					ID: 9402, Name: "msg-native-pool", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
					Credentials: map[string]any{
						"api_key":                      "sk-test",
						"base_url":                     "https://api.openai.com/v1",
						"anthropic_base_url":           "https://api.openai.com/v1",
						"api_protocol":                 "anthropic",
						"pool_mode":                    true,
						"pool_mode_retry_status_codes": []int{413, 429, 502},
					},
				}
			},
			call: func(svc *OpenAIGatewayService, c *gin.Context, account *Account) (*OpenAIForwardResult, error) {
				return svc.forwardAnthropicViaNativeMessages(context.Background(), c, account, anthropicReqBody, "")
			},
		},
		{
			name: "raw_chat_bridge",
			acc: func() *Account {
				return &Account{
					ID: 9403, Name: "msg-rawchat-pool", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
					Credentials: map[string]any{
						"api_key":                      "sk-test",
						"base_url":                     "https://api.openai.com/v1",
						"pool_mode":                    true,
						"pool_mode_retry_status_codes": []int{413, 429, 502},
					},
				}
			},
			call: func(svc *OpenAIGatewayService, c *gin.Context, account *Account) (*OpenAIForwardResult, error) {
				return svc.forwardAnthropicViaRawChatCompletions(context.Background(), c, account, anthropicReqBody, "")
			},
		},
	}

	for _, p := range paths {
		t.Run(p.name+"/context_window_413_never_fails_over", func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(anthropicReqBody))
			repo := &capacityShedModelRuleRepoStub{}
			svc := &OpenAIGatewayService{
				cfg:              &config.Config{},
				rateLimitService: &RateLimitService{accountRepo: repo},
				httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusRequestEntityTooLarge,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(ctxWindow413)),
				}},
			}
			account := p.acc()
			require.True(t, account.IsPoolModeRetryableStatus(http.StatusRequestEntityTooLarge))

			res, err := p.call(svc, c, account)
			require.Nil(t, res)
			require.Error(t, err)
			var fo *UpstreamFailoverError
			require.False(t, errors.As(err, &fo), "context-window 413 must never fail over even when pool retries 413")
			require.True(t, IsOpenAIContextWindowRejection(err))
			require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
			require.True(t, IsResponseCommitted(c))
			require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
			require.Equal(t, "error", gjson.Get(rec.Body.String(), "type").String())
			require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
			require.Empty(t, repo.modelRateLimitCalls)
			require.Zero(t, repo.tempCalls)
		})

		t.Run(p.name+"/body_limit_413_classified_without_same_account_retry", func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(anthropicReqBody))
			svc := &OpenAIGatewayService{
				cfg: &config.Config{},
				httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusRequestEntityTooLarge,
					Header:     http.Header{"Content-Type": {"text/html"}},
					Body:       io.NopCloser(strings.NewReader(htmlBody413)),
				}},
			}
			account := p.acc()
			require.True(t, account.IsPoolModeRetryableStatus(http.StatusRequestEntityTooLarge))

			res, err := p.call(svc, c, account)
			require.Nil(t, res)
			var fo *UpstreamFailoverError
			require.ErrorAs(t, err, &fo)
			require.True(t, fo.IsOpenAIRequestBodyTooLarge(), "non-context-window 413 must carry openai_request_body_too_large reason")
			require.False(t, fo.RetryableOnSameAccount)
			require.True(t, fo.SameAccountRetryBudgetExhausted)
			require.Equal(t, http.StatusRequestEntityTooLarge, fo.ClientStatusCode)
			require.Equal(t, OpenAIRequestBodyTooLargeClientMessage, fo.ClientMessage)
			require.False(t, c.Writer.Written())
		})
	}
}

// 5. [Part B2 P1-2] Messages buffered & streaming SSE context-window failures must not fail over.
func TestMessagesContextWindow_BufferedAndStreamingSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "gpt-5.4"
	const created = `data: {"type":"response.created","response":{"id":"resp_ctx_msg","model":"gpt-5.4","status":"in_progress"}}` + "\n\n"
	const delta = `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"partial hello"}` + "\n\n"
	const failedCtx = `event: response.failed` + "\n" +
		`data: {"type":"response.failed","response":{"id":"resp_ctx_msg","status":"failed","error":{"code":"context_length_exceeded","message":"Your input exceeds the context window"},"usage":{"input_tokens":42,"output_tokens":7,"total_tokens":49}}}` + "\n\n"

	t.Run("buffered_response_failed_writes_anthropic_400_without_failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-msg-buf"}},
			Body:       io.NopCloser(strings.NewReader(created + failedCtx)),
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		res, err := svc.handleAnthropicBufferedStreamingResponse(resp, c, model, model, model, time.Now(), &Account{ID: 9501, Platform: PlatformOpenAI})
		require.Nil(t, res)
		require.Error(t, err)
		var fo *UpstreamFailoverError
		require.False(t, errors.As(err, &fo))
		require.True(t, IsOpenAIContextWindowRejection(err))
		require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
		require.True(t, IsResponseCommitted(c))
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, "error", gjson.Get(rec.Body.String(), "type").String())
		require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
		require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "context window")
	})

	t.Run("streaming_before_output_writes_anthropic_400_without_failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-msg-pre"}},
			Body:       io.NopCloser(strings.NewReader(created + failedCtx)),
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		res, err := svc.handleAnthropicStreamingResponse(resp, c, model, model, model, time.Now(), &Account{ID: 9502, Platform: PlatformOpenAI})
		require.Nil(t, res)
		require.Error(t, err)
		var fo *UpstreamFailoverError
		require.False(t, errors.As(err, &fo))
		require.True(t, IsOpenAIContextWindowRejection(err))
		require.True(t, IsResponseCommitted(c))
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, "error", gjson.Get(rec.Body.String(), "type").String())
		require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
	})

	t.Run("streaming_after_output_emits_anthropic_sse_error_and_preserves_usage", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-msg-post"}},
			Body:       io.NopCloser(strings.NewReader(created + delta + failedCtx)),
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		res, err := svc.handleAnthropicStreamingResponse(resp, c, model, model, model, time.Now(), &Account{ID: 9503, Platform: PlatformOpenAI})
		require.Error(t, err)
		var fo *UpstreamFailoverError
		require.False(t, errors.As(err, &fo))
		require.True(t, IsOpenAIContextWindowRejection(err))
		require.True(t, IsResponseCommitted(c))
		require.NotNil(t, res, "observed usage must be preserved after output")
		require.Equal(t, 42, res.Usage.InputTokens)
		require.Equal(t, 7, res.Usage.OutputTokens)

		wire := rec.Body.String()
		require.Contains(t, wire, "partial hello")
		require.Contains(t, wire, "event: error\ndata: ")
		require.NotContains(t, wire, "event: message_stop")
		idx := strings.Index(wire, "event: error\ndata: ")
		require.GreaterOrEqual(t, idx, 0)
		errJSON := strings.TrimSpace(strings.Split(wire[idx+len("event: error\ndata: "):], "\n")[0])
		require.Equal(t, "error", gjson.Get(errJSON, "type").String())
		require.Equal(t, "invalid_request_error", gjson.Get(errJSON, "error.type").String())
		require.Contains(t, gjson.Get(errJSON, "error.message").String(), "context window")
	})

	bareErrorCases := []struct {
		name      string
		errorSSE  string
		wantInTok int
		wantOut   int
	}{
		{
			name: "top_level_code_with_trailing_blank_line_eof_no_response_failed",
			errorSSE: "event: error\n" +
				`data: {"type":"error","code":"context_length_exceeded","message":"Your input exceeds the context window","usage":{"input_tokens":42,"output_tokens":7,"total_tokens":49}}` + "\n\n",
			wantInTok: 42,
			wantOut:   7,
		},
		{
			name: "top_level_code_eof_without_trailing_blank_line",
			errorSSE: "event: error\n" +
				`data: {"type":"error","code":"context_length_exceeded","message":"Your input exceeds the context window","usage":{"input_tokens":42,"output_tokens":7,"total_tokens":49}}`,
			wantInTok: 42,
			wantOut:   7,
		},
		{
			name: "nested_error_code_with_trailing_blank_line_eof_no_response_failed",
			errorSSE: "event: error\n" +
				`data: {"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Your input exceeds the context window"},"usage":{"input_tokens":42,"output_tokens":7,"total_tokens":49}}` + "\n\n",
			wantInTok: 42,
			wantOut:   7,
		},
		{
			name: "nested_error_code_eof_without_trailing_blank_line",
			errorSSE: "event: error\n" +
				`data: {"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Your input exceeds the context window"},"usage":{"input_tokens":42,"output_tokens":7,"total_tokens":49}}`,
			wantInTok: 42,
			wantOut:   7,
		},
	}

	for _, tc := range bareErrorCases {
		t.Run("buffered_bare_error_"+tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-msg-buf-bare"}},
				Body:       io.NopCloser(strings.NewReader(created + tc.errorSSE)),
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			res, err := svc.handleAnthropicBufferedStreamingResponse(resp, c, model, model, model, time.Now(), &Account{ID: 9504, Platform: PlatformOpenAI})
			require.Nil(t, res)
			require.Error(t, err)
			var fo *UpstreamFailoverError
			require.False(t, errors.As(err, &fo))
			require.True(t, IsOpenAIContextWindowRejection(err))
			require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
			require.True(t, IsResponseCommitted(c))
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Equal(t, "error", gjson.Get(rec.Body.String(), "type").String())
			require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
			require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "context window")
		})

		t.Run("streaming_before_output_bare_error_"+tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-msg-pre-bare"}},
				Body:       io.NopCloser(strings.NewReader(created + tc.errorSSE)),
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			res, err := svc.handleAnthropicStreamingResponse(resp, c, model, model, model, time.Now(), &Account{ID: 9505, Platform: PlatformOpenAI})
			require.Nil(t, res)
			require.Error(t, err)
			var fo *UpstreamFailoverError
			require.False(t, errors.As(err, &fo))
			require.True(t, IsOpenAIContextWindowRejection(err))
			require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
			require.True(t, IsResponseCommitted(c))
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Equal(t, "error", gjson.Get(rec.Body.String(), "type").String())
			require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
			require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "context window")
		})

		t.Run("streaming_after_output_bare_error_"+tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-msg-post-bare"}},
				Body:       io.NopCloser(strings.NewReader(created + delta + tc.errorSSE)),
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			res, err := svc.handleAnthropicStreamingResponse(resp, c, model, model, model, time.Now(), &Account{ID: 9506, Platform: PlatformOpenAI})
			require.Error(t, err)
			var fo *UpstreamFailoverError
			require.False(t, errors.As(err, &fo))
			require.True(t, IsOpenAIContextWindowRejection(err))
			require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
			require.True(t, IsResponseCommitted(c))
			require.NotNil(t, res, "observed usage must be preserved after output")
			require.Equal(t, tc.wantInTok, res.Usage.InputTokens)
			require.Equal(t, tc.wantOut, res.Usage.OutputTokens)

			wire := rec.Body.String()
			require.Contains(t, wire, "partial hello")
			require.Contains(t, wire, "event: error\ndata: ")
			require.NotContains(t, wire, "event: message_stop")
			idx := strings.Index(wire, "event: error\ndata: ")
			require.GreaterOrEqual(t, idx, 0)
			errJSON := strings.TrimSpace(strings.Split(wire[idx+len("event: error\ndata: "):], "\n")[0])
			require.Equal(t, "error", gjson.Get(errJSON, "type").String())
			require.Equal(t, "invalid_request_error", gjson.Get(errJSON, "error.type").String())
			require.Contains(t, gjson.Get(errJSON, "error.message").String(), "context window")
		})
	}

	t.Run("streaming_keepalive_path_bare_error_eof_without_response_failed", func(t *testing.T) {
		bareErrNoTrailingNewline := "event: error\n" +
			`data: {"type":"error","code":"context_length_exceeded","message":"Your input exceeds the context window","usage":{"input_tokens":42,"output_tokens":7,"total_tokens":49}}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-msg-ka-bare"}},
			Body:       io.NopCloser(strings.NewReader(created + delta + bareErrNoTrailingNewline)),
		}
		cfg := &config.Config{}
		cfg.Gateway.StreamKeepaliveInterval = 1
		svc := &OpenAIGatewayService{cfg: cfg}
		res, err := svc.handleAnthropicStreamingResponse(resp, c, model, model, model, time.Now(), &Account{ID: 9509, Platform: PlatformOpenAI})
		require.Error(t, err)
		var fo *UpstreamFailoverError
		require.False(t, errors.As(err, &fo))
		require.True(t, IsOpenAIContextWindowRejection(err))
		require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
		require.True(t, IsResponseCommitted(c))
		require.NotNil(t, res)
		require.Equal(t, 42, res.Usage.InputTokens)
		require.Equal(t, 7, res.Usage.OutputTokens)
		require.Contains(t, rec.Body.String(), "event: error\ndata: ")
		require.NotContains(t, rec.Body.String(), "event: message_stop")
	})

	t.Run("unrelated_bare_error_preserves_existing_behavior", func(t *testing.T) {
		unrelatedBareError := "event: error\n" +
			`data: {"type":"error","code":"server_error","message":"Upstream overloaded"}` + "\n\n"

		// Buffered: still hits missing-terminal 502, NOT context-window 400.
		bufRec := httptest.NewRecorder()
		bufCtx, _ := gin.CreateTestContext(bufRec)
		bufCtx.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		bufResp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-msg-buf-unrelated"}},
			Body:       io.NopCloser(strings.NewReader(created + unrelatedBareError)),
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		bufRes, bufErr := svc.handleAnthropicBufferedStreamingResponse(bufResp, bufCtx, model, model, model, time.Now(), &Account{ID: 9507, Platform: PlatformOpenAI})
		require.Nil(t, bufRes)
		require.Error(t, bufErr)
		require.False(t, IsOpenAIContextWindowRejection(bufErr))
		require.Equal(t, http.StatusBadGateway, bufRec.Code)

		// Streaming: does not turn unrelated bare error into a context-window rejection.
		streamRec := httptest.NewRecorder()
		streamCtx, _ := gin.CreateTestContext(streamRec)
		streamCtx.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		streamResp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"rid-msg-stream-unrelated"}},
			Body:       io.NopCloser(strings.NewReader(created + unrelatedBareError)),
		}
		_, streamErr := svc.handleAnthropicStreamingResponse(streamResp, streamCtx, model, model, model, time.Now(), &Account{ID: 9508, Platform: PlatformOpenAI})
		require.False(t, IsOpenAIContextWindowRejection(streamErr))
		require.NotEqual(t, http.StatusBadRequest, streamRec.Code)
	})
}

// 6. [Part B2 P1-3] IsOpenAIContextWindowRejection & ShouldSkipOpenAISchedulerFailureReport
// cover HTTP + SSE rejections across Chat, raw Chat, Messages, and Responses and keep scheduler health neutral.
func TestContextWindow_ErrorMarkerAndSchedulerNeutralityAcrossAllPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctxErrBody := `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Your input exceeds the context window"}}`
	ctxFailedSSE := "event: response.failed\ndata: " +
		`{"type":"response.failed","response":{"id":"resp_cw","status":"failed","error":{"code":"context_length_exceeded","message":"Your input exceeds the context window"}}}` + "\n\n"

	require.False(t, IsOpenAIContextWindowRejection(nil))
	require.False(t, ShouldSkipOpenAISchedulerFailureReport(nil))
	require.False(t, IsOpenAIContextWindowRejection(errors.New("plain upstream error")))
	require.False(t, ShouldSkipOpenAISchedulerFailureReport(errors.New("plain upstream error")))

	t.Run("chat_and_raw_chat_http_400_and_sse", func(t *testing.T) {
		chatReq := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"huge"}]}`)
		for _, mode := range []string{"chat_http", "raw_chat_http"} {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(chatReq))
			svc := &OpenAIGatewayService{
				cfg: &config.Config{},
				httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(ctxErrBody)),
				}},
			}
			account := &Account{
				ID: 9601, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
			}
			var err error
			if mode == "raw_chat_http" {
				_, err = svc.forwardAsRawChatCompletions(context.Background(), c, account, chatReq, "")
			} else {
				_, err = svc.ForwardAsChatCompletions(context.Background(), c, account, chatReq, "", "")
			}
			require.Error(t, err)
			require.True(t, IsOpenAIContextWindowRejection(err), mode)
			require.True(t, ShouldSkipOpenAISchedulerFailureReport(err), mode)
		}

		for _, stream := range []bool{false, true} {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(ctxFailedSSE)),
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			var err error
			if stream {
				_, err = svc.handleChatStreamingResponse(resp, c, &Account{ID: 9602, Platform: PlatformOpenAI}, "gpt-5.4", "gpt-5.4", "gpt-5.4", false, time.Now())
			} else {
				_, err = svc.handleChatBufferedStreamingResponse(resp, c, &Account{ID: 9602, Platform: PlatformOpenAI}, "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now())
			}
			require.Error(t, err)
			require.True(t, IsOpenAIContextWindowRejection(err))
			require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
		}
	})

	t.Run("responses_http_and_passthrough_http_and_sse", func(t *testing.T) {
		respReq := []byte(`{"model":"gpt-5.4","stream":false,"input":"huge"}`)
		for _, tc := range []struct {
			name        string
			passthrough bool
			status      int
		}{
			{"standard_http_400", false, http.StatusBadRequest},
			{"standard_http_413", false, http.StatusRequestEntityTooLarge},
			{"passthrough_http_400", true, http.StatusBadRequest},
			{"passthrough_http_413", true, http.StatusRequestEntityTooLarge},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(respReq))
				svc := &OpenAIGatewayService{
					cfg: &config.Config{},
					httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: tc.status,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(ctxErrBody)),
					}},
				}
				account := &Account{
					ID: 9603, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
					Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
					Extra:       map[string]any{"openai_passthrough": tc.passthrough},
				}
				_, err := svc.Forward(context.Background(), c, account, respReq)
				require.Error(t, err)
				require.True(t, IsOpenAIContextWindowRejection(err))
				require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
			})
		}

		// Responses SSE streaming (non-passthrough & passthrough)
		for _, passthrough := range []bool{false, true} {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(ctxFailedSSE)),
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
			account := &Account{ID: 9604, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			var err error
			if passthrough {
				_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
			} else {
				_, err = svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
			}
			require.Error(t, err)
			require.True(t, IsOpenAIContextWindowRejection(err))
			require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
		}

		// Responses unary SSE (non-passthrough & passthrough)
		for _, passthrough := range []bool{false, true} {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(ctxFailedSSE)),
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			account := &Account{ID: 9605, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			var err error
			if passthrough {
				_, err = svc.handlePassthroughSSEToJSON(resp, c, []byte(ctxFailedSSE), "gpt-5.4", "gpt-5.4", account)
			} else {
				_, err = svc.handleSSEToJSON(resp, c, []byte(ctxFailedSSE), "gpt-5.4", "gpt-5.4", account)
			}
			require.Error(t, err)
			require.True(t, IsOpenAIContextWindowRejection(err))
			require.True(t, ShouldSkipOpenAISchedulerFailureReport(err))
		}
	})

	t.Run("scheduler_report_for_account_skips_context_window_error", func(t *testing.T) {
		resetOpenAIAdvancedSchedulerSettingCacheForTest()
		defer resetOpenAIAdvancedSchedulerSettingCacheForTest()

		gw := &OpenAIGatewayService{
			cfg:              &config.Config{},
			rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true"),
		}
		account := &Account{ID: 9606, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

		ctxErr := wrapOpenAIContextWindowError(errors.New("upstream rejected request: 400"))
		require.False(t, gw.ReportOpenAIAccountScheduleResultForAccount(account, false, nil, ctxErr))

		sched, ok := gw.getOpenAIAccountScheduler(context.Background()).(*defaultOpenAIAccountScheduler)
		require.True(t, ok)
		require.NotNil(t, sched)
		_, exists := sched.stats.accounts.Load(account.ID)
		require.False(t, exists, "context-window error must not record any scheduler failure stats")

		// Contrast: an ordinary error DOES record failure stats.
		gw.ReportOpenAIAccountScheduleResultForAccount(account, false, nil, errors.New("upstream 502"))
		rawStat, existsAfter := sched.stats.accounts.Load(account.ID)
		require.True(t, existsAfter)
		require.NotNil(t, rawStat)
	})
}

// 7. [Part B2 P1-4] Classified Chat & raw Chat post-output stream errors record
// MarkOpsStreamFailure (CountTowardsSLA=true, intended 502) and skip on client cancel.
func TestStreamReadError_ChatAndRawPostOutputRecordsOpsStreamFailureAndSLA(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("chat_streaming_post_output_http2_and_generic_record_ops_sla_502", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			cause    error
			wantCode string
		}{
			{"http2_reset", errors.New("stream error: stream ID 11; INTERNAL_ERROR; received from peer"), OpenAIUpstreamHTTP2StreamErrorCode},
			{"unexpected_eof", io.ErrUnexpectedEOF, OpenAIUpstreamStreamReadErrorCode},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}, "x-request-id": {"rid-chat-ops"}},
					Body: &openAIChatStreamReadErrorCloser{
						payload: []byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"),
						err:     tc.cause,
					},
				}
				svc := &OpenAIGatewayService{cfg: &config.Config{}}
				account := &Account{ID: 9701, Name: "chat-ops", Platform: PlatformOpenAI}
				res, err := svc.handleChatStreamingResponse(resp, c, account, "gpt-5.4", "gpt-5.4", "gpt-5.4", false, time.Now())
				require.NotNil(t, res)
				require.Error(t, err)

				code, msg, ok := OpenAIUpstreamStreamReadErrorDetails(err)
				require.True(t, ok)
				require.Equal(t, tc.wantCode, code)
				require.NotEmpty(t, msg)

				opsErr, hasOps := GetOpsStreamError(c)
				require.True(t, hasOps, "classified post-output Chat stream read error must record MarkOpsStreamFailure")
				require.True(t, opsErr.CountTowardsSLA)
				require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
				require.Equal(t, "upstream_error", opsErr.ErrType)
				require.Equal(t, tc.wantCode, opsErr.Code)
				require.Equal(t, http.StatusBadGateway, opsErr.UpstreamStatus)
				require.NotEmpty(t, opsErr.UpstreamErrors)
				require.NotContains(t, rec.Body.String(), "upstream_error", "service must not double-write extra error JSON into SSE stream")
			})
		}
	})

	t.Run("chat_streaming_client_cancel_does_not_mark_502_sla", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body: &openAIChatStreamReadErrorCloser{
				payload: []byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"),
				err:     io.ErrUnexpectedEOF,
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		_, err := svc.handleChatStreamingResponse(resp, c, &Account{ID: 9702, Platform: PlatformOpenAI}, "gpt-5.4", "gpt-5.4", "gpt-5.4", false, time.Now())
		require.Error(t, err)
		_, _, ok := OpenAIUpstreamStreamReadErrorDetails(err)
		require.False(t, ok)
		_, hasOps := GetOpsStreamError(c)
		require.False(t, hasOps, "client cancel must NOT mark 502 SLA failure")
	})

	t.Run("raw_chat_post_output_truncation_and_http2_record_ops_sla_502", func(t *testing.T) {
		account := &Account{
			ID: 9703, Name: "raw-ops", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
		}
		reqBody := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		chunk := "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5.4\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"half\"},\"finish_reason\":null}]}\n\n"

		for _, tc := range []struct {
			name     string
			body     io.ReadCloser
			wantCode string
		}{
			{
				name:     "clean_eof_truncation",
				body:     io.NopCloser(strings.NewReader(chunk)),
				wantCode: OpenAIUpstreamStreamTruncatedCode,
			},
			{
				name: "http2_reset_after_output",
				body: &openAIChatStreamReadErrorCloser{
					payload: []byte(chunk),
					err:     errors.New("stream error: stream ID 15; INTERNAL_ERROR; received from peer"),
				},
				wantCode: OpenAIUpstreamHTTP2StreamErrorCode,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
				svc := &OpenAIGatewayService{
					cfg: &config.Config{},
					httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}, "x-request-id": {"rid-raw-ops"}},
						Body:       tc.body,
					}},
				}
				res, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, reqBody, "")
				require.NotNil(t, res)
				require.Error(t, err)
				code, msg, ok := OpenAIUpstreamStreamReadErrorDetails(err)
				require.True(t, ok)
				require.Equal(t, tc.wantCode, code)
				require.NotEmpty(t, msg)

				opsErr, hasOps := GetOpsStreamError(c)
				require.True(t, hasOps, "post-output raw truncation/read error must record MarkOpsStreamFailure")
				require.True(t, opsErr.CountTowardsSLA)
				require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
				require.Equal(t, "upstream_error", opsErr.ErrType)
				require.Equal(t, tc.wantCode, opsErr.Code)
				require.Equal(t, http.StatusBadGateway, opsErr.UpstreamStatus)
				require.NotEmpty(t, opsErr.UpstreamErrors)
			})
		}

		// Client cancel on raw stream must NOT mark 502 SLA.
		recCancel := httptest.NewRecorder()
		cCancel, _ := gin.CreateTestContext(recCancel)
		ctxCancel, cancel := context.WithCancel(context.Background())
		cancel()
		cCancel.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody)).WithContext(ctxCancel)
		svcCancel := &OpenAIGatewayService{
			cfg: &config.Config{},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(chunk)),
			}},
		}
		_, errCancel := svcCancel.forwardAsRawChatCompletions(ctxCancel, cCancel, account, reqBody, "")
		require.NoError(t, errCancel)
		_, hasOpsCancel := GetOpsStreamError(cCancel)
		require.False(t, hasOpsCancel)
	})
}

// 8. [Part B2 P2-1 & P2-2] Raw stream truncation JSON validation & bare JSON passthrough tracking.
func TestRawStreamTruncation_JSONValidationAndBareJSONPassthrough(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("truncated_json_with_finish_reason_or_usage_still_detected_as_truncated", func(t *testing.T) {
		truncatedCases := []struct {
			name    string
			payload string
		}{
			{
				name:    "finish_reason_present_but_closing_brace_missing",
				payload: `{"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1`,
			},
			{
				name:    "usage_object_present_but_trailing_json_truncated",
				payload: `{"usage":{"prompt_tokens":10,"completion_tokens":5},"choices":[{"delta":{"content":"hi"`,
			},
			{
				name:    "non_string_finish_reason_number",
				payload: `{"choices":[{"delta":{"content":"hi"},"finish_reason":123}]}`,
			},
			{
				name:    "non_string_finish_reason_bool",
				payload: `{"choices":[{"delta":{"content":"hi"},"finish_reason":true}]}`,
			},
			{
				name:    "non_string_finish_reason_object",
				payload: `{"choices":[{"delta":{"content":"hi"},"finish_reason":{}}]}`,
			},
			{
				name:    "blank_string_finish_reason",
				payload: `{"choices":[{"delta":{"content":"hi"},"finish_reason":"   "}]}`,
			},
		}

		for _, tc := range truncatedCases {
			t.Run(tc.name, func(t *testing.T) {
				var st openAIRawStreamTerminalState
				st.ObserveDataLine(tc.payload)
				require.False(t, st.Terminated(), "invalid/truncated JSON or non-string finish_reason must not mark terminated")
				require.True(t, st.IsTruncated())
			})
		}

		// Valid string finish_reason / valid usage object / [DONE] all mark terminated.
		for _, validPayload := range []string{
			"[DONE]",
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2}}`,
		} {
			var st openAIRawStreamTerminalState
			st.ObserveDataLine(validPayload)
			require.True(t, st.Terminated(), validPayload)
			require.False(t, st.IsTruncated(), validPayload)
		}
	})

	account := &Account{
		ID: 9801, Name: "raw-trunc", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
	}
	reqBody := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":true}`)
	newSvc := func(body string) *OpenAIGatewayService {
		return &OpenAIGatewayService{
			cfg: &config.Config{},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}},
		}
	}

	t.Run("bare_json_passthrough_not_misclassified_as_truncated_with_refusal_detector_active", func(t *testing.T) {
		singleLineBareJSON := `{"id":"chatcmpl-bare-1","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`
		multiLineBareJSON := "{\n  \"id\": \"chatcmpl-bare-2\",\n  \"object\": \"chat.completion\",\n  \"choices\": [{\"index\": 0, \"message\": {\"role\": \"assistant\", \"content\": \"world\"}, \"finish_reason\": \"stop\"}]\n}"

		for _, tc := range []struct {
			name string
			body string
		}{
			{"single_line_bare_json", singleLineBareJSON},
			{"multi_line_bare_json", multiLineBareJSON},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
				res, err := newSvc(tc.body).forwardAsRawChatCompletions(context.Background(), c, account, reqBody, "")
				require.NoError(t, err, "valid bare JSON passthrough must not be misclassified as truncated SSE")
				require.NotNil(t, res)
				require.Contains(t, rec.Body.String(), "chatcmpl-bare")
			})
		}
	})

	t.Run("empty_200_comment_only_sse_and_role_only_sse_still_caught_as_truncated", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"empty_200", ""},
			{"blank_lines_only", "\n\n   \n"},
			{"comment_only_sse", ": keepalive\n\n: ping\n\n"},
			{"event_and_id_only_sse", "event: ping\nid: 1\n\n"},
			{"role_only_sse", "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5.4\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n"},
			{"truncated_json_with_finish_reason_chunk", "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1\n\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(reqBody))
				res, err := newSvc(tc.body).forwardAsRawChatCompletions(context.Background(), c, account, reqBody, "")
				require.Nil(t, res)
				var fo *UpstreamFailoverError
				require.ErrorAs(t, err, &fo, "case %s must fail over as truncated", tc.name)
				require.Equal(t, http.StatusBadGateway, fo.StatusCode)
				require.Equal(t, OpenAIUpstreamStreamTruncatedCode, gjson.GetBytes(fo.ResponseBody, "error.code").String())
				require.False(t, c.Writer.Written())
			})
		}
	})
}
