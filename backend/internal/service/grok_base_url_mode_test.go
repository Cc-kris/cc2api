package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

func TestGrokBaseURLForMode(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"api", xai.DefaultBaseURL},
		{"us-east-1", xai.DefaultUSEast1BaseURL},
		{"us-west-2", xai.DefaultUSWest2BaseURL},
		{"eu-west-1", xai.DefaultEUWest1BaseURL},
		{"cli", xai.DefaultCLIBaseURL},
		{" API ", xai.DefaultBaseURL},
		{"invalid", xai.DefaultCLIBaseURL},
		{"", xai.DefaultCLIBaseURL},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			require.Equal(t, tc.want, GrokBaseURLForMode(tc.mode))
		})
	}
}

func TestSettingServiceResolveGrokBaseURLHonorsModeAndExplicitPins(t *testing.T) {
	repo := &grokMappingSettingsRepo{settingUpdateRepoStub: settingUpdateRepoStub{values: map[string]string{
		SettingKeyGrokDefaultBaseURLMode: GrokDefaultBaseURLModeUSWest2,
	}}}
	svc := NewSettingService(repo, nil)
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{}}
	require.Equal(t, xai.DefaultUSWest2BaseURL, svc.ResolveGrokBaseURL(context.Background(), account))

	// An explicit official endpoint remains pinned.
	account.Credentials["base_url"] = xai.DefaultBaseURL
	require.Equal(t, xai.DefaultBaseURL, svc.ResolveGrokBaseURL(context.Background(), account))

	// An explicit regional pin remains authoritative.
	account.Credentials["base_url"] = xai.DefaultEUWest1BaseURL
	require.Equal(t, xai.DefaultEUWest1BaseURL, svc.ResolveGrokBaseURL(context.Background(), account))
}

func TestSettingServiceResolveGrokBaseURLFallsBackToCLIOnMissingSetting(t *testing.T) {
	repo := &grokMappingSettingsRepo{settingUpdateRepoStub: settingUpdateRepoStub{values: map[string]string{}}}
	svc := NewSettingService(repo, nil)
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{}}
	require.Equal(t, xai.DefaultCLIBaseURL, svc.ResolveGrokBaseURL(context.Background(), account))
	require.Equal(t, GrokDefaultBaseURLModeCLI, svc.GetGrokDefaultBaseURLMode(context.Background()))
}

func TestAccountGetGrokBaseURLOrPreservesCustomOAuthURLForPolicyValidation(t *testing.T) {
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{
		"base_url": "https://attacker.invalid/v1",
	}}
	require.Equal(t, "https://attacker.invalid/v1", account.GetGrokBaseURLOr(xai.DefaultCLIBaseURL))
}

func TestAccountGetGrokBaseURLOrTrimsExplicitTrailingSlash(t *testing.T) {
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{
		"base_url": "https://relay.example.test/v1/",
	}}
	require.Equal(t, "https://relay.example.test/v1", account.GetGrokBaseURLOr(xai.DefaultCLIBaseURL))
}

func TestGrokBaseURLModeParsingAndPartialUpdate(t *testing.T) {
	var settings SystemSettings
	parseGrokMappingSettings(map[string]string{
		SettingKeyGrokDefaultBaseURLMode: " EU-West-1 ",
	}, &settings)
	require.Equal(t, GrokDefaultBaseURLModeEUWest1, settings.GrokDefaultBaseURLMode)

	// Missing/malformed values fail closed to CLI rather than pinning an
	// unintended host.
	settings = SystemSettings{}
	parseGrokMappingSettings(map[string]string{
		SettingKeyGrokDefaultBaseURLMode: "bogus",
	}, &settings)
	require.Equal(t, GrokDefaultBaseURLModeCLI, settings.GrokDefaultBaseURLMode)

	updates := map[string]string{}
	settings = SystemSettings{GrokDefaultBaseURLMode: " us-west-2 "}
	require.NoError(t, buildGrokMappingSettingsUpdates(updates, &settings))
	require.Equal(t, GrokDefaultBaseURLModeUSWest2, updates[SettingKeyGrokDefaultBaseURLMode])
	require.Equal(t, GrokDefaultBaseURLModeUSWest2, settings.GrokDefaultBaseURLMode)

	// Invalid explicit values are preserved as CLI (normalized) instead of being
	// persisted verbatim.
	updates = map[string]string{}
	settings = SystemSettings{GrokDefaultBaseURLMode: "injected"}
	require.NoError(t, buildGrokMappingSettingsUpdates(updates, &settings))
	require.Equal(t, GrokDefaultBaseURLModeCLI, updates[SettingKeyGrokDefaultBaseURLMode])
}

func TestBuildGrokResponsesURLUsesSettingModeWhenAccountHasNoExplicitURL(t *testing.T) {
	repo := &grokMappingSettingsRepo{settingUpdateRepoStub: settingUpdateRepoStub{values: map[string]string{
		SettingKeyGrokDefaultBaseURLMode: GrokDefaultBaseURLModeUSEast1,
	}}}
	settings := NewSettingService(repo, &config.Config{})
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{}}

	target, err := buildGrokResponsesURL(account, &config.Config{}, settings)
	require.NoError(t, err)
	require.Equal(t, xai.DefaultUSEast1BaseURL+"/responses", target)

	chat, err := buildGrokChatCompletionsURL(account, &config.Config{}, settings)
	require.NoError(t, err)
	require.Equal(t, xai.DefaultUSEast1BaseURL+"/chat/completions", chat)

	// Explicit account endpoint still wins over the operator default.
	account.Credentials["base_url"] = xai.DefaultEUWest1BaseURL
	target, err = buildGrokResponsesURL(account, &config.Config{}, settings)
	require.NoError(t, err)
	require.Equal(t, xai.DefaultEUWest1BaseURL+"/responses", target)
}

func TestBuildGrokResponsesURLKeepsCustomRelayUnderSettingMode(t *testing.T) {
	repo := &grokMappingSettingsRepo{settingUpdateRepoStub: settingUpdateRepoStub{values: map[string]string{
		SettingKeyGrokDefaultBaseURLMode: GrokDefaultBaseURLModeAPI,
	}}}
	settings := NewSettingService(repo, &config.Config{})
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{
		"base_url": "https://relay.example.test/xai/v1",
	}}

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = true
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"relay.example.test"}

	target, err := buildGrokResponsesURL(account, cfg, settings)
	require.NoError(t, err)
	require.Equal(t, "https://relay.example.test/xai/v1/responses", target)

	// Existing security validation still rejects a relay outside the allowlist.
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"other.example.test"}
	_, err = buildGrokResponsesURL(account, cfg, settings)
	require.EqualError(t, err, "invalid base url: base URL rejected by URL security policy")
}

func TestBuildGrokBillingURLUsesCLIForOfficialAPIHosts(t *testing.T) {
	for _, baseURL := range []string{xai.DefaultBaseURL, xai.DefaultUSEast1BaseURL, xai.DefaultUSWest2BaseURL, "https://us-west-2.api.x.ai/v1"} {
		account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{"base_url": baseURL}}

		weekly, err := buildGrokBillingURL(account, &config.Config{}, true)
		require.NoError(t, err)
		require.Equal(t, xai.DefaultCLIBaseURL+xai.BillingWeeklyPath, weekly)
	}
}

func TestBuildGrokBillingURLKeepsCustomRelay(t *testing.T) {
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{
		"base_url": "https://relay.example.test/xai/v1",
	}}

	monthly, err := buildGrokBillingURL(account, &config.Config{}, false)
	require.NoError(t, err)
	require.Equal(t, "https://relay.example.test/xai/v1"+xai.BillingMonthlyPath, monthly)
}

func TestGrokMediaBaseURLUnaffectedByDefaultBaseURLMode(t *testing.T) {
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{}}
	require.Equal(t, xai.DefaultBaseURL, account.GetGrokMediaBaseURL())

	// A custom media relay still needs the dedicated allowlist policy handled at
	// the request builder; this method keeps returning the account value.
	account.Credentials["base_url"] = "https://relay.example.test/v1"
	require.Equal(t, "https://relay.example.test/v1", account.GetGrokMediaBaseURL())
}
