//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T16：Grok 上游响应模型审计的窄回归。
//
// 覆盖已复现的真实契约缺口：
//   - 原生 /v1/responses JSON / SSE 的 result.UpstreamResponseModel
//   - 转换后 Chat bridge / Messages 的流式与缓冲聚合观测
//   - 缓冲聚合终止帧缺 model 时保留首个声明（有界观测）
//   - 未做模型映射的 raw Chat 也要观测
//   - Chat 成功用量与缺用量 failover 不被审计改动影响
//
// 全部断言只涉及只读审计字段与既有转发语义，不触碰展示/计价模型。

func t16GrokContext(path string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, nil)
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("api_key", &APIKey{ID: 96001})
	return c, rec
}

func t16GrokAPIKeyAccount(id int64) *Account {
	return &Account{
		ID:          id,
		Name:        "grok-api-key-t16",
		Platform:    PlatformGrok,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Credentials: map[string]any{"api_key": "test-key", "base_url": "https://api.x.ai/v1"},
	}
}

func t16GrokHTTPResponse(contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func t16GrokResponsesJSON(model string) string {
	if model == "" {
		return `{"id":"resp_t16","object":"response","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1}}`
	}
	return fmt.Sprintf(`{"id":"resp_t16","object":"response","model":%q,"status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1}}`, model)
}

// t16GrokResponsesSSE 构造 Responses SSE；createdModel 为空时不发 response.created。
func t16GrokResponsesSSE(createdModel, completedModel string) string {
	lines := make([]string, 0, 8)
	if createdModel != "" {
		lines = append(lines, fmt.Sprintf(`data: {"type":"response.created","response":{"id":"resp_t16","model":%q,"output":[]}}`, createdModel), "")
	}
	lines = append(lines, `data: {"type":"response.output_text.delta","sequence_number":0,"delta":"ok"}`, "")
	completed := `{"id":"resp_t16","object":"response","status":"completed","output":[{"type":"message","id":"msg_t16","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2,"output_tokens":1}}`
	if completedModel != "" {
		completed = fmt.Sprintf(`{"id":"resp_t16","object":"response","model":%q,"status":"completed","output":[{"type":"message","id":"msg_t16","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2,"output_tokens":1}}`, completedModel)
	}
	lines = append(lines, `data: {"type":"response.completed","sequence_number":1,"response":`+completed+`}`, "")
	return strings.Join(lines, "\n")
}

func t16GrokChatJSON(model string) string {
	return fmt.Sprintf(`{"id":"chatcmpl_t16","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`, model)
}

func t16GrokChatSSE(model string) string {
	return strings.Join([]string{
		fmt.Sprintf(`data: {"id":"chatcmpl_t16","object":"chat.completion.chunk","model":%q,"choices":[{"index":0,"delta":{"content":"ok"}}]}`, model),
		"",
		fmt.Sprintf(`data: {"id":"chatcmpl_t16","object":"chat.completion.chunk","model":%q,"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`, model),
		"",
		"data: [DONE]",
		"",
	}, "\n") + "\n"
}

// t16GrokChatSSEWithoutUsage 复现缺用量 failover：Grok Chat 流式无 usage 帧。
func t16GrokChatSSEWithoutUsage(model string) string {
	return strings.Join([]string{
		fmt.Sprintf(`data: {"id":"chatcmpl_t16","object":"chat.completion.chunk","model":%q,"choices":[{"index":0,"delta":{"content":"ok"}}]}`, model),
		"",
		"data: [DONE]",
		"",
	}, "\n") + "\n"
}

func t16GrokOAuthService(upstream *httpUpstreamRecorder, accounts ...*Account) *OpenAIGatewayService {
	byID := make(map[int64]*Account, len(accounts))
	for _, account := range accounts {
		byID[account.ID] = account
	}
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: byID}}
	return &OpenAIGatewayService{
		cfg:               rawChatCompletionsTestConfig(),
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		accountRepo:       repo,
	}
}

// TestT16GrokNativeResponseAudit 原生 Responses 成功响应：审计字段落地且不改客户端模型。
func TestT16GrokNativeResponseAudit(t *testing.T) {
	cases := []struct {
		name     string
		stream   bool
		sse      bool
		returned string
	}{
		{name: "json", returned: "grok-4.5-build"},
		{name: "sse", stream: true, sse: true, returned: "grok-4.5-build"},
		{name: "sse-aggregate", sse: true, returned: "grok-4.5-build"},
		{name: "sse-missing-model", stream: true, sse: true},
		{name: "json-missing-model"},
	}
	for i, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			c, rec := t16GrokContext("/v1/responses")
			contentType, body := "application/json", t16GrokResponsesJSON(tt.returned)
			if tt.sse {
				contentType, body = "text/event-stream", t16GrokResponsesSSE("", tt.returned)
			}
			upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse(contentType, body)}
			request := []byte(fmt.Sprintf(`{"model":"composer-2.5","input":"hi","stream":%t}`, tt.stream))

			result, err := (&OpenAIGatewayService{httpUpstream: upstream}).
				Forward(context.Background(), c, t16GrokAPIKeyAccount(96100+int64(i)), request)
			require.NoError(t, err)

			require.Equal(t, "composer-2.5", result.Model)
			require.Equal(t, "grok-composer-2.5-fast", result.UpstreamModel)
			require.Equal(t, tt.stream, result.Stream)
			require.Equal(t, tt.returned, ObservedUpstreamResponseModel(c))
			require.Equal(t, tt.returned, result.UpstreamResponseModel)
			mismatch := upstreamModelMismatch(result.UpstreamModel, result.UpstreamResponseModel)
			if tt.returned == "" {
				require.Nil(t, mismatch)
			} else {
				require.NotNil(t, mismatch)
				require.True(t, *mismatch)
			}
			if tt.sse && !tt.stream {
				require.True(t, gjson.Valid(rec.Body.String()))
				require.Equal(t, "composer-2.5", gjson.Get(rec.Body.String(), "model").String())
			}
			require.NotContains(t, rec.Body.String(), "grok-4.5-build", "客户端模型不得被上游模型替换")
		})
	}
}

// TestT16GrokNativeAuditTerminalWins 同一次尝试内先声明后冲突时，终止帧的模型胜出。
func TestT16GrokNativeAuditTerminalWins(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			c, rec := t16GrokContext("/v1/responses")
			upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", t16GrokResponsesSSE("grok-4.5", "grok-4.7-build"))}
			request := []byte(fmt.Sprintf(`{"model":"composer-2.5","input":"hi","stream":%t}`, stream))

			result, err := (&OpenAIGatewayService{httpUpstream: upstream}).
				Forward(context.Background(), c, t16GrokAPIKeyAccount(96120), request)
			require.NoError(t, err)
			require.Equal(t, "grok-4.7-build", ObservedUpstreamResponseModel(c))
			require.Equal(t, "grok-4.7-build", result.UpstreamResponseModel)
			require.Contains(t, rec.Body.String(), `"model":"composer-2.5"`)
			require.NotContains(t, rec.Body.String(), "grok-4.7-build")
		})
	}
}

func TestT16GrokNativeAuditClearsPreviousObservation(t *testing.T) {
	c, _ := t16GrokContext("/v1/responses")
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		t16GrokHTTPResponse("application/json", t16GrokResponsesJSON("grok-4.5-build")),
		t16GrokHTTPResponse("application/json", t16GrokResponsesJSON("")),
	}}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := t16GrokAPIKeyAccount(96121)
	request := []byte(`{"model":"grok-4.5","input":"hi","stream":false}`)
	first, err := svc.Forward(context.Background(), c, account, request)
	require.NoError(t, err)
	require.Equal(t, "grok-4.5-build", first.UpstreamResponseModel)

	fresh, rec := t16GrokContext("/v1/responses")
	c.Writer = fresh.Writer
	second, err := svc.Forward(context.Background(), c, account, request)
	require.NoError(t, err)
	require.Empty(t, second.UpstreamResponseModel)
	require.Empty(t, ObservedUpstreamResponseModel(c))
	require.Nil(t, upstreamModelMismatch(second.UpstreamModel, second.UpstreamResponseModel))
	require.False(t, gjson.Get(rec.Body.String(), "model").Exists())
}

func TestT16GrokNativeAuditDiscardsFailedAttemptModel(t *testing.T) {
	t.Run("same-account-encrypted-recovery", func(t *testing.T) {
		c, rec := t16GrokContext("/v1/responses")
		failed := t16GrokHTTPResponse("application/json", `{"code":"invalid-argument","error":"Could not decrypt the provided encrypted_content. Ensure the value is unmodified.","model":"grok-failed-attempt"}`)
		failed.StatusCode = http.StatusBadRequest
		upstream := &httpUpstreamRecorder{responses: []*http.Response{
			failed, t16GrokHTTPResponse("application/json", t16GrokResponsesJSON("grok-4.7-build")),
		}}
		account := healthyGrokOAuthGatewayTestAccount(96122, "fixture-token-a")
		request := []byte(`{"model":"grok-4.7","previous_response_id":"resp_valid_history","input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"visible"}],"encrypted_content":"opaque-fixture"},{"type":"message","role":"user","content":"hi"}],"stream":false}`)

		result, err := t16GrokOAuthService(upstream, account).Forward(context.Background(), c, account, request)
		require.NoError(t, err)
		require.Len(t, upstream.requests, 2)
		require.Equal(t, upstream.requests[0].Header.Get("Authorization"), upstream.requests[1].Header.Get("Authorization"))
		require.Equal(t, "grok-4.7-build", result.UpstreamResponseModel)
		require.Equal(t, "grok-4.7-build", ObservedUpstreamResponseModel(c))
		require.NotContains(t, rec.Body.String(), "grok-failed-attempt")
	})

	t.Run("different-account", func(t *testing.T) {
		c, firstRec := t16GrokContext("/v1/responses")
		failed := t16GrokHTTPResponse("application/json", `{"error":{"message":"temporary"},"model":"grok-failed-attempt"}`)
		failed.StatusCode = http.StatusServiceUnavailable
		upstream := &httpUpstreamRecorder{responses: []*http.Response{
			failed, t16GrokHTTPResponse("application/json", t16GrokResponsesJSON("grok-4.7-build")),
		}}
		first := healthyGrokOAuthGatewayTestAccount(96123, "fixture-token-a")
		second := healthyGrokOAuthGatewayTestAccount(96124, "fixture-token-b")
		svc := t16GrokOAuthService(upstream, first, second)
		request := []byte(`{"model":"grok-4.7","input":"hi","stream":false}`)

		_, err := svc.Forward(context.Background(), c, first, request)
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.Empty(t, firstRec.Body.String())
		fresh, rec := t16GrokContext("/v1/responses")
		c.Writer = fresh.Writer
		result, err := svc.Forward(context.Background(), c, second, request)
		require.NoError(t, err)
		require.Len(t, upstream.requests, 2)
		require.NotEqual(t, upstream.requests[0].Header.Get("Authorization"), upstream.requests[1].Header.Get("Authorization"))
		require.Equal(t, "grok-4.7-build", result.UpstreamResponseModel)
		require.Equal(t, "grok-4.7-build", ObservedUpstreamResponseModel(c))
		require.NotContains(t, rec.Body.String(), "grok-failed-attempt")
	})
}

// TestT16GrokChatRawAudit 未做模型映射的 raw Chat 也必须观测上游实际模型。
func TestT16GrokChatRawAudit(t *testing.T) {
	cases := []struct {
		name   string
		stream bool
	}{
		{name: "json", stream: false},
		{name: "sse", stream: true},
	}
	for i, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			c, rec := t16GrokContext("/v1/chat/completions")
			resp := t16GrokHTTPResponse("application/json", t16GrokChatJSON("grok-4.5-build"))
			if tt.stream {
				resp = t16GrokHTTPResponse("text/event-stream", t16GrokChatSSE("grok-4.5-build"))
			}
			upstream := &httpUpstreamRecorder{resp: resp}
			// 直接透传一个 Grok 原生模型，映射前后相同：旧实现的"已映射才观测"分支会漏掉它。
			request := []byte(fmt.Sprintf(`{"model":"grok-4.5","messages":[{"role":"user","content":"hi"}],"stream":%t}`, tt.stream))
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

			result, err := svc.ForwardAsChatCompletions(context.Background(), c, t16GrokAPIKeyAccount(96200+int64(i)), request, "", "")
			require.NoError(t, err)

			require.Equal(t, "https://api.x.ai/v1/chat/completions", upstream.lastReq.URL.String())
			require.Equal(t, "grok-4.5", result.UpstreamModel)
			require.Equal(t, "grok-4.5-build", ObservedUpstreamResponseModel(c))
			require.Equal(t, "grok-4.5-build", result.UpstreamResponseModel)
			require.Equal(t, 2, result.Usage.InputTokens)
			require.Equal(t, 1, result.Usage.OutputTokens)
			// 客户端模型改写口径不变：未映射时原样透传上游 model 字段。
			require.Contains(t, rec.Body.String(), `"model":"grok-4.5-build"`)
		})
	}
}

// TestT16GrokChatMissingUsageFailover Grok Chat 成功帧但无用量时仍按原契约 failover。
func TestT16GrokChatMissingUsageFailover(t *testing.T) {
	c, _ := t16GrokContext("/v1/chat/completions")
	upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", t16GrokChatSSEWithoutUsage("grok-4.5-build"))}
	request := []byte(`{"model":"grok-4.5","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

	_, err := svc.ForwardAsChatCompletions(context.Background(), c, t16GrokAPIKeyAccount(96300), request, "", "")
	require.Error(t, err)
	var failover *UpstreamFailoverError
	require.True(t, errors.As(err, &failover), "缺用量必须是可选号重试的 typed failover")
	require.Equal(t, "grok_missing_usage", string(failover.Reason))
}

// TestT16GrokChatBridgeAudit 转换后的 Chat bridge（Grok OAuth + 缓存身份）流式与缓冲聚合。
func TestT16GrokChatBridgeAudit(t *testing.T) {
	for i, stream := range []bool{false, true} {
		name := "aggregate"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			c, rec := t16GrokContext("/v1/chat/completions")
			account := healthyGrokOAuthGatewayTestAccount(96400+int64(i), "access-token")
			upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", t16GrokResponsesSSE("", "grok-4.5-build"))}
			request := []byte(fmt.Sprintf(`{"model":"grok-4.5","messages":[{"role":"user","content":"hi"}],"stream":%t,"prompt_cache_key":"stable-session"}`, stream))

			result, err := t16GrokOAuthService(upstream, account).
				ForwardAsChatCompletions(context.Background(), c, account, request, "", "")
			require.NoError(t, err)

			require.Equal(t, grokChatResponsesEndpoint, result.UpstreamEndpoint)
			require.Contains(t, upstream.lastReq.URL.String(), "/responses")
			require.Equal(t, "grok-4.5-build", ObservedUpstreamResponseModel(c))
			require.Equal(t, "grok-4.5-build", result.UpstreamResponseModel)
			require.Equal(t, 2, result.Usage.InputTokens)
			require.Equal(t, 1, result.Usage.OutputTokens)
			require.NotContains(t, rec.Body.String(), "grok-4.5-build")
		})
	}
}

// TestT16GrokMessagesAudit 转换后的 Anthropic Messages 流式与缓冲聚合。
func TestT16GrokMessagesAudit(t *testing.T) {
	for i, stream := range []bool{false, true} {
		name := "aggregate"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			c, rec := t16GrokContext("/v1/messages")
			account := healthyGrokOAuthGatewayTestAccount(96500+int64(i), "access-token")
			upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", t16GrokResponsesSSE("", "grok-4.5-build"))}
			request := []byte(fmt.Sprintf(`{"model":"grok-4.5","max_tokens":32,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream))

			result, err := t16GrokOAuthService(upstream, account).
				ForwardAsAnthropic(context.Background(), c, account, request, "", "")
			require.NoError(t, err)

			require.Equal(t, "grok-4.5", result.Model)
			require.Equal(t, "grok-4.5", result.UpstreamModel)
			require.Equal(t, "grok-4.5-build", ObservedUpstreamResponseModel(c))
			require.Equal(t, "grok-4.5-build", result.UpstreamResponseModel)
			require.Equal(t, 2, result.Usage.InputTokens)
			require.Equal(t, 1, result.Usage.OutputTokens)
			require.NotContains(t, rec.Body.String(), "grok-4.5-build")
		})
	}
}

func TestT16GrokConvertedAggregateModelBoundaries(t *testing.T) {
	boundedModel := strings.Repeat("界", upstreamResponseModelMaxLength)
	tests := []struct{ name, sse, want string }{
		{"terminal-wins", t16GrokResponsesSSE("grok-4.5", "grok-4.7-build"), "grok-4.7-build"},
		{"same-model", t16GrokResponsesSSE("grok-4.7-build", "grok-4.7-build"), "grok-4.7-build"},
		{"no-model", t16GrokResponsesSSE("", ""), ""},
		{"previous-model-with-missing-terminal", t16GrokResponsesSSE("grok-4.5", ""), "grok-4.5"},
		{"bounded-previous-model", t16GrokResponsesSSE(boundedModel+strings.Repeat("界", 50), ""), boundedModel},
		{"repeated-priors", strings.Repeat(fmt.Sprintf(`data: {"type":"response.in_progress","response":{"model":%q}}`+"\n\n", boundedModel+strings.Repeat("外", 50)), 48) + t16GrokResponsesSSE("grok-later", ""), boundedModel},
	}
	for _, tc := range tests {
		for _, entry := range []string{"chat", "messages"} {
			t.Run(entry+"/"+tc.name, func(t *testing.T) {
				account := healthyGrokOAuthGatewayTestAccount(96605, "fixture-token")
				upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", tc.sse)}
				svc := t16GrokOAuthService(upstream, account)
				var result *OpenAIForwardResult
				var rec *httptest.ResponseRecorder
				var err error
				if entry == "chat" {
					var c *gin.Context
					c, rec = t16GrokContext("/v1/chat/completions")
					request := []byte(`{"model":"grok-4.5","messages":[{"role":"user","content":"hi"}],"stream":false,"prompt_cache_key":"stable-session"}`)
					result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, request, "", "")
				} else {
					var c *gin.Context
					c, rec = t16GrokContext("/v1/messages")
					request := []byte(`{"model":"grok-4.5","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)
					result, err = svc.ForwardAsAnthropic(context.Background(), c, account, request, "", "")
				}
				require.NoError(t, err)
				require.False(t, result.Stream)
				require.Equal(t, tc.want, result.UpstreamResponseModel)
				require.Len(t, upstream.requests, 1)
				require.True(t, strings.HasSuffix(upstream.lastReq.URL.Path, "/responses"))
				require.Equal(t, "grok-4.5", gjson.Get(rec.Body.String(), "model").String())
			})
		}
	}
}

func TestT16GrokAuditNonGrokAggregateKeepsTerminalModel(t *testing.T) {
	for _, entry := range []string{"chat", "messages"} {
		t.Run(entry, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", t16GrokResponsesSSE("gpt-5.4-mini", "gpt-5.4"))}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			var result *OpenAIForwardResult
			var rec *httptest.ResponseRecorder
			var err error
			if entry == "chat" {
				var c *gin.Context
				c, rec = t16GrokContext("/v1/chat/completions")
				account := &Account{ID: 96606, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{
					"access_token": "fixture-token", "chatgpt_account_id": "fixture-account",
				}}
				request := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}],"stream":false}`)
				result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, request, "", "gpt-5.4")
			} else {
				var c *gin.Context
				c, rec = t16GrokContext("/v1/messages")
				request := []byte(`{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"stream":false}`)
				result, err = svc.ForwardAsAnthropic(context.Background(), c, rawChatCompletionsTestAccount(), request, "", "")
			}
			require.NoError(t, err)
			require.False(t, result.Stream)
			require.Equal(t, "gpt-5.4", result.UpstreamResponseModel)
			require.Equal(t, result.Model, gjson.Get(rec.Body.String(), "model").String())
			require.NotContains(t, rec.Body.String(), "gpt-5.4-mini")
		})
	}
}

// TestT16GrokConvertedPriorModelFallback 终端帧缺 model 时保留首个声明，且有界（200 rune）。
func TestT16GrokConvertedPriorModelFallback(t *testing.T) {
	sse := t16GrokResponsesSSE("grok-4.5", "")
	sseConflict := t16GrokResponsesSSE("grok-4.5", "grok-4.7-build")

	t.Run("chat-bridge-aggregate", func(t *testing.T) {
		c, _ := t16GrokContext("/v1/chat/completions")
		account := healthyGrokOAuthGatewayTestAccount(96600, "access-token")
		upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", sse)}
		request := []byte(`{"model":"grok-4.5","messages":[{"role":"user","content":"hi"}],"stream":false,"prompt_cache_key":"stable-session"}`)

		result, err := t16GrokOAuthService(upstream, account).
			ForwardAsChatCompletions(context.Background(), c, account, request, "", "")
		require.NoError(t, err)
		require.Equal(t, "grok-4.5", ObservedUpstreamResponseModel(c))
		require.Equal(t, "grok-4.5", result.UpstreamResponseModel)
	})

	t.Run("messages-aggregate", func(t *testing.T) {
		c, _ := t16GrokContext("/v1/messages")
		account := healthyGrokOAuthGatewayTestAccount(96601, "access-token")
		upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", sse)}
		request := []byte(`{"model":"grok-4.5","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)

		result, err := t16GrokOAuthService(upstream, account).
			ForwardAsAnthropic(context.Background(), c, account, request, "", "")
		require.NoError(t, err)
		require.Equal(t, "grok-4.5", ObservedUpstreamResponseModel(c))
		require.Equal(t, "grok-4.5", result.UpstreamResponseModel)
	})

	t.Run("chat-bridge-stream-conflict", func(t *testing.T) {
		c, _ := t16GrokContext("/v1/chat/completions")
		account := healthyGrokOAuthGatewayTestAccount(96602, "access-token")
		upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", sseConflict)}
		request := []byte(`{"model":"grok-4.5","messages":[{"role":"user","content":"hi"}],"stream":true,"prompt_cache_key":"stable-session"}`)

		result, err := t16GrokOAuthService(upstream, account).
			ForwardAsChatCompletions(context.Background(), c, account, request, "", "")
		require.NoError(t, err)
		require.Equal(t, "grok-4.7-build", ObservedUpstreamResponseModel(c))
		require.Equal(t, "grok-4.7-build", result.UpstreamResponseModel)
	})

	t.Run("messages-stream-conflict", func(t *testing.T) {
		c, _ := t16GrokContext("/v1/messages")
		account := healthyGrokOAuthGatewayTestAccount(96603, "access-token")
		upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", sseConflict)}
		request := []byte(`{"model":"grok-4.5","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)

		result, err := t16GrokOAuthService(upstream, account).
			ForwardAsAnthropic(context.Background(), c, account, request, "", "")
		require.NoError(t, err)
		require.Equal(t, "grok-4.7-build", ObservedUpstreamResponseModel(c))
		require.Equal(t, "grok-4.7-build", result.UpstreamResponseModel)
	})

	t.Run("oversized-model-is-bounded", func(t *testing.T) {
		longModel := strings.Repeat("g", 400)
		c, _ := t16GrokContext("/v1/messages")
		account := healthyGrokOAuthGatewayTestAccount(96604, "access-token")
		upstream := &httpUpstreamRecorder{resp: t16GrokHTTPResponse("text/event-stream", t16GrokResponsesSSE("", longModel))}
		request := []byte(`{"model":"grok-4.5","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)

		result, err := t16GrokOAuthService(upstream, account).
			ForwardAsAnthropic(context.Background(), c, account, request, "", "")
		require.NoError(t, err)
		require.Len(t, []rune(result.UpstreamResponseModel), upstreamResponseModelMaxLength)
	})
}
