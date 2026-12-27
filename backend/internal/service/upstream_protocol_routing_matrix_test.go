//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestUpstreamProtocolRoutingMatrix_ByInboundAndFallback 覆盖全部 Phase 1 具体平台
// × 协议配置 × 接入模式 × 账号类型 × Responses 基址配置 × Responses 探针状态 × 入站协议
// 的路由矩阵，使用独立基准函数验证 resolveUpstreamProtocol 结果无回归。
func TestUpstreamProtocolRoutingMatrix_ByInboundAndFallback(t *testing.T) {
	platforms := []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformOpenAI, PlatformGrok}
	protocols := []string{"", APIProtocolAdaptive, APIProtocolChatCompletions, APIProtocolAnthropic, APIProtocolResponses, "invalid"}
	modes := []string{"", AccountModePayG, AccountModeCoding, "invalid"}
	accountTypes := []string{AccountTypeAPIKey, AccountTypeOAuth}
	hasRespURLOpts := []bool{false, true}
	probes := []string{"", "yes", "no"}
	inbounds := []string{APIProtocolResponses, APIProtocolChatCompletions, APIProtocolAnthropic}

	expectedProtocol := func(platform, proto, accountType string, hasRespURL bool, probe, inbound string) string {
		isCN := platform == PlatformKimi || platform == PlatformZhipu || platform == PlatformDeepSeek
		supportsResponses := (platform == PlatformKimi || platform == PlatformDeepSeek) && hasRespURL
		if isCN {
			switch proto {
			case APIProtocolAnthropic:
				return APIProtocolAnthropic
			case APIProtocolChatCompletions:
				return APIProtocolChatCompletions
			case APIProtocolResponses:
				if inbound == APIProtocolResponses && supportsResponses {
					return APIProtocolResponses
				}
				return APIProtocolChatCompletions
			default:
				if inbound == APIProtocolResponses && supportsResponses {
					return APIProtocolResponses
				}
				return APIProtocolChatCompletions
			}
		}
		if accountType == AccountTypeAPIKey && probe == "no" {
			return APIProtocolChatCompletions
		}
		return APIProtocolResponses
	}

	totalCases := 0
	for _, platform := range platforms {
		for _, proto := range protocols {
			for _, mode := range modes {
				for _, accountType := range accountTypes {
					for _, hasRespURL := range hasRespURLOpts {
						for _, probe := range probes {
							for _, inbound := range inbounds {
								totalCases++
								creds := map[string]any{"api_key": "sk-test"}
								if proto != "" {
									creds["api_protocol"] = proto
								}
								if mode != "" {
									creds["account_mode"] = mode
								}
								if hasRespURL {
									creds["api_base_urls"] = map[string]any{APIProtocolResponses: "https://native-resp.example/v1"}
								}
								extra := map[string]any{}
								switch probe {
								case "yes":
									extra[openai_compat.ExtraKeyResponsesSupported] = true
								case "no":
									extra[openai_compat.ExtraKeyResponsesSupported] = false
								}
								acct := &Account{
									ID:          801,
									Platform:    platform,
									Type:        accountType,
									Credentials: creds,
									Extra:       extra,
								}
								label := fmt.Sprintf("%s|proto=%s|mode=%s|type=%s|respURL=%t|probe=%s|in=%s", platform, proto, mode, accountType, hasRespURL, probe, inbound)
								require.Equal(t, expectedProtocol(platform, proto, accountType, hasRespURL, probe, inbound), resolveUpstreamProtocol(acct, inbound, "", nil), label)
							}
						}
					}
				}
			}
		}
	}
	require.Equal(t, len(platforms)*len(protocols)*len(modes)*len(accountTypes)*len(hasRespURLOpts)*len(probes)*len(inbounds), totalCases)
}

// TestUpstreamProtocolRoutingMatrix_ModelRoutedPrecedence 验证 V11-AC02：
// 按模型分流的完整优先级矩阵（显式 api_protocol > 账号 credentials.protocol_rules
// > 上游模型目录 catalog > profile 默认规则 > chat_completions）。
func TestUpstreamProtocolRoutingMatrix_ModelRoutedPrecedence(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	inbounds := []string{APIProtocolResponses, APIProtocolChatCompletions, APIProtocolAnthropic}

	type matrixCase struct {
		name        string
		apiProtocol string
		rules       []any
		catalog     []string
		model       string
		wantByIn    map[string]string
	}

	cases := []matrixCase{
		{
			name:  "profile default single-protocol rule ignores inbound",
			model: "claude-sonnet-4-6",
			wantByIn: map[string]string{
				APIProtocolResponses:       APIProtocolAnthropic,
				APIProtocolChatCompletions: APIProtocolAnthropic,
				APIProtocolAnthropic:       APIProtocolAnthropic,
			},
		},
		{
			name:  "profile default multi-protocol rule passes through matching inbound",
			model: "gpt-5.5",
			wantByIn: map[string]string{
				APIProtocolResponses:       APIProtocolResponses,
				APIProtocolChatCompletions: APIProtocolChatCompletions,
				APIProtocolAnthropic:       APIProtocolResponses,
			},
		},
		{
			name: "account rule overrides conflicting profile default and catalog",
			rules: []any{
				map[string]any{"pattern": "claude-*", "protocol": APIProtocolChatCompletions},
				map[string]any{"pattern": "gpt-*", "protocol": APIProtocolAnthropic, "protocols": []any{APIProtocolAnthropic, APIProtocolChatCompletions}},
			},
			catalog: []string{APIProtocolResponses, APIProtocolAnthropic},
			model:   "gpt-5.5",
			wantByIn: map[string]string{
				APIProtocolResponses:       APIProtocolAnthropic,
				APIProtocolChatCompletions: APIProtocolChatCompletions,
				APIProtocolAnthropic:       APIProtocolAnthropic,
			},
		},
		{
			name: "account rule overrides conflicting claude default",
			rules: []any{
				map[string]any{"pattern": "claude-*", "protocol": APIProtocolChatCompletions},
			},
			catalog: []string{APIProtocolAnthropic},
			model:   "claude-sonnet-4-6",
			wantByIn: map[string]string{
				APIProtocolResponses:       APIProtocolChatCompletions,
				APIProtocolChatCompletions: APIProtocolChatCompletions,
				APIProtocolAnthropic:       APIProtocolChatCompletions,
			},
		},
		{
			name: "configured rules miss skips profile defaults and falls back to cc without catalog",
			rules: []any{
				map[string]any{"pattern": "glm-*", "protocol": APIProtocolAnthropic},
			},
			model: "claude-sonnet-4-6",
			wantByIn: map[string]string{
				APIProtocolResponses:       APIProtocolChatCompletions,
				APIProtocolChatCompletions: APIProtocolChatCompletions,
				APIProtocolAnthropic:       APIProtocolChatCompletions,
			},
		},
		{
			name: "configured rules miss still consults catalog when present",
			rules: []any{
				map[string]any{"pattern": "glm-*", "protocol": APIProtocolAnthropic},
			},
			catalog: []string{APIProtocolChatCompletions, APIProtocolResponses},
			model:   "gpt-5.5",
			wantByIn: map[string]string{
				APIProtocolResponses:       APIProtocolResponses,
				APIProtocolChatCompletions: APIProtocolChatCompletions,
				APIProtocolAnthropic:       APIProtocolResponses,
			},
		},
		{
			name:        "pinned api_protocol overrides both account rules and catalog",
			apiProtocol: APIProtocolChatCompletions,
			rules: []any{
				map[string]any{"pattern": "*", "protocol": APIProtocolAnthropic},
			},
			catalog: []string{APIProtocolResponses},
			model:   "gpt-5.5",
			wantByIn: map[string]string{
				APIProtocolResponses:       APIProtocolChatCompletions,
				APIProtocolChatCompletions: APIProtocolChatCompletions,
				APIProtocolAnthropic:       APIProtocolChatCompletions,
			},
		},
		{
			name:    "catalog filters out unknown endpoints and preserves valid order",
			catalog: []string{"systemone", APIProtocolResponses, APIProtocolResponses},
			model:   "unknown-vendor/model",
			wantByIn: map[string]string{
				APIProtocolResponses:       APIProtocolResponses,
				APIProtocolChatCompletions: APIProtocolResponses,
				APIProtocolAnthropic:       APIProtocolResponses,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			creds := map[string]any{"api_key": "sk-test"}
			if tc.apiProtocol != "" {
				creds["api_protocol"] = tc.apiProtocol
			}
			if tc.rules != nil {
				creds["protocol_rules"] = tc.rules
			}
			account := &Account{
				ID:          901,
				Platform:    testCatalogAggregatorPlatform,
				Type:        AccountTypeAPIKey,
				Credentials: creds,
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesSupported: false},
			}
			for _, inbound := range inbounds {
				require.Equal(t, tc.wantByIn[inbound], resolveUpstreamProtocol(account, inbound, tc.model, tc.catalog), "inbound=%s", inbound)
			}
		})
	}
}

// TestUpstreamProtocolRoutingMatrix_RealGatewayConflictingProtocolRules 验证 P1-01 & V11-AC02：
// 真实生产三入口（Forward / ForwardAsChatCompletions / ForwardAsAnthropic）在账号配置了
// 与默认策略冲突的 credentials.protocol_rules 时，实际发出的上游协议、目标 URL、请求体形状
// 与认证/覆写请求头全部按规则生效。
func TestUpstreamProtocolRoutingMatrix_RealGatewayConflictingProtocolRules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registerTestCatalogAggregatorProfile(t)

	newNativeAnthropicResp := func(model string) *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"req-anth"}},
			Body:       io.NopCloser(bytes.NewBufferString(fmt.Sprintf(`{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":3}}`, model))),
		}
	}
	newChatResp := func(model string) *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"req-chat"}},
			Body:       io.NopCloser(bytes.NewBufferString(fmt.Sprintf(`{"id":"chatcmpl_1","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`, model))),
		}
	}
	newResponsesSSEResp := func(model string) *http.Response {
		sse := fmt.Sprintf(
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":%q,\"output\":[]}}\n\n"+
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"ok\"}\n\n"+
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":%q,\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":3}}}\n\n",
			model, model,
		)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"req-resp-sse"}},
			Body:       io.NopCloser(bytes.NewBufferString(sse)),
		}
	}
	newGinCtx := func(path string, body []byte) (*gin.Context, *httptest.ResponseRecorder) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		return c, rec
	}

	// Kimi 账号：配置全套 api_base_urls、header_overrides 与冲突的 protocol_rules。
	ruledKimi := func() *Account {
		return &Account{
			ID:          920,
			Platform:    PlatformKimi,
			Type:        AccountTypeAPIKey,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":                 "sk-kimi-rule",
				"api_protocol":            APIProtocolAdaptive,
				"header_override_enabled": true,
				"header_overrides": map[string]any{
					"X-Rule-Tenant": "tenant-alpha",
					"Authorization": "blocked",
					"x-api-key":     "blocked",
				},
				"api_base_urls": map[string]any{
					APIProtocolChatCompletions: "https://chat.rule.example/v1",
					APIProtocolResponses:       "https://resp.rule.example/v1",
					APIProtocolAnthropic:       "https://anth.rule.example",
				},
				"protocol_rules": []any{
					map[string]any{"pattern": "kimi-anth-*", "protocol": APIProtocolAnthropic},
					map[string]any{"pattern": "kimi-resp-*", "protocol": APIProtocolResponses},
					map[string]any{"pattern": "kimi-chat-*", "protocol": APIProtocolChatCompletions},
				},
			},
		}
	}

	t.Run("messages_ingress_rule_routes_to_native_anthropic", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: newNativeAnthropicResp("kimi-anth-1")}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		body := []byte(`{"model":"kimi-anth-1","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		c, rec := newGinCtx("/v1/messages", body)

		res, err := svc.ForwardAsAnthropic(context.Background(), c, ruledKimi(), body, "", "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, "https://anth.rule.example/v1/messages", upstream.lastReq.URL.String())
		require.Equal(t, "sk-kimi-rule", upstream.lastReq.Header.Get("x-api-key"))
		require.Equal(t, "tenant-alpha", getHeaderRaw(upstream.lastReq.Header, "x-rule-tenant"))
		require.Equal(t, "kimi-anth-1", gjson.GetBytes(upstream.lastBody, "model").String())
		require.True(t, gjson.GetBytes(upstream.lastBody, "messages").IsArray())
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "message", gjson.Get(rec.Body.String(), "type").String())
		require.Equal(t, OpenAIUsage{InputTokens: 5, OutputTokens: 3}, res.Usage)
	})

	t.Run("responses_ingress_rule_overrides_native_responses_to_chat", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: newChatResp("kimi-chat-1")}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		body := []byte(`{"model":"kimi-chat-1","input":"hi","stream":false}`)
		c, rec := newGinCtx("/v1/responses", body)

		res, err := svc.Forward(context.Background(), c, ruledKimi(), body)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, "https://chat.rule.example/v1/chat/completions", upstream.lastReq.URL.String())
		require.Equal(t, "Bearer sk-kimi-rule", upstream.lastReq.Header.Get("Authorization"))
		require.Equal(t, "tenant-alpha", getHeaderRaw(upstream.lastReq.Header, "x-rule-tenant"))
		require.True(t, gjson.GetBytes(upstream.lastBody, "messages").IsArray())
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "response", gjson.Get(rec.Body.String(), "object").String())
		require.Equal(t, OpenAIUsage{InputTokens: 5, OutputTokens: 3}, res.Usage)
	})

	t.Run("responses_ingress_rule_routes_to_native_anthropic", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: newNativeAnthropicResp("kimi-anth-2")}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		body := []byte(`{"model":"kimi-anth-2","input":"hi","stream":false}`)
		c, rec := newGinCtx("/v1/responses", body)

		res, err := svc.Forward(context.Background(), c, ruledKimi(), body)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, "https://anth.rule.example/v1/messages", upstream.lastReq.URL.String())
		require.Equal(t, "sk-kimi-rule", upstream.lastReq.Header.Get("x-api-key"))
		require.Equal(t, "tenant-alpha", getHeaderRaw(upstream.lastReq.Header, "x-rule-tenant"))
		require.True(t, gjson.GetBytes(upstream.lastBody, "messages").IsArray())
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "response", gjson.Get(rec.Body.String(), "object").String())
		require.Equal(t, OpenAIUsage{InputTokens: 5, OutputTokens: 3}, res.Usage)
	})

	t.Run("chat_ingress_rule_routes_to_native_anthropic", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: newNativeAnthropicResp("kimi-anth-3")}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		body := []byte(`{"model":"kimi-anth-3","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		c, rec := newGinCtx("/v1/chat/completions", body)

		res, err := svc.ForwardAsChatCompletions(context.Background(), c, ruledKimi(), body, "", "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, "https://anth.rule.example/v1/messages", upstream.lastReq.URL.String())
		require.Equal(t, "sk-kimi-rule", upstream.lastReq.Header.Get("x-api-key"))
		require.Equal(t, "tenant-alpha", getHeaderRaw(upstream.lastReq.Header, "x-rule-tenant"))
		require.True(t, gjson.GetBytes(upstream.lastBody, "messages").IsArray())
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "chat.completion", gjson.Get(rec.Body.String(), "object").String())
		require.Equal(t, "ok", gjson.Get(rec.Body.String(), "choices.0.message.content").String())
		require.Equal(t, OpenAIUsage{InputTokens: 5, OutputTokens: 3}, res.Usage)
	})

	t.Run("chat_ingress_rule_routes_to_native_responses", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: newResponsesSSEResp("kimi-resp-1")}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		body := []byte(`{"model":"kimi-resp-1","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		c, rec := newGinCtx("/v1/chat/completions", body)

		res, err := svc.ForwardAsChatCompletions(context.Background(), c, ruledKimi(), body, "", "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.NotNil(t, upstream.lastReq)
		require.Equal(t, "https://resp.rule.example/v1/responses", upstream.lastReq.URL.String())
		require.Equal(t, "Bearer sk-kimi-rule", upstream.lastReq.Header.Get("Authorization"))
		require.Equal(t, "tenant-alpha", getHeaderRaw(upstream.lastReq.Header, "x-rule-tenant"))
		require.True(t, gjson.GetBytes(upstream.lastBody, "input").Exists())
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "chat.completion", gjson.Get(rec.Body.String(), "object").String())
		require.Equal(t, "ok", gjson.Get(rec.Body.String(), "choices.0.message.content").String())
		require.Equal(t, OpenAIUsage{InputTokens: 5, OutputTokens: 3}, res.Usage)
	})

	t.Run("chat_ingress_responses_shaped_body_converts_when_routed_to_chat", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: newChatResp("kimi-chat-2")}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		body := []byte(`{"model":"kimi-chat-2","input":"cursor-hello","stream":false}`)
		c, rec := newGinCtx("/v1/chat/completions", body)

		res, err := svc.ForwardAsChatCompletions(context.Background(), c, ruledKimi(), body, "", "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, "https://chat.rule.example/v1/chat/completions", upstream.lastReq.URL.String())
		require.True(t, gjson.GetBytes(upstream.lastBody, "messages").IsArray())
		require.Equal(t, "cursor-hello", gjson.GetBytes(upstream.lastBody, "messages.0.content").String())
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "ok", gjson.Get(rec.Body.String(), "choices.0.message.content").String())
		require.Equal(t, OpenAIUsage{InputTokens: 5, OutputTokens: 3}, res.Usage)
	})

	t.Run("aggregator_conflicting_account_rule_beats_profile_default_in_messages_gateway", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: newChatResp("claude-sonnet-4-6")}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		agg := testCatalogAggregatorAccount(921)
		agg.Credentials["api_base_urls"] = map[string]any{
			APIProtocolChatCompletions: "https://agg-chat.example/v1",
			APIProtocolAnthropic:       "https://agg-anth.example",
		}
		// 冲突规则：profile 默认 claude-* -> anthropic，但账号显式覆写为 chat_completions。
		agg.Credentials["protocol_rules"] = []any{
			map[string]any{"pattern": "claude-*", "protocol": APIProtocolChatCompletions},
		}
		// 预先让目录退避，避免网络调用。
		modelsURL := buildOpenAIModelsURL("https://agg-chat.example/v1")
		key := modelProtocolCatalogKey(agg, modelsURL)
		upstreamModelProtocols.store(key, nil, errors.New("offline"), time.Now())
		t.Cleanup(func() {
			upstreamModelProtocols.mu.Lock()
			delete(upstreamModelProtocols.entries, key)
			upstreamModelProtocols.mu.Unlock()
		})

		body := []byte(`{"model":"claude-sonnet-4-6","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		c, rec := newGinCtx("/v1/messages", body)
		res, err := svc.ForwardAsAnthropic(context.Background(), c, agg, body, "", "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, "https://agg-chat.example/v1/chat/completions", upstream.lastReq.URL.String())
		require.Equal(t, "Bearer user_test_key", upstream.lastReq.Header.Get("Authorization"))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "message", gjson.Get(rec.Body.String(), "type").String())
		require.Equal(t, OpenAIUsage{InputTokens: 5, OutputTokens: 3}, res.Usage)
	})
}

// TestUpstreamProtocolRoutingMatrix_DomesticGatewayPreservesOverrides 验证国产三家在真实
// 网关入口下：账号 base_url / api_base_urls 与自研请求头覆写始终优先于 profile 默认规则。
func TestUpstreamProtocolRoutingMatrix_DomesticGatewayPreservesOverrides(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		platform string
		mode     string
		wantHost string
		wantPath string
	}{
		{PlatformKimi, AccountModePayG, "api.moonshot.cn", "/v1/chat/completions"},
		{PlatformKimi, AccountModeCoding, "api.kimi.com", "/coding/v1/chat/completions"},
		{PlatformZhipu, AccountModePayG, "open.bigmodel.cn", "/api/paas/v1/chat/completions"},
		{PlatformZhipu, AccountModeCoding, "open.bigmodel.cn", "/api/coding/paas/v4/chat/completions"},
		{PlatformDeepSeek, AccountModePayG, "api.deepseek.com", "/v1/chat/completions"},
	} {
		t.Run(tc.platform+"/"+tc.mode+"/default", func(t *testing.T) {
			upstream := &httpUpstreamRecorder{err: errors.New("stop after capture")}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			acct := &Account{
				ID:       910,
				Platform: tc.platform,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key":                 "sk-cn-test",
					"account_mode":            tc.mode,
					"header_override_enabled": true,
					"header_overrides": map[string]any{
						"X-Vendor-Override": "kept",
						"Authorization":     "blocked",
					},
				},
			}
			body := []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}],"stream":false}`)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
			_, _ = svc.ForwardAsChatCompletions(context.Background(), c, acct, body, "", "")
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, tc.wantHost, upstream.lastReq.URL.Hostname())
			require.Equal(t, tc.wantPath, upstream.lastReq.URL.Path)
			require.Equal(t, "Bearer sk-cn-test", upstream.lastReq.Header.Get("Authorization"))
			require.Equal(t, "kept", getHeaderRaw(upstream.lastReq.Header, "x-vendor-override"))
		})

		t.Run(tc.platform+"/"+tc.mode+"/api_base_urls_override", func(t *testing.T) {
			upstream := &httpUpstreamRecorder{err: errors.New("stop after capture")}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			acct := &Account{
				ID:       911,
				Platform: tc.platform,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key":      "sk-cn-test",
					"account_mode": tc.mode,
					"base_url":     "https://generic-base.example/v1",
					"api_base_urls": map[string]any{
						APIProtocolChatCompletions: "https://override-chat.example/v1",
					},
				},
			}
			body := []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}],"stream":false}`)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
			_, _ = svc.ForwardAsChatCompletions(context.Background(), c, acct, body, "", "")
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "https://override-chat.example/v1/chat/completions", upstream.lastReq.URL.String())
		})
	}
}
