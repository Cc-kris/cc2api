//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestUpstreamProtocolRoutingMatrix_ByInboundAndFallback 覆盖全部 Phase 1 具体平台
// × 协议配置 × 接入模式 × 账号类型 × Responses 探针状态 × 入站协议的路由矩阵，
// 使用独立基准函数验证 resolveUpstreamProtocol 结果无回归。
func TestUpstreamProtocolRoutingMatrix_ByInboundAndFallback(t *testing.T) {
	platforms := []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformOpenAI, PlatformGrok}
	protocols := []string{"", APIProtocolAdaptive, APIProtocolChatCompletions, APIProtocolAnthropic, APIProtocolResponses, "invalid"}
	modes := []string{"", AccountModePayG, AccountModeCoding, "invalid"}
	accountTypes := []string{AccountTypeAPIKey, AccountTypeOAuth}
	probes := []string{"", "yes", "no"}
	inbounds := []string{APIProtocolResponses, APIProtocolChatCompletions, APIProtocolAnthropic}

	expectedProtocol := func(platform, proto, accountType, probe, inbound string) string {
		isCN := platform == PlatformKimi || platform == PlatformZhipu || platform == PlatformDeepSeek
		supportsResponses := platform == PlatformKimi || platform == PlatformDeepSeek
		if isCN {
			switch proto {
			case APIProtocolAdaptive:
				if inbound == APIProtocolResponses && !supportsResponses {
					return APIProtocolChatCompletions
				}
				return inbound
			case APIProtocolAnthropic:
				return APIProtocolAnthropic
			case APIProtocolResponses:
				if supportsResponses {
					return APIProtocolResponses
				}
				return APIProtocolChatCompletions
			default:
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
							label := fmt.Sprintf("%s|proto=%s|mode=%s|type=%s|probe=%s|in=%s", platform, proto, mode, accountType, probe, inbound)
							require.Equal(t, expectedProtocol(platform, proto, accountType, probe, inbound), resolveUpstreamProtocol(acct, inbound, "", nil), label)
						}
					}
				}
			}
		}
	}
	require.Equal(t, len(platforms)*len(protocols)*len(modes)*len(accountTypes)*len(probes)*len(inbounds), totalCases)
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
				APIProtocolAnthropic:       APIProtocolResponses, // profile rule prefers responses within catalog set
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
