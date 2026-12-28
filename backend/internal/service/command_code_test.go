//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// commandCodeTestAccount 只带 api_key：端点与分流规则全部来自 provider profile。
func commandCodeTestAccount(id int64) *Account {
	return &Account{
		ID:          id,
		Name:        "cc",
		Platform:    PlatformCommandCode,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "user_test_key"},
	}
}

func TestCommandCodeProfileRoutesByModel(t *testing.T) {
	account := commandCodeTestAccount(1)
	require.True(t, account.IsMultiProtocolAPIKey())
	require.True(t, account.routesByModel())
	require.False(t, account.RoutesProtocolByInbound())
	require.Equal(t, APIProtocolAdaptive, account.GetAPIProtocol())
	require.Equal(t, DefaultCommandCodeBaseURL, account.GetOpenAIBaseURL())
	require.Equal(t, DefaultCommandCodeAnthropicBaseURL, account.GetCNProtocolBaseURL(APIProtocolAnthropic))
	require.Equal(t, DefaultCommandCodeBaseURL, account.GetCNProtocolBaseURL(APIProtocolResponses))
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityResponses))
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions))

	// 未取到模型目录时按内置规则：Claude 只走 Anthropic；GPT 支持 Responses 与 Chat
	// Completions（同协议直通，Anthropic 入站走首选 Responses）；其余只保证 Chat Completions。
	for _, inbound := range []string{APIProtocolChatCompletions, APIProtocolResponses, APIProtocolAnthropic} {
		require.Equal(t, APIProtocolAnthropic, resolveUpstreamProtocol(account, inbound, "claude-sonnet-4-6", nil), inbound)
		require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(account, inbound, "deepseek/deepseek-v4-flash", nil), inbound)
	}
	require.Equal(t, APIProtocolResponses, resolveUpstreamProtocol(account, APIProtocolResponses, "gpt-5.5", nil))
	require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(account, APIProtocolChatCompletions, "gpt-5.5", nil))
	require.Equal(t, APIProtocolResponses, resolveUpstreamProtocol(account, APIProtocolAnthropic, "gpt-5.5", nil))

	// 显式协议优先于内置规则。
	account.Credentials["api_protocol"] = APIProtocolChatCompletions
	require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(account, APIProtocolAnthropic, "claude-sonnet-4-6", nil))
}

func TestCommandCodeNativeAnthropicTargetURL(t *testing.T) {
	svc := &OpenAIGatewayService{}
	targetURL, err := svc.nativeAnthropicTargetURL(commandCodeTestAccount(2))
	require.NoError(t, err)
	require.Equal(t, "https://api.commandcode.ai/provider/v1/messages", targetURL)
}

func TestCommandCodeCatalogHeadersUseCanonicalUAAndHonorOverrides(t *testing.T) {
	official := commandCodeTestAccount(21)
	url := buildOpenAIModelsURL(official.GetCNProtocolBaseURL(APIProtocolChatCompletions))
	require.Equal(t, "https://api.commandcode.ai/provider/v1/models", url)
	require.Equal(t, url+"#account=21", modelProtocolCatalogKey(official, url))
	require.Equal(t, url+"#account=22", modelProtocolCatalogKey(commandCodeTestAccount(22), url))

	headers := modelProtocolCatalogHeaders(official, url)
	require.Equal(t, "Bearer user_test_key", headers.Get("Authorization"))
	require.Equal(t, CodexCanonicalUserAgent(), headers.Get("User-Agent"))

	custom := commandCodeTestAccount(23)
	custom.Credentials["base_url"] = "https://relay.example.com/v1"
	custom.Credentials["header_override_enabled"] = true
	custom.Credentials["header_overrides"] = map[string]any{"X-Tenant": "t-1"}
	customURL := buildOpenAIModelsURL(custom.GetCNProtocolBaseURL(APIProtocolChatCompletions))
	require.Equal(t, customURL+"#account=23", modelProtocolCatalogKey(custom, customURL))
	headers = modelProtocolCatalogHeaders(custom, customURL)
	require.Equal(t, "t-1", getHeaderRaw(headers, "x-tenant"))
	require.Empty(t, headers.Get("User-Agent"))
}

func TestAccountTestService_CommandCodeClaudeUsesAnthropicMessages(t *testing.T) {
	account := commandCodeTestAccount(501)
	svc, upstream := newProviderAccountTestService(account, providerAnthropicSSEResponse())
	c, recorder := newTestContext()

	err := svc.TestAccountConnection(c, account.ID, "claude-sonnet-4-6", "hi", AccountTestModeDefault)

	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://api.commandcode.ai/provider/v1/messages", upstream.requests[0].URL.String())
	require.Equal(t, "user_test_key", upstream.requests[0].Header.Get("x-api-key"))
	require.Contains(t, recorder.Body.String(), `"type":"test_complete"`)
}

// 连接测试与转发共用端点拼接：按模型分流的平台，Anthropic 基址带 /v1 也合法。
func TestAccountTestService_CommandCodeAnthropicBaseWithVersion(t *testing.T) {
	account := commandCodeTestAccount(504)
	account.Credentials["api_base_urls"] = map[string]any{APIProtocolAnthropic: "https://api.commandcode.ai/provider/v1"}
	svc, upstream := newProviderAccountTestService(account, providerAnthropicSSEResponse())
	c, recorder := newTestContext()

	err := svc.TestAccountConnection(c, account.ID, "claude-sonnet-4-6", "hi", AccountTestModeDefault)

	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://api.commandcode.ai/provider/v1/messages", upstream.requests[0].URL.String())
	require.Contains(t, recorder.Body.String(), `"type":"test_complete"`)

	target, err := (&OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}).nativeAnthropicTargetURL(account)
	require.NoError(t, err)
	require.Equal(t, upstream.requests[0].URL.String(), target)
}

// 连接测试与网关同一判定：模型目录决定协议时，测试也按目录选择端点。
func TestAccountTestService_CommandCodeUsesModelCatalog(t *testing.T) {
	base := fmt.Sprintf("http://cc-test-%d.example/provider/v1", time.Now().UnixNano())
	account := commandCodeTestAccount(505)
	account.Credentials["api_base_urls"] = map[string]any{
		APIProtocolChatCompletions: base,
		APIProtocolResponses:       base,
	}
	catalogURL := buildOpenAIModelsURL(base)
	key := modelProtocolCatalogKey(account, catalogURL)
	upstreamModelProtocols.store(key, map[string][]string{"vendor/responses-only": {APIProtocolResponses}}, nil, time.Now())
	t.Cleanup(func() {
		upstreamModelProtocols.mu.Lock()
		delete(upstreamModelProtocols.entries, key)
		upstreamModelProtocols.mu.Unlock()
	})
	svc, upstream := newProviderAccountTestService(account, providerResponsesSSEResponse())
	svc.SetOpenAIGatewayService(&OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream})
	c, recorder := newTestContext()

	err := svc.TestAccountConnection(c, account.ID, "vendor/responses-only", "hi", AccountTestModeDefault)

	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, base+"/responses", upstream.requests[0].URL.String())
	require.Contains(t, recorder.Body.String(), `"type":"test_complete"`)
}

func TestAccountTestService_CommandCodeGPTUsesResponses(t *testing.T) {
	account := commandCodeTestAccount(502)
	svc, upstream := newProviderAccountTestService(account, providerResponsesSSEResponse())
	c, recorder := newTestContext()

	err := svc.TestAccountConnection(c, account.ID, "gpt-5.5", "hi", AccountTestModeDefault)

	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://api.commandcode.ai/provider/v1/responses", upstream.requests[0].URL.String())
	require.Equal(t, "Bearer user_test_key", upstream.requests[0].Header.Get("Authorization"))
	require.Contains(t, recorder.Body.String(), `"type":"test_complete"`)
}

func TestAccountTestService_CommandCodeEmptyModelUsesProfileDefault(t *testing.T) {
	account := commandCodeTestAccount(503)
	svc, upstream := newProviderAccountTestService(account, providerChatSSEResponse())
	c, recorder := newTestContext()

	err := svc.TestAccountConnection(c, account.ID, "", "hi", AccountTestModeDefault)

	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://api.commandcode.ai/provider/v1/chat/completions", upstream.requests[0].URL.String())
	require.Equal(t, DefaultCommandCodeTestModel, gjson.GetBytes(upstream.lastBody, "model").String())
	require.Contains(t, recorder.Body.String(), `"type":"test_complete"`)
}

// V11-AC10 / PRD §5 反向：渠道监控必须拒绝 command_code 平台。
func TestCommandCodeRejectedByChannelMonitorValidation(t *testing.T) {
	require.ErrorIs(t, validateProvider(PlatformCommandCode), ErrChannelMonitorInvalidProvider)
	require.ErrorIs(t, monitorAccountQuotaCapability(commandCodeTestAccount(70)), ErrChannelMonitorAccountNotSupportable)
	_, err := (&AccountUsageService{}).GetUsageForAccount(context.Background(), commandCodeTestAccount(70))
	require.ErrorIs(t, err, ErrChannelMonitorAccountNotSupportable)
}
