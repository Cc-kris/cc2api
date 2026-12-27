//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// legacyProviderDefaultBaseURL 复述 provider profile 引入前 CCAI account.go:1475-1490
// 的默认端点与国产 Anthropic 官方端点基准，用于 V11-AC01 逐项核对。
func legacyProviderDefaultBaseURL(platform, mode, protocol string) string {
	coding := mode == AccountModeCoding
	switch protocol {
	case APIProtocolAnthropic:
		switch platform {
		case PlatformKimi:
			if coding {
				return "https://api.kimi.com/coding"
			}
			return "https://api.moonshot.cn/anthropic"
		case PlatformZhipu:
			return "https://open.bigmodel.cn/api/anthropic"
		case PlatformDeepSeek:
			return "https://api.deepseek.com/anthropic"
		}
	case APIProtocolChatCompletions, APIProtocolResponses:
		if platform == PlatformZhipu && protocol == APIProtocolResponses {
			// 智谱无原生 Responses 端点，profile 中缺省即不支持。
			return ""
		}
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
		}
	}
	return ""
}

func TestProviderProfile_DefaultBaseURLsMatchLegacySwitches(t *testing.T) {
	platforms := []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek}
	modes := []string{"", AccountModePayG, AccountModeCoding, " coding ", "unknown"}

	for _, platform := range platforms {
		for _, mode := range modes {
			legacyMode := mode
			if legacyMode == " coding " {
				legacyMode = AccountModeCoding
			}
			newAccount := func(protocol string) *Account {
				return &Account{
					Platform: platform,
					Type:     AccountTypeAPIKey,
					Credentials: map[string]any{
						"api_key":      "sk-test",
						"account_mode": mode,
						"api_protocol": protocol,
					},
				}
			}
			name := platform + "/" + mode

			chat := newAccount(APIProtocolChatCompletions)
			require.Equal(t, legacyProviderDefaultBaseURL(platform, legacyMode, APIProtocolChatCompletions), chat.GetOpenAIBaseURL(), name)
			require.Equal(t, legacyProviderDefaultBaseURL(platform, legacyMode, APIProtocolChatCompletions), chat.GetOpenAIBaseURLForProtocol(APIProtocolChatCompletions), name)

			anthropic := newAccount(APIProtocolAnthropic)
			require.Equal(t, legacyProviderDefaultBaseURL(platform, legacyMode, APIProtocolAnthropic), anthropic.GetAnthropicProtocolBaseURL(), name)
			require.Equal(t, legacyProviderDefaultBaseURL(platform, legacyMode, APIProtocolChatCompletions), anthropic.GetOpenAIFormatBaseURL(), name)

			adaptive := newAccount(APIProtocolAdaptive)
			require.Equal(t, legacyProviderDefaultBaseURL(platform, legacyMode, APIProtocolChatCompletions), adaptive.GetOpenAIBaseURL(), name+"/adaptive-openai")
			for _, protocol := range []string{APIProtocolChatCompletions, APIProtocolResponses, APIProtocolAnthropic, "unknown"} {
				require.Equal(t, legacyProviderDefaultBaseURL(platform, legacyMode, protocol), adaptive.GetCNProtocolBaseURL(protocol), name+"/"+protocol)
			}
		}
	}
}

func TestProviderProfile_CredentialsOverrideProfileDefaults(t *testing.T) {
	// 账号 credentials 中的 api_base_urls > base_url > provider profile 默认端点。
	account := &Account{
		Platform: PlatformKimi,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "sk-test",
			"account_mode": AccountModeCoding,
			"api_protocol": APIProtocolAdaptive,
			"base_url":     "https://relay.example.com/custom/",
			"api_base_urls": map[string]any{
				APIProtocolChatCompletions: "https://chat.relay.example.com/v1/",
				APIProtocolResponses:       "https://resp.relay.example.com/v1/",
				APIProtocolAnthropic:       "https://anth.relay.example.com/",
			},
		},
	}
	require.Equal(t, "https://chat.relay.example.com/v1", account.GetOpenAIBaseURLForProtocol(APIProtocolChatCompletions))
	require.Equal(t, "https://resp.relay.example.com/v1", account.GetOpenAIBaseURLForProtocol(APIProtocolResponses))
	require.Equal(t, "https://anth.relay.example.com", account.GetAnthropicProtocolBaseURL())
	require.Equal(t, "https://chat.relay.example.com/v1", account.GetCNProtocolBaseURL(APIProtocolChatCompletions))
	require.Equal(t, "https://resp.relay.example.com/v1", account.GetCNProtocolBaseURL(APIProtocolResponses))
	require.Equal(t, "https://anth.relay.example.com", account.GetCNProtocolBaseURL(APIProtocolAnthropic))
	// 自定义中转绝不被误判为官方 Coding Plan。
	require.Empty(t, account.GetCodingPlanProvider())

	// 删除 api_base_urls 后，base_url 仍然优先于 profile 默认端点。
	delete(account.Credentials, "api_base_urls")
	require.Equal(t, "https://relay.example.com/custom", account.GetOpenAIBaseURL())
	require.Equal(t, "https://relay.example.com/custom", account.GetAnthropicProtocolBaseURL())
	require.Equal(t, "https://relay.example.com/custom", account.GetCNProtocolBaseURL(APIProtocolChatCompletions))
	require.Empty(t, account.GetCodingPlanProvider())

	// 删除 base_url 后，回落至 profile 的 coding 默认端点且官方 Coding Plan 识别保持不变。
	delete(account.Credentials, "base_url")
	require.Equal(t, DefaultKimiCodingBaseURL, account.GetOpenAIBaseURL())
	require.Equal(t, DefaultKimiCodingAnthropicBaseURL, account.GetAnthropicProtocolBaseURL())
	require.Equal(t, PlatformKimi, account.GetCodingPlanProvider())
}

func TestProviderProfile_ProfilesMatchInitialThreePlatforms(t *testing.T) {
	// V11-R01 首批仅登记 kimi / zhipu / deepseek 三家。
	require.Len(t, providerProfiles, 3)

	for _, platform := range []string{
		PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok,
		PlatformSeedace, PlatformOllama,
		PlatformKimi, PlatformZhipu, PlatformDeepSeek,
		PlatformComposite, "", "minimax", "opencode_go", "cline", "command_code",
	} {
		want := platform == PlatformKimi || platform == PlatformZhipu || platform == PlatformDeepSeek
		require.Equal(t, want, IsMultiProtocolAPIKeyProvider(platform), platform)
		require.Equal(t, want, LookupProviderProfile(platform) != nil, platform)
	}

	for platform, profile := range providerProfiles {
		require.Equal(t, platform, profile.Platform)
		_, ok := profile.Modes[profile.DefaultMode]
		require.True(t, ok, "%s default mode %q must be registered", platform, profile.DefaultMode)
		require.Equal(t, ProviderRoutingByInbound, profile.Routing, platform)
	}
}

func TestProviderProfile_NativeResponsesMatchesLegacy(t *testing.T) {
	legacy := map[string]bool{
		PlatformDeepSeek: true,
		PlatformKimi:     true,
		PlatformZhipu:    false,
	}
	modes := []string{"", AccountModePayG, AccountModeCoding, "unknown"}
	for _, platform := range []string{PlatformOpenAI, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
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
