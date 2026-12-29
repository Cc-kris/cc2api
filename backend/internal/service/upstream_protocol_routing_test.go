//go:build unit

package service

import (
	"bytes"
	"log/slog"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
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
	adaptive := func(platform string, extraCreds map[string]any) *Account {
		creds := map[string]any{"api_protocol": APIProtocolAdaptive}
		for k, v := range extraCreds {
			creds[k] = v
		}
		return routingTestAccount(platform, AccountTypeAPIKey, creds, nil)
	}
	pinned := func(platform, protocol string, extraCreds map[string]any) *Account {
		creds := map[string]any{"api_protocol": protocol}
		for k, v := range extraCreds {
			creds[k] = v
		}
		return routingTestAccount(platform, AccountTypeAPIKey, creds, nil)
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
	withResponsesURL := map[string]any{"api_base_urls": map[string]any{responses: "https://native-resp.example/v1"}}

	cases := []struct {
		name    string
		account *Account
		inbound string
		model   string
		want    string
	}{
		// 国产单一厂商未配置自定义规则与 responses 基址：保持 CCAI 受控 Chat Completions 兼容行为
		{"kimi adaptive without responses url stays cc on responses", adaptive(PlatformKimi, nil), responses, "", cc},
		{"kimi adaptive without rules stays cc on messages", adaptive(PlatformKimi, nil), anthropic, "", cc},
		{"kimi adaptive cc inbound", adaptive(PlatformKimi, nil), cc, "", cc},
		{"zhipu adaptive responses inbound stays cc even with responses url", adaptive(PlatformZhipu, withResponsesURL), responses, "", cc},

		// 国产单一厂商配置了原生 responses 基址：Responses 入站走原生 Responses
		{"kimi adaptive with responses url routes responses natively", adaptive(PlatformKimi, withResponsesURL), responses, "", responses},
		{"deepseek adaptive with responses url routes responses natively", adaptive(PlatformDeepSeek, withResponsesURL), responses, "", responses},
		{"deepseek adaptive with responses url keeps chat on chat inbound", adaptive(PlatformDeepSeek, withResponsesURL), cc, "", cc},

		// 国产单一厂商显式配置 protocol_rules（覆盖默认行为）
		{"kimi account protocol_rules routes matching model to anthropic", adaptive(PlatformKimi, map[string]any{
			"protocol_rules": []any{map[string]any{"pattern": "kimi-k2*", "protocol": anthropic}},
		}), cc, "kimi-k2", anthropic},
		{"kimi account protocol_rules overrides native responses to cc", adaptive(PlatformKimi, map[string]any{
			"api_base_urls":  map[string]any{responses: "https://native-resp.example/v1"},
			"protocol_rules": []any{map[string]any{"pattern": "kimi-k2*", "protocol": cc}},
		}), responses, "kimi-k2", cc},

		// 显式固定协议，国产账号固定 responses 时仅在 Responses 入站走原生，其余入口维持受控 Chat 桥接（AC152）
		{"kimi pinned anthropic", pinned(PlatformKimi, anthropic, nil), cc, "", anthropic},
		{"kimi pinned cc", pinned(PlatformKimi, cc, withResponsesURL), responses, "", cc},
		{"kimi pinned responses on responses inbound with url", pinned(PlatformKimi, responses, withResponsesURL), responses, "", responses},
		{"kimi pinned responses on messages inbound stays cc bridge", pinned(PlatformKimi, responses, withResponsesURL), anthropic, "", cc},
		{"kimi pinned responses without responses url falls back to cc", pinned(PlatformKimi, responses, nil), responses, "", cc},
		{"deepseek pinned responses on responses inbound with url", pinned(PlatformDeepSeek, responses, withResponsesURL), responses, "", responses},
		{"deepseek pinned responses on chat inbound stays cc bridge", pinned(PlatformDeepSeek, responses, withResponsesURL), cc, "", cc},
		{"zhipu pinned responses is unsupported and stays cc", pinned(PlatformZhipu, responses, withResponsesURL), responses, "", cc},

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
		want := platform == testCatalogAggregatorPlatform || platform == PlatformCommandCode || platform == PlatformOpenCodeGo
		require.Equal(t, want, account.routesByModel(), platform)
		require.Equal(t, want, profile.Routing == ProviderRoutingByModel, platform)
		require.Equal(t, !want, account.RoutesProtocolByInbound(), platform)
	}
	require.False(t, (&Account{Platform: PlatformOpenAI}).routesByModel())
	require.False(t, (&Account{Platform: PlatformOpenAI}).RoutesProtocolByInbound())
	require.False(t, (*Account)(nil).routesByModel())
	require.False(t, (*Account)(nil).RoutesProtocolByInbound())
}

func TestUpstreamRoutingModelExtractsForModelRoutedAndCustomRuleAccounts(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	body := []byte(`{"model":"gpt-5.5","input":"hi"}`)
	aggregator := routingTestAccount(testCatalogAggregatorPlatform, AccountTypeAPIKey, map[string]any{
		"model_mapping": map[string]any{"gpt-5.5": "glm-5.3"},
	}, nil)
	require.Equal(t, "glm-5.3", upstreamRoutingModel(aggregator, body, ""))
	require.Equal(t, APIProtocolResponses, aggregator.resolveModelRoutedProtocol("gpt-5.5"))
	require.Equal(t, APIProtocolAnthropic, aggregator.resolveModelRoutedProtocol("claude-sonnet-4-6"))

	// 未配置 protocol_rules 的国产账号返回空串；配置了 protocol_rules 的国产账号按映射模型参与匹配。
	plainKimi := routingTestAccount(PlatformKimi, AccountTypeAPIKey, nil, nil)
	require.Empty(t, upstreamRoutingModel(plainKimi, body, ""))

	ruledKimi := routingTestAccount(PlatformKimi, AccountTypeAPIKey, map[string]any{
		"model_mapping":  map[string]any{"gpt-5.5": "kimi-k2"},
		"protocol_rules": []any{map[string]any{"pattern": "kimi-*", "protocol": APIProtocolAnthropic}},
	}, nil)
	require.Equal(t, "kimi-k2", upstreamRoutingModel(ruledKimi, body, ""))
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

// P1-04：验证 adminServiceImpl 的 CreateAccount / UpdateAccount / BulkUpdateAccounts
// 均接入 NormalizeProtocolRulesCredentials：非法输入返回 400 INVALID_PROTOCOL_RULES，
// 合法输入原地规范化并落库。
func TestProtocolRulesAdminServiceWrites(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rules any
		valid bool
	}{
		{
			name: "valid_normalized",
			rules: []any{
				map[string]any{"pattern": " GPT-* ", "protocol": APIProtocolResponses, "protocols": []any{APIProtocolChatCompletions, APIProtocolResponses, APIProtocolChatCompletions}},
				map[string]any{"pattern": "kimi-*", "protocol": APIProtocolAnthropic},
			},
			valid: true,
		},
		{
			name:  "invalid_non_array",
			rules: "not-an-array",
		},
		{
			name: "invalid_protocol_value",
			rules: []any{
				map[string]any{"pattern": "kimi-*", "protocol": "adaptive"},
			},
		},
		{
			name: "invalid_wildcard_position",
			rules: []any{
				map[string]any{"pattern": "*kimi", "protocol": APIProtocolAnthropic},
			},
		},
		{
			name: "invalid_protocols_element",
			rules: []any{
				map[string]any{"pattern": "gpt-*", "protocols": []any{APIProtocolResponses, "bogus"}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creds := func() map[string]any {
				return map[string]any{
					"api_key":                  "sk-test",
					protocolRulesCredentialKey: tc.rules,
				}
			}
			repo := &updateAccountOveragesRepoStub{
				account: &Account{
					ID:          1,
					Platform:    PlatformKimi,
					Type:        AccountTypeAPIKey,
					Credentials: map[string]any{"api_key": "sk-existing"},
				},
			}
			svc := &adminServiceImpl{accountRepo: repo}
			_, createErr := svc.CreateAccount(t.Context(), &CreateAccountInput{
				Name:                 "kimi-test",
				Platform:             PlatformKimi,
				Type:                 AccountTypeAPIKey,
				SkipDefaultGroupBind: true,
				Credentials:          creds(),
			})
			_, updateErr := svc.UpdateAccount(t.Context(), 1, &UpdateAccountInput{Credentials: creds()})

			bulkRepo := &accountRepoStubForBulkUpdate{}
			bulkSvc := &adminServiceImpl{accountRepo: bulkRepo}
			_, bulkErr := bulkSvc.BulkUpdateAccounts(t.Context(), &BulkUpdateAccountsInput{
				AccountIDs:  []int64{1, 2},
				Credentials: creds(),
			})

			if !tc.valid {
				for _, err := range []error{createErr, updateErr, bulkErr} {
					require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
					require.Equal(t, "INVALID_PROTOCOL_RULES", infraerrors.Reason(err))
				}
				require.Nil(t, repo.created, "invalid protocol_rules must not create account")
				require.Zero(t, repo.updateCalls, "invalid protocol_rules must not update account")
				require.Empty(t, bulkRepo.bulkUpdateIDs, "invalid protocol_rules must not bulk-update accounts")
				return
			}

			require.NoError(t, createErr)
			require.NoError(t, updateErr)
			require.NoError(t, bulkErr)
			wantNormalized := []any{
				map[string]any{"pattern": "gpt-*", "protocol": APIProtocolResponses, "protocols": []any{APIProtocolResponses, APIProtocolChatCompletions}},
				map[string]any{"pattern": "kimi-*", "protocol": APIProtocolAnthropic},
			}
			require.NotNil(t, repo.created)
			require.Equal(t, wantNormalized, repo.created.Credentials[protocolRulesCredentialKey])
			require.Equal(t, 1, repo.updateCalls)
			require.Equal(t, wantNormalized, repo.account.Credentials[protocolRulesCredentialKey])
			require.Equal(t, []int64{1, 2}, bulkRepo.bulkUpdateIDs)
			require.Equal(t, wantNormalized, bulkRepo.lastBulkUpdate.Credentials[protocolRulesCredentialKey])
		})
	}
}

// P1-04：运行时显式区分「未配置」与「配置损坏」，损坏时记录结构化警告日志而非静默吞错。
func TestProtocolRulesRuntimeCorruptionIsObservable(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	// 1. 未配置 -> configured=false, err=nil
	unconfigured := routingTestAccount(PlatformKimi, AccountTypeAPIKey, nil, nil)
	rules, configured, err := unconfigured.parseConfiguredProtocolRules()
	require.NoError(t, err)
	require.False(t, configured)
	require.Nil(t, rules)

	// 2. 配置损坏 -> configured=true, err!=nil，且路由时输出结构化日志 account_protocol_rules_invalid
	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	corruptedAgg := &Account{
		ID:       777,
		Platform: testCatalogAggregatorPlatform,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":                  "sk-test",
			protocolRulesCredentialKey: []any{map[string]any{"pattern": "*bad*", "protocol": APIProtocolAnthropic}},
		},
	}
	rules, configured, err = corruptedAgg.parseConfiguredProtocolRules()
	require.Error(t, err)
	require.True(t, configured)
	require.Nil(t, rules)
	// 已配置但损坏时，不静默回退到 profile 的 claude-* -> anthropic 默认规则，且写出结构化告警。
	require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(corruptedAgg, APIProtocolAnthropic, "claude-sonnet-4-6", nil))
	require.Contains(t, logBuf.String(), `"msg":"account_protocol_rules_invalid"`)
	require.Contains(t, logBuf.String(), `"account_id":777`)

	logBuf.Reset()
	corruptedKimi := &Account{
		ID:       778,
		Platform: PlatformKimi,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":                  "sk-test",
			protocolRulesCredentialKey: "broken-rules",
		},
	}
	require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(corruptedKimi, APIProtocolAnthropic, "kimi-k2", nil))
	require.Contains(t, logBuf.String(), `"msg":"account_protocol_rules_invalid"`)
	require.Contains(t, logBuf.String(), `"account_id":778`)
}
