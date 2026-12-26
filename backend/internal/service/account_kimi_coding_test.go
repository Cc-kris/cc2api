package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGetCodingPlanProviderKimiOfficialURLs(t *testing.T) {
	for _, host := range []string{"api.kimi.com", "api.kimi.com:443", "api.kimi.ai", "API.KIMI.AI", "api.kimi.ai:443"} {
		for _, path := range []string{"/coding", "/coding/", "/coding/v1", "/coding/v1/"} {
			account := &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{
				"account_mode": AccountModeCoding, "base_url": "https://" + host + path,
			}}
			require.Equal(t, PlatformKimi, account.GetCodingPlanProvider(), host+path)
			require.Equal(t, "https://"+host+"/coding/v1/usages", kimiQuotaURL(account.codingPlanBaseURL()))
		}
	}
}

func TestGetCodingPlanProviderRejectsUnsafeKimiURLs(t *testing.T) {
	for _, raw := range []string{
		"https://api.kimi.ai.attacker.example/coding/v1", "https://api.kimi.ai@relay.example/coding/v1",
		"https://user@api.kimi.ai/coding/v1", "https://api.kimi.ai/coding/v1?x=1", "https://api.kimi.ai/coding/v1?",
		"https://api.kimi.ai/coding/v1#x", "https://api.kimi.ai/coding/v1#", "http://api.kimi.ai/coding/v1",
		"https://api.kimi.ai:8443/coding/v1", "https://api.kimi.ai:/coding/v1", "https://api.kimi.ai/%63oding/v1",
		"https://api.kimi.ai/coding%2fv1", "https://api.kimi.ai/coding/v10", "https://api.kimi.ai/CODING/v1",
		"https://api.kimi.ai/coding/../coding/v1", "https://api.kimi.ai/coding/v1/usages", "//api.kimi.ai/coding/v1",
		"https://api.kimi.ai/coding/v1//", "https://api.kimi.ai./coding/v1", "https://api.kimi.ai/coding\\v1",
	} {
		account := &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeCoding, "base_url": raw}}
		require.Empty(t, account.GetCodingPlanProvider(), raw)
		require.Empty(t, kimiQuotaURL(raw), raw)
	}
}

func TestGetCodingPlanProviderRequiresCodingModeAndOfficialProviderPath(t *testing.T) {
	for _, tc := range []struct{ platform, mode, base string }{
		{PlatformKimi, AccountModePayG, "https://api.kimi.ai/coding/v1"},
		{PlatformKimi, AccountModeCoding, "https://relay.example/coding/v1"},
		{PlatformZhipu, AccountModeCoding, "https://open.bigmodel.cn/api/paas/v4"},
		{PlatformZhipu, AccountModeCoding, "https://open.bigmodel.cn.attacker.example/api/coding/paas/v4"},
		{PlatformDeepSeek, AccountModeCoding, "https://api.deepseek.com/coding"},
	} {
		account := &Account{Platform: tc.platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": tc.mode, "base_url": tc.base}}
		require.Empty(t, account.GetCodingPlanProvider(), tc)
	}
}

func TestCodingPlanDefaultsAndConfiguredEndpoints(t *testing.T) {
	for _, tc := range []struct{ platform, codingBase, paygBase string }{
		{PlatformKimi, "https://api.kimi.com/coding/v1", "https://api.moonshot.cn"},
		{PlatformZhipu, "https://open.bigmodel.cn/api/coding/paas/v4", "https://open.bigmodel.cn/api/paas"},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			account := &Account{Platform: tc.platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeCoding}}
			require.Equal(t, tc.codingBase, account.GetOpenAIBaseURL())
			require.Equal(t, tc.codingBase, account.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolChat))
			require.Equal(t, tc.platform, account.GetCodingPlanProvider())
			account.Credentials["base_url"] = "https://relay.example.test/coding/v1"
			require.Equal(t, "https://relay.example.test/coding/v1", account.GetOpenAIBaseURL())
			require.Empty(t, account.GetCodingPlanProvider())
			delete(account.Credentials, "base_url")
			account.Credentials["account_mode"] = AccountModePayG
			require.Equal(t, tc.paygBase, account.GetOpenAIBaseURL())
			require.Empty(t, account.GetCodingPlanProvider())
		})
	}
	var account *Account
	require.Empty(t, account.GetCodingPlanProvider())
}

func TestCodingPlanRecognitionUsesOriginalSelectedProtocolURL(t *testing.T) {
	account := &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"account_mode": AccountModeCoding,
		"api_protocol": OpenAIAPIProtocolAnthropic,
		"base_url":     "https://relay.example.test",
		"api_base_urls": map[string]any{
			OpenAIAPIProtocolAnthropic: "https://api.kimi.ai/coding/v1//",
			OpenAIAPIProtocolChat:      "https://api.kimi.com/coding/v1",
		},
	}}
	// Gateway normalization must not turn a rejected raw path into an official one.
	require.Empty(t, account.GetCodingPlanProvider())
	baseURLs, ok := account.Credentials["api_base_urls"].(map[string]any)
	require.True(t, ok, "fixture must store api_base_urls as a string map")
	baseURLs[OpenAIAPIProtocolAnthropic] = "https://api.kimi.ai/coding"
	require.Equal(t, PlatformKimi, account.GetCodingPlanProvider())
	account.Credentials["api_protocol"] = OpenAIAPIProtocolResponses
	require.Equal(t, "https://api.kimi.com/coding/v1", account.codingPlanBaseURL())
	account.Type = AccountTypeOAuth
	require.Empty(t, account.GetCodingPlanProvider())
}
