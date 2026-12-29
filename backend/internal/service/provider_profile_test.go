//go:build unit

package service

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// legacyFiveDefaultBaseURL 仅复述 provider profile 引入前 CCAI account.go:1475-1490
// 的 5 个既有默认端点（使用与 GetAccountMode 相同的精确相等语义，不做 TrimSpace）。
func legacyFiveDefaultBaseURL(platform, mode string) string {
	coding := mode == AccountModeCoding
	switch platform {
	case PlatformKimi:
		if coding {
			return "https://api.kimi.com/coding/v1"
		}
		return "https://api.moonshot.cn"
	case PlatformZhipu:
		if coding {
			return "https://open.bigmodel.cn/api/coding/paas/v4"
		}
		return "https://open.bigmodel.cn/api/paas"
	case PlatformDeepSeek:
		return "https://api.deepseek.com"
	default:
		return "https://api.openai.com"
	}
}

// TestProviderProfile_LegacyFiveDefaultBaseURLsZeroRegression 验证 V11-AC01 旧版五个
// 默认端点零回归，不混入新增的 Anthropic profile 默认地址，也不篡改 " coding " 的旧行为。
func TestProviderProfile_LegacyFiveDefaultBaseURLsZeroRegression(t *testing.T) {
	platforms := []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek}
	modes := []string{"", AccountModePayG, AccountModeCoding, " coding ", "unknown"}

	for _, platform := range platforms {
		for _, mode := range modes {
			want := legacyFiveDefaultBaseURL(platform, mode)
			for _, proto := range []string{"", APIProtocolAdaptive, APIProtocolChatCompletions} {
				acct := &Account{
					Platform: platform,
					Type:     AccountTypeAPIKey,
					Credentials: map[string]any{
						"api_key":      "sk-test",
						"account_mode": mode,
						"api_protocol": proto,
					},
				}
				name := platform + "/mode=" + mode + "/proto=" + proto
				require.Equal(t, want, acct.GetOpenAIBaseURL(), name)
				require.Equal(t, want, acct.GetOpenAIBaseURLForProtocol(APIProtocolChatCompletions), name)
				require.Equal(t, want, acct.GetCNProtocolBaseURL(APIProtocolChatCompletions), name)
				require.Equal(t, want, acct.defaultOpenAIBaseURL(), name)
			}
		}
	}
}

// TestProviderProfile_UntrimmedCodingModeStaysPayGAcrossAllConsumers 联合回归 P1-02：
// 带空格的 " coding " 在 GetAccountMode() / GetCodingPlanProvider() 与所有 Base URL
// Getter 上保持 100% 一致的 payg 判定，避免网关走 Coding URL 而配额/余额服务按 payg 处理。
func TestProviderProfile_UntrimmedCodingModeStaysPayGAcrossAllConsumers(t *testing.T) {
	for _, tc := range []struct {
		platform          string
		wantPayGChat      string
		wantPayGAnthropic string
	}{
		{PlatformKimi, "https://api.moonshot.cn", "https://api.moonshot.cn/anthropic"},
		{PlatformZhipu, "https://open.bigmodel.cn/api/paas", "https://open.bigmodel.cn/api/anthropic"},
		{PlatformDeepSeek, "https://api.deepseek.com", "https://api.deepseek.com/anthropic"},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			acct := &Account{
				Platform: tc.platform,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key":      "sk-test",
					"account_mode": " coding ",
					"api_protocol": APIProtocolAdaptive,
				},
			}
			require.Equal(t, AccountModePayG, acct.GetAccountMode())
			require.Empty(t, acct.GetCodingPlanProvider())
			require.Equal(t, tc.wantPayGChat, acct.GetOpenAIBaseURL())
			require.Equal(t, tc.wantPayGChat, acct.GetOpenAIBaseURLForProtocol(APIProtocolChatCompletions))
			require.Equal(t, tc.wantPayGChat, acct.GetCNProtocolBaseURL(APIProtocolChatCompletions))
			require.Equal(t, tc.wantPayGAnthropic, acct.GetAnthropicProtocolBaseURL())
			require.Equal(t, tc.wantPayGAnthropic, acct.GetCNProtocolBaseURL(APIProtocolAnthropic))
			require.Equal(t, tc.wantPayGChat, acct.GetOpenAIFormatBaseURL())
		})
	}
}

// TestProviderProfile_AnthropicDefaultBaseURLContract 独立验证 V11-R01 新增的
// Anthropic profile 默认端点契约（与旧版 5 个默认地址分开断言）。
func TestProviderProfile_AnthropicDefaultBaseURLContract(t *testing.T) {
	cases := []struct {
		platform string
		mode     string
		want     string
	}{
		{PlatformKimi, "", "https://api.moonshot.cn/anthropic"},
		{PlatformKimi, AccountModePayG, "https://api.moonshot.cn/anthropic"},
		{PlatformKimi, AccountModeCoding, "https://api.kimi.com/coding"},
		{PlatformKimi, " coding ", "https://api.moonshot.cn/anthropic"},
		{PlatformZhipu, AccountModePayG, "https://open.bigmodel.cn/api/anthropic"},
		{PlatformZhipu, AccountModeCoding, "https://open.bigmodel.cn/api/anthropic"},
		{PlatformDeepSeek, AccountModePayG, "https://api.deepseek.com/anthropic"},
		{PlatformDeepSeek, AccountModeCoding, "https://api.deepseek.com/anthropic"},
	}
	for _, tc := range cases {
		t.Run(tc.platform+"/"+tc.mode, func(t *testing.T) {
			for _, proto := range []string{APIProtocolAdaptive, APIProtocolAnthropic} {
				acct := &Account{
					Platform: tc.platform,
					Type:     AccountTypeAPIKey,
					Credentials: map[string]any{
						"api_key":      "sk-test",
						"account_mode": tc.mode,
						"api_protocol": proto,
					},
				}
				require.Equal(t, tc.want, acct.GetAnthropicProtocolBaseURL(), proto)
				require.Equal(t, tc.want, acct.GetCNProtocolBaseURL(APIProtocolAnthropic), proto)
				require.Equal(t, tc.want, acct.GetOpenAIBaseURLForProtocol(APIProtocolAnthropic), proto)
			}
		})
	}
}

// TestProviderProfile_BaseURLGetterPrecedenceConsistency 验证 P1-03：
// 全部 Base URL Getter 严格遵循 api_base_urls[目标协议] > 账号显式 base_url > profile 默认地址，
// 同一账号同一协议下不同 Getter 返回一致上游，绝不忽略显式 base_url 静默回落官方地址。
func TestProviderProfile_BaseURLGetterPrecedenceConsistency(t *testing.T) {
	// 1. 仅配置显式 base_url（无 api_base_urls）：adaptive / anthropic / responses 全部命中 base_url。
	for _, proto := range []string{APIProtocolAdaptive, APIProtocolAnthropic, APIProtocolResponses, APIProtocolChatCompletions} {
		t.Run("explicit_base_url_wins/"+proto, func(t *testing.T) {
			acct := &Account{
				Platform: PlatformKimi,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key":      "sk-test",
					"account_mode": AccountModeCoding,
					"api_protocol": proto,
					"base_url":     "https://relay.example.com/custom/",
				},
			}
			const want = "https://relay.example.com/custom"
			require.Equal(t, want, acct.GetOpenAIBaseURL())
			require.Equal(t, want, acct.GetOpenAIFormatBaseURL())
			for _, targetProto := range []string{APIProtocolChatCompletions, APIProtocolResponses, APIProtocolAnthropic} {
				require.Equal(t, want, acct.GetOpenAIBaseURLForProtocol(targetProto), targetProto)
				require.Equal(t, want, acct.GetCNProtocolBaseURL(targetProto), targetProto)
			}
			if proto == APIProtocolAdaptive || proto == APIProtocolAnthropic {
				require.Equal(t, want, acct.GetAnthropicProtocolBaseURL())
			}
			require.Empty(t, acct.GetCodingPlanProvider(), "relay base_url must not be treated as official Coding Plan")
		})
	}

	// 2. 同时配置 base_url 与部分 api_base_urls：配置了的协议走 api_base_urls[proto]，未配置的走 base_url。
	acct := &Account{
		Platform: PlatformKimi,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "sk-test",
			"account_mode": AccountModeCoding,
			"api_protocol": APIProtocolAdaptive,
			"base_url":     "https://relay.example.com/generic/",
			"api_base_urls": map[string]any{
				APIProtocolResponses: "https://resp.relay.example.com/v1/",
				APIProtocolAnthropic: "https://anth.relay.example.com/",
			},
		},
	}
	require.Equal(t, "https://relay.example.com/generic", acct.GetOpenAIBaseURLForProtocol(APIProtocolChatCompletions))
	require.Equal(t, "https://relay.example.com/generic", acct.GetCNProtocolBaseURL(APIProtocolChatCompletions))
	require.Equal(t, "https://resp.relay.example.com/v1", acct.GetOpenAIBaseURLForProtocol(APIProtocolResponses))
	require.Equal(t, "https://resp.relay.example.com/v1", acct.GetCNProtocolBaseURL(APIProtocolResponses))
	require.Equal(t, "https://anth.relay.example.com", acct.GetOpenAIBaseURLForProtocol(APIProtocolAnthropic))
	require.Equal(t, "https://anth.relay.example.com", acct.GetCNProtocolBaseURL(APIProtocolAnthropic))
	require.Equal(t, "https://anth.relay.example.com", acct.GetAnthropicProtocolBaseURL())

	// 2b. P2-R2-02：adaptive / 缺省协议同时配置了 base_url 与 api_base_urls.chat_completions 时，
	// GetOpenAIFormatBaseURL 必须优先返回 api_base_urls.chat_completions，而非被通用 base_url 遮蔽。
	for _, proto := range []string{"", APIProtocolAdaptive, APIProtocolChatCompletions, APIProtocolAnthropic} {
		conflictAcct := &Account{
			Platform: PlatformKimi,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":      "sk-test",
				"api_protocol": proto,
				"base_url":     "https://generic-fallback.example.com/",
				"api_base_urls": map[string]any{
					APIProtocolChatCompletions: "https://chat-specific.example.com/v1/",
					APIProtocolAnthropic:       "https://anth-specific.example.com/",
				},
			},
		}
		require.Equal(t, "https://chat-specific.example.com/v1", conflictAcct.GetOpenAIFormatBaseURL(), "proto=%q", proto)
		require.Equal(t, "https://chat-specific.example.com/v1", conflictAcct.GetCNProtocolBaseURL(APIProtocolChatCompletions), "proto=%q", proto)
	}

	// 3. 固定 anthropic 协议且仅配置了 base_url：GetOpenAIFormatBaseURL 不得跳过 base_url 回退官方地址。
	fixedAnth := &Account{
		Platform: PlatformDeepSeek,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "sk-test",
			"api_protocol": APIProtocolAnthropic,
			"base_url":     "https://private-relay.example.com/",
		},
	}
	require.Equal(t, "https://private-relay.example.com", fixedAnth.GetOpenAIFormatBaseURL())
	require.Equal(t, "https://private-relay.example.com", fixedAnth.GetCNProtocolBaseURL(APIProtocolChatCompletions))
	require.Equal(t, "https://private-relay.example.com", fixedAnth.GetCNProtocolBaseURL(APIProtocolResponses))
	require.Equal(t, "https://private-relay.example.com", fixedAnth.GetCNProtocolBaseURL(APIProtocolAnthropic))

	// 4. 清除所有自定义 URL 后回落 profile 默认端点，且官方 Coding Plan 识别恢复。
	delete(acct.Credentials, "api_base_urls")
	delete(acct.Credentials, "base_url")
	require.Equal(t, DefaultKimiCodingBaseURL, acct.GetOpenAIBaseURL())
	require.Equal(t, DefaultKimiCodingBaseURL, acct.GetCNProtocolBaseURL(APIProtocolResponses))
	require.Equal(t, DefaultKimiCodingAnthropicBaseURL, acct.GetCNProtocolBaseURL(APIProtocolAnthropic))
	require.Equal(t, DefaultKimiCodingAnthropicBaseURL, acct.GetAnthropicProtocolBaseURL())
	require.Equal(t, PlatformKimi, acct.GetCodingPlanProvider())
}

func TestProviderProfile_ProfilesMatchInitialThreePlatforms(t *testing.T) {
	// 已登记 kimi / zhipu / deepseek / minimax / command_code / cline / opencode_go 七家多协议供应商。
	require.Len(t, providerProfiles, 7)

	for _, platform := range []string{
		PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok,
		PlatformSeedace, PlatformOllama,
		PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax,
		PlatformCommandCode, PlatformCline, PlatformOpenCodeGo,
		PlatformComposite, "",
	} {
		want := platform == PlatformKimi || platform == PlatformZhipu || platform == PlatformDeepSeek ||
			platform == PlatformMiniMax || platform == PlatformCommandCode || platform == PlatformCline || platform == PlatformOpenCodeGo
		require.Equal(t, want, IsMultiProtocolAPIKeyProvider(platform), platform)
		require.Equal(t, want, LookupProviderProfile(platform) != nil, platform)
	}

	for platform, profile := range providerProfiles {
		require.Equal(t, platform, profile.Platform)
		_, ok := profile.Modes[profile.DefaultMode]
		require.True(t, ok, "%s default mode %q must be registered", platform, profile.DefaultMode)
		wantRouting := ProviderRoutingByInbound
		if platform == PlatformCommandCode || platform == PlatformOpenCodeGo {
			wantRouting = ProviderRoutingByModel
		}
		require.Equal(t, wantRouting, profile.Routing, platform)
	}
}

func TestProviderProfile_NativeResponsesMatchesLegacy(t *testing.T) {
	legacy := map[string]bool{
		PlatformDeepSeek: true,
		PlatformKimi:     true,
		PlatformMiniMax:  true,
		PlatformZhipu:    false,
	}
	modes := []string{"", AccountModePayG, AccountModeCoding, "unknown"}
	for _, platform := range []string{PlatformOpenAI, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax} {
		for _, mode := range modes {
			account := &Account{Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": mode}}
			require.Equal(t, legacy[platform], account.SupportsNativeCNResponses(), platform+"/"+mode)
			// 存量未配置 api_base_urls.responses 的国产账号仍不自动走原生 Responses，保持既有行为。
			require.False(t, account.UsesNativeResponsesForDomesticProvider(), platform+"/"+mode)
		}
	}
	require.False(t, (*Account)(nil).SupportsNativeCNResponses())
	require.False(t, (*Account)(nil).UsesNativeResponsesForDomesticProvider())
}

func TestProviderProfile_BaseURLKeysAreNativeProtocols(t *testing.T) {
	for platform, profile := range providerProfiles {
		for mode, endpoints := range profile.Modes {
			require.NotEmpty(t, endpoints.BaseURLs[APIProtocolChatCompletions], "%s/%s must have a chat_completions base", platform, mode)
			for protocol, baseURL := range endpoints.BaseURLs {
				require.True(t, isNativeUpstreamProtocol(protocol), "%s/%s has unknown protocol key %q", platform, mode, protocol)
				require.NotEmpty(t, baseURL, "%s/%s/%s", platform, mode, protocol)
			}
		}
	}
}

func TestProviderProfile_ResponsesPathMatchesLegacy(t *testing.T) {
	legacy := func(platform, base string) string {
		if platform == PlatformDeepSeek {
			return buildOpenAIEndpointURL(base, "/responses")
		}
		return buildOpenAIResponsesURL(base)
	}
	bases := []string{
		"https://api.deepseek.com",
		"https://relay.example.com",
		"https://relay.example.com/v1",
		"https://open.bigmodel.cn/api/paas/v4",
		"https://api.moonshot.cn",
		"https://api.moonshot.cn/v1",
	}
	for _, platform := range []string{PlatformOpenAI, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		for _, base := range bases {
			require.Equal(t, legacy(platform, base), buildOpenAIResponsesURLForPlatform(platform, base), platform+" "+base)
		}
	}
}

func TestProviderProfile_DomesticHeaderOverrideEligibilityPreserved(t *testing.T) {
	for _, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		account := &Account{Platform: platform, Type: AccountTypeAPIKey}
		require.True(t, account.IsHeaderOverrideEligible(), platform)
		require.True(t, account.RoutesProtocolByInbound(), platform)
		require.False(t, account.routesByModel(), platform)
	}
}

func TestProviderDefaultTestModelAndDefaultAvailableModels(t *testing.T) {
	t.Run("opencode_go_default_model_first_without_duplicates", func(t *testing.T) {
		for _, mode := range []string{AccountModeGo, AccountModeZen} {
			account := &Account{
				ID:          101,
				Platform:    PlatformOpenCodeGo,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-oc", "account_mode": mode},
			}
			require.Equal(t, DefaultOpenCodeGoTestModel, account.ProviderDefaultTestModel())

			models, ok := DefaultAvailableModelsForAccount(account)
			require.True(t, ok)
			require.Equal(t, DefaultOpenCodeGoTestModel, models[0])
			require.Len(t, models, len(DefaultOpenCodeGoModelIDs()))
			seen := make(map[string]struct{}, len(models))
			for _, id := range models {
				_, dup := seen[strings.ToLower(id)]
				require.False(t, dup, "duplicate model id %q", id)
				seen[strings.ToLower(id)] = struct{}{}
				require.NotContains(t, strings.ToLower(id), "claude-")
			}
		}
	})

	t.Run("cline_conditional_default_and_fallback_candidate", func(t *testing.T) {
		payg := clineTestAccount(102)
		require.Equal(t, DefaultClineTestModel, payg.ProviderDefaultTestModel())
		paygModels, ok := DefaultAvailableModelsForAccount(payg)
		require.True(t, ok)
		require.Equal(t, []string{DefaultClineTestModel, DefaultClinePassTestModel}, paygModels)

		subscribed := withClinePassSnapshot(clineTestAccount(103), nil)
		require.Equal(t, DefaultClinePassTestModel, subscribed.ProviderDefaultTestModel())
		passModels, ok := DefaultAvailableModelsForAccount(subscribed)
		require.True(t, ok)
		require.Equal(t, []string{DefaultClinePassTestModel, DefaultClineTestModel}, passModels)

		cooling := withClinePassSnapshot(clineTestAccount(104), nil)
		now := time.Now()
		setAccountModelRateLimitSnapshot(cooling, clinePassRateLimitKey, now.Add(time.Hour), clinePassLimitReason, now)
		require.Equal(t, DefaultClineTestModel, cooling.ProviderDefaultTestModel())
		coolingModels, ok := DefaultAvailableModelsForAccount(cooling)
		require.True(t, ok)
		require.Equal(t, []string{DefaultClineTestModel, DefaultClinePassTestModel}, coolingModels)
	})

	t.Run("command_code_cold_and_warm_catalog", func(t *testing.T) {
		cold := commandCodeTestAccount(105)
		require.Equal(t, DefaultCommandCodeTestModel, cold.ProviderDefaultTestModel())
		coldModels, ok := DefaultAvailableModelsForAccount(cold)
		require.True(t, ok)
		require.Equal(t, []string{DefaultCommandCodeTestModel}, coldModels)

		base := fmt.Sprintf("https://cc-models-%d.example/provider/v1", time.Now().UnixNano())
		warm := commandCodeTestAccount(106)
		warm.Credentials["api_base_urls"] = map[string]any{APIProtocolChatCompletions: base}
		key := modelProtocolCatalogKey(warm, buildOpenAIModelsURL(base))
		upstreamModelProtocols.store(key, map[string][]string{
			"gpt-5.5":                   {APIProtocolResponses},
			"claude-sonnet-4-6":         {APIProtocolAnthropic},
			DefaultCommandCodeTestModel: {APIProtocolChatCompletions},
		}, nil, time.Now())
		t.Cleanup(func() {
			upstreamModelProtocols.mu.Lock()
			delete(upstreamModelProtocols.entries, key)
			upstreamModelProtocols.mu.Unlock()
		})

		warmModels, ok := DefaultAvailableModelsForAccount(warm)
		require.True(t, ok)
		require.Equal(t, []string{DefaultCommandCodeTestModel, "claude-sonnet-4-6", "gpt-5.5"}, warmModels)
	})

	t.Run("minimax_default_test_model_and_catalog", func(t *testing.T) {
		for _, mode := range []string{AccountModePayG, AccountModeCoding} {
			account := &Account{
				ID:          107,
				Platform:    PlatformMiniMax,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "mm-key", "account_mode": mode},
			}
			require.Equal(t, DefaultMiniMaxTestModel, account.ProviderDefaultTestModel())
			models, ok := DefaultAvailableModelsForAccount(account)
			require.True(t, ok)
			require.Equal(t, DefaultMiniMaxModelIDs(), models)
			require.Equal(t, DefaultMiniMaxTestModel, models[0])
		}
	})

	t.Run("other_platforms_keep_existing_handling", func(t *testing.T) {
		models, ok := DefaultAvailableModelsForAccount(nil)
		require.False(t, ok)
		require.Nil(t, models)

		for _, platform := range []string{
			PlatformOpenAI, PlatformAnthropic, PlatformGemini,
			PlatformAntigravity, PlatformGrok, PlatformTypeSafe,
		} {
			models, ok := DefaultAvailableModelsForAccount(&Account{Platform: platform, Type: AccountTypeAPIKey})
			require.False(t, ok, platform)
			require.Nil(t, models, platform)
		}
	})
}
