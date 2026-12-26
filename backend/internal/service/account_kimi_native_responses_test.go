package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func kimiResponsesAccount(protocol string, urls map[string]any) *Account {
	creds := map[string]any{
		"api_key":      "sk-test",
		"api_protocol": protocol,
	}
	if urls != nil {
		creds[openAIAPIBaseURLsCredential] = urls
	}
	return &Account{
		Platform:    PlatformKimi,
		Type:        AccountTypeAPIKey,
		Credentials: creds,
		Status:      StatusActive,
		Schedulable: true,
	}
}

func TestKimiNativeResponsesGating(t *testing.T) {
	t.Parallel()

	responsesURLs := map[string]any{OpenAIAPIProtocolResponses: "https://api.moonshot.cn/v1"}

	native := kimiResponsesAccount(OpenAIAPIProtocolResponses, responsesURLs)
	require.True(t, native.UsesNativeResponsesForDomesticProvider())
	require.False(t, shouldForwardOpenAIResponsesViaRawChatCompletions(native))

	adaptive := kimiResponsesAccount(OpenAIAPIProtocolAdaptive, responsesURLs)
	require.True(t, adaptive.UsesNativeResponsesForDomesticProvider())
	require.False(t, shouldForwardOpenAIResponsesViaRawChatCompletions(adaptive))

	chat := kimiResponsesAccount(OpenAIAPIProtocolChat, responsesURLs)
	require.False(t, chat.UsesNativeResponsesForDomesticProvider())
	require.True(t, shouldForwardOpenAIResponsesViaRawChatCompletions(chat))

	adaptiveNoURL := kimiResponsesAccount(OpenAIAPIProtocolAdaptive, nil)
	require.False(t, adaptiveNoURL.UsesNativeResponsesForDomesticProvider())
	require.True(t, shouldForwardOpenAIResponsesViaRawChatCompletions(adaptiveNoURL))
}

func TestDomesticResponsesCredentialValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		platform string
		urls     map[string]any
		wantErr  bool
	}{
		{"kimi_native", PlatformKimi, map[string]any{OpenAIAPIProtocolResponses: "https://api.moonshot.cn/v1"}, false},
		{"kimi_coding_native", PlatformKimi, map[string]any{OpenAIAPIProtocolResponses: "https://api.kimi.ai/coding/v1"}, false},
		{"kimi_chat_bridge", PlatformKimi, map[string]any{OpenAIAPIProtocolChat: "https://relay.example.com/v1"}, false},
		{"kimi_missing_endpoints", PlatformKimi, nil, true},
		{"deepseek_native", PlatformDeepSeek, map[string]any{OpenAIAPIProtocolResponses: "https://api.deepseek.com"}, false},
		{"deepseek_missing_responses", PlatformDeepSeek, map[string]any{OpenAIAPIProtocolChat: "https://api.deepseek.com"}, true},
		{"zhipu_chat_bridge", PlatformZhipu, map[string]any{OpenAIAPIProtocolChat: "https://open.bigmodel.cn/api/paas/v4"}, false},
		{"zhipu_missing_chat", PlatformZhipu, map[string]any{OpenAIAPIProtocolResponses: "https://relay.example.com/v1"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := kimiResponsesAccount(OpenAIAPIProtocolResponses, tc.urls)
			account.Platform = tc.platform
			err := ValidateDomesticOpenAIAccountCredentials(account.Platform, account.Type, account.Credentials)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestKimiNativeResponsesBodyIsStateless(t *testing.T) {
	t.Parallel()

	native := kimiResponsesAccount(OpenAIAPIProtocolResponses, map[string]any{
		OpenAIAPIProtocolResponses: "https://api.moonshot.cn/v1",
	})
	body := []byte(`{"model":"kimi-k2","store":true,"previous_response_id":"resp_1","input":"hi"}`)
	got := normalizeDeepSeekResponsesRequestBody(native, body)
	require.False(t, gjson.GetBytes(got, "store").Bool())
	require.False(t, gjson.GetBytes(got, "previous_response_id").Exists())
}
