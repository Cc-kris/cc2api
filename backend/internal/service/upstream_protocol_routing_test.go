//go:build unit

package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func routingTestAccount(platform, accountType string, credentials, extra map[string]any) *Account {
	if credentials == nil {
		credentials = map[string]any{}
	}
	credentials["api_key"] = "sk-test"
	return &Account{Platform: platform, Type: accountType, Credentials: credentials, Extra: extra}
}

func TestResolveUpstreamProtocol(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	const (
		cc        = APIProtocolChatCompletions
		responses = APIProtocolResponses
		anthropic = APIProtocolAnthropic
	)
	adaptive := func(platform string) *Account {
		return routingTestAccount(platform, AccountTypeAPIKey, map[string]any{"api_protocol": APIProtocolAdaptive}, nil)
	}
	pinned := func(platform, protocol string) *Account {
		return routingTestAccount(platform, AccountTypeAPIKey, map[string]any{"api_protocol": protocol}, nil)
	}
	aggregator := func(credentials map[string]any) *Account {
		return routingTestAccount(testCatalogAggregatorPlatform, AccountTypeAPIKey, credentials, nil)
	}
	openAIWithProbe := func(accountType string, supported any) *Account {
		extra := map[string]any{}
		if supported != nil {
			extra[openai_compat.ExtraKeyResponsesSupported] = supported
		}
		return routingTestAccount(PlatformOpenAI, accountType, nil, extra)
	}

	cases := []struct {
		name    string
		account *Account
		inbound string
		model   string
		want    string
	}{
		// 按入站协议分流（国产单一厂商 adaptive）
		{"kimi adaptive anthropic inbound", adaptive(PlatformKimi), anthropic, "", anthropic},
		{"kimi adaptive cc inbound", adaptive(PlatformKimi), cc, "", cc},
		{"kimi adaptive responses inbound", adaptive(PlatformKimi), responses, "", responses},
		{"deepseek adaptive responses inbound", adaptive(PlatformDeepSeek), responses, "", responses},
		{"deepseek adaptive anthropic inbound", adaptive(PlatformDeepSeek), anthropic, "", anthropic},
		{"zhipu adaptive responses inbound falls back to cc", adaptive(PlatformZhipu), responses, "", cc},
		{"zhipu adaptive anthropic inbound", adaptive(PlatformZhipu), anthropic, "", anthropic},

		// 未显式配置 api_protocol 的国产账号默认保持 chat_completions
		{"kimi default unset stays cc", routingTestAccount(PlatformKimi, AccountTypeAPIKey, nil, nil), responses, "", cc},
		{"deepseek default unset stays cc", routingTestAccount(PlatformDeepSeek, AccountTypeAPIKey, nil, nil), anthropic, "", cc},

		// 显式固定协议，与入站无关
		{"kimi pinned anthropic", pinned(PlatformKimi, anthropic), cc, "", anthropic},
		{"kimi pinned cc", pinned(PlatformKimi, cc), responses, "", cc},
		{"kimi pinned responses", pinned(PlatformKimi, responses), anthropic, "", responses},
		{"deepseek pinned responses", pinned(PlatformDeepSeek, responses), cc, "", responses},
		{"zhipu pinned responses is unsupported and stays cc", pinned(PlatformZhipu, responses), responses, "", cc},

		// 按模型分流（多模型聚合平台）：规则与入站协议集合
		{"aggregator default claude rule", aggregator(nil), cc, "claude-sonnet-4-6", anthropic},
		{"aggregator default gpt preferred responses", aggregator(nil), anthropic, "gpt-5.5", responses},
		{"aggregator default gpt passthrough chat", aggregator(nil), cc, "gpt-5.5", cc},
		{"aggregator default unmatched falls back to cc", aggregator(nil), responses, "glm-5.3", cc},
		// V11-AC02：账号 credentials.protocol_rules 覆盖冲突的 profile 默认规则
		{"aggregator account rules override profile defaults", aggregator(map[string]any{
			"protocol_rules": []any{
				map[string]any{"pattern": "claude-*", "protocol": cc},
				map[string]any{"pattern": "glm-*", "protocol": anthropic},
			},
		}), anthropic, "claude-sonnet-4-6", cc},
		{"aggregator account rules custom match", aggregator(map[string]any{
			"protocol_rules": []any{map[string]any{"pattern": "glm-*", "protocol": anthropic}},
		}), cc, "glm-5.3", anthropic},
		{"aggregator account rules miss does not fall back to profile rules", aggregator(map[string]any{
			"protocol_rules": []any{map[string]any{"pattern": "glm-*", "protocol": anthropic}},
		}), cc, "claude-sonnet-4-6", cc},
		{"aggregator pinned protocol beats rules", aggregator(map[string]any{
			"api_protocol":   cc,
			"protocol_rules": []any{map[string]any{"pattern": "claude-*", "protocol": anthropic}},
		}), anthropic, "claude-sonnet-4-6", cc},
		{"aggregator ignores responses probe", func() *Account {
			account := aggregator(nil)
			account.Extra = map[string]any{openai_compat.ExtraKeyResponsesSupported: false}
			return account
		}(), anthropic, "gpt-5.5", responses},

		// 无 profile 的账号按探针决定 Responses / CC
		{"openai apikey unknown probe", openAIWithProbe(AccountTypeAPIKey, nil), cc, "", responses},
		{"openai apikey probe unsupported", openAIWithProbe(AccountTypeAPIKey, false), anthropic, "", cc},
		{"openai oauth ignores probe", openAIWithProbe(AccountTypeOAuth, false), cc, "", responses},
		{"nil account falls back to responses", nil, cc, "", responses},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, resolveUpstreamProtocol(tc.account, tc.inbound, tc.model, nil), tc.name)
	}
}

func TestRoutesByModelOnlyForAggregators(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	for platform, profile := range providerProfiles {
		account := &Account{Platform: platform}
		want := platform == testCatalogAggregatorPlatform
		require.Equal(t, want, account.routesByModel(), platform)
		require.Equal(t, want, profile.Routing == ProviderRoutingByModel, platform)
		require.Equal(t, !want, account.RoutesProtocolByInbound(), platform)
	}
	require.False(t, (&Account{Platform: PlatformOpenAI}).routesByModel())
	require.False(t, (&Account{Platform: PlatformOpenAI}).RoutesProtocolByInbound())
	require.False(t, (*Account)(nil).routesByModel())
	require.False(t, (*Account)(nil).RoutesProtocolByInbound())
}

func TestUpstreamRoutingModelOnlyForModelRoutedAccounts(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	body := []byte(`{"model":"gpt-5.5","input":"hi"}`)
	aggregator := routingTestAccount(testCatalogAggregatorPlatform, AccountTypeAPIKey, map[string]any{
		"model_mapping": map[string]any{"gpt-5.5": "glm-5.3"},
	}, nil)
	require.Equal(t, "glm-5.3", upstreamRoutingModel(aggregator, body, ""))
	require.Equal(t, APIProtocolResponses, aggregator.resolveModelRoutedProtocol("gpt-5.5"))
	require.Equal(t, APIProtocolAnthropic, aggregator.resolveModelRoutedProtocol("claude-sonnet-4-6"))
	require.Empty(t, upstreamRoutingModel(routingTestAccount(PlatformKimi, AccountTypeAPIKey, nil, nil), body, ""))
}

func TestConvertResponsesShapedChatBody(t *testing.T) {
	svc := &OpenAIGatewayService{}
	out, err := svc.convertResponsesShapedChatBody([]byte(`{"model":"gpt-5","input":"hello","stream":false}`))
	require.NoError(t, err)
	require.Equal(t, "gpt-5", gjson.GetBytes(out, "model").String())
	require.True(t, gjson.GetBytes(out, "messages").IsArray())
	require.Equal(t, "hello", gjson.GetBytes(out, "messages.0.content").String())

	_, err = svc.convertResponsesShapedChatBody([]byte(`{invalid-json`))
	require.Error(t, err)
}
