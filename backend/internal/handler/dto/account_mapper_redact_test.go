package dto

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestAccountFromServiceShallow_RedactsSensitiveCredentials(t *testing.T) {
	src := &service.Account{
		ID:       42,
		Name:     "demo",
		Platform: "anthropic",
		Type:     "oauth",
		Credentials: map[string]any{
			"access_token":  "at-secret",
			"refresh_token": "rt-secret",
			"id_token":      "id-secret",
			"api_key":       "sk-secret",
			"base_url":      "https://api.example.com",
			"model_mapping": map[string]any{"foo": "bar"},
		},
	}

	got := AccountFromServiceShallow(src)
	require.NotNil(t, got)

	// 敏感键不在 Credentials 里
	require.NotContains(t, got.Credentials, "access_token")
	require.NotContains(t, got.Credentials, "refresh_token")
	require.NotContains(t, got.Credentials, "id_token")
	require.NotContains(t, got.Credentials, "api_key")
	// 非敏感键保留
	require.Equal(t, "https://api.example.com", got.Credentials["base_url"])
	require.Equal(t, map[string]any{"foo": "bar"}, got.Credentials["model_mapping"])

	// 状态 map 标记敏感键存在
	require.True(t, got.CredentialsStatus["has_access_token"])
	require.True(t, got.CredentialsStatus["has_refresh_token"])
	require.True(t, got.CredentialsStatus["has_id_token"])
	require.True(t, got.CredentialsStatus["has_api_key"])

	// JSON 序列化校验：响应体里不会出现敏感子串
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "rt-secret")
	require.NotContains(t, string(raw), "at-secret")
	require.NotContains(t, string(raw), "sk-secret")
	require.NotContains(t, string(raw), "id-secret")
	// 状态标识应序列化进 JSON
	require.Contains(t, string(raw), "credentials_status")
	require.Contains(t, string(raw), "has_refresh_token")

	// 原始 service.Account 不应被改动
	require.Equal(t, "rt-secret", src.Credentials["refresh_token"])
}

func TestAccountFromServiceShallow_RedactsAgentIdentityPrivateKey(t *testing.T) {
	src := &service.Account{
		ID:       44,
		Name:     "agent-identity",
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode":          service.OpenAIAuthModeAgentIdentity,
			"agent_runtime_id":   "runtime-1",
			"agent_private_key":  "agent-private-key-secret",
			"task_id":            "task-1",
			"chatgpt_account_id": "acct-1",
			"chatgpt_user_id":    "user-1",
		},
	}

	got := AccountFromServiceShallow(src)
	require.NotNil(t, got)
	require.NotContains(t, got.Credentials, "agent_private_key")
	require.True(t, got.CredentialsStatus["has_agent_private_key"])
	require.Equal(t, service.OpenAIAuthModeAgentIdentity, got.Credentials["auth_mode"])

	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "agent-private-key-secret")
}

func TestAccountFromServiceShallow_NilCredentialsOmitsStatus(t *testing.T) {
	src := &service.Account{ID: 1, Name: "n", Platform: "anthropic", Type: "oauth"}
	got := AccountFromServiceShallow(src)
	require.NotNil(t, got)
	require.Nil(t, got.Credentials)
	require.Nil(t, got.CredentialsStatus)
}

func TestAccountFromServiceShallow_DropsDeprecatedUpstreamWarningExtra(t *testing.T) {
	src := &service.Account{
		ID:       43,
		Name:     "legacy-extra",
		Platform: "anthropic",
		Type:     "api_key",
		Extra: map[string]any{
			"upstream_prepaid_amount": 25.5,
			"upstream_warning_amount": 5.0,
			"upstream_notify_enabled": true,
		},
	}

	got := AccountFromServiceShallow(src)
	require.NotNil(t, got)
	require.Equal(t, 25.5, got.Extra["upstream_prepaid_amount"])
	require.NotContains(t, got.Extra, "upstream_warning_amount")
	require.NotContains(t, got.Extra, "upstream_notify_enabled")

	// 原始 service.Account 不应被响应层清理逻辑改动。
	require.Contains(t, src.Extra, "upstream_warning_amount")
	require.Contains(t, src.Extra, "upstream_notify_enabled")
}

func TestAccountFromServiceShallow_RedactsSensitiveExtra(t *testing.T) {
	src := &service.Account{
		ID:       44,
		Name:     "extra-secret",
		Platform: "openai",
		Type:     "apikey",
		Extra: map[string]any{
			"private_token":         "sentinel-private-token",
			"client_secret":         "sentinel-client-secret",
			"session_token_present": true,
			"access_token_sha256":   "fingerprint",
			"quota_daily_reset_at":  "2026-08-31T00:00:00Z",
		},
	}

	got := AccountFromServiceShallow(src)
	require.NotNil(t, got)
	require.NotContains(t, got.Extra, "private_token")
	require.NotContains(t, got.Extra, "client_secret")
	require.Equal(t, true, got.Extra["session_token_present"])
	require.Equal(t, "fingerprint", got.Extra["access_token_sha256"])
	require.Equal(t, "2026-08-31T00:00:00Z", got.Extra["quota_daily_reset_at"])

	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "sentinel-private-token")
	require.NotContains(t, string(raw), "sentinel-client-secret")
	require.Contains(t, string(raw), "session_token_present")
}

func TestAccountFromService_RedactsGrokModelDiagnostics(t *testing.T) {
	src := &service.Account{
		ID: 25, Name: "grok", Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":  "access-secret",
			"refresh_token": "refresh-secret",
			"api_key":       "sk-secret",
			"base_url":      "https://cli-chat-proxy.grok.com/v1",
			"model_mapping": map[string]any{"friendly": "grok-4.7"},
		},
		Extra: map[string]any{"grok_observed_models": map[string]any{"models": []any{"grok-4.7"}}},
	}

	got := AccountFromService(src)
	require.Nil(t, got.GrokModelDiagnostics)
	require.NotContains(t, got.Extra, "grok_observed_models")
	shallow := AccountFromServiceShallow(src)
	require.Nil(t, shallow.GrokModelDiagnostics)

	diagnostics := &service.GrokModelDiagnostics{
		State:    "fresh",
		Endpoint: "https://cli-chat-proxy.grok.com/v1/models",
		Models:   []string{"grok-4.7"},
		Mappings: []service.GrokModelDiagnosticItem{{Requested: "friendly", Upstream: "grok-4.7", Status: "listed"}},
		LastAttempt: &service.GrokCatalogAttempt{
			StartedAt: "2026-10-25T06:00:00Z", FinishedAt: "2026-10-25T06:00:01Z", Status: "failed", ErrorCode: "http_error",
			Scope: &service.GrokCatalogScope{AccountID: 25, AccountType: service.AccountTypeOAuth, Endpoint: "https://cli-chat-proxy.grok.com/v1/models"},
		},
	}
	diagRaw, err := json.Marshal(diagnostics)
	require.NoError(t, err)
	require.NotContains(t, string(diagRaw), "access-secret")
	require.NotContains(t, string(diagRaw), "query-secret")
	require.NotContains(t, string(diagRaw), "s3cret")
	require.NotContains(t, string(diagRaw), "user:")
	require.Contains(t, string(diagRaw), `"models":["grok-4.7"]`)
	require.NotContains(t, string(diagRaw), `"models":null`)
	require.NotContains(t, string(diagRaw), `"mappings":null`)
	got.GrokModelDiagnostics = diagnostics
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	body := string(raw)
	require.Contains(t, body, `"grok_model_diagnostics"`)
	require.Contains(t, body, `"mappings":[`)
	require.NotContains(t, body, "access-secret")
	require.NotContains(t, body, "refresh-secret")
	require.NotContains(t, body, "sk-secret")
	require.NotContains(t, body, "query-secret")
	require.NotContains(t, body, "s3cret")

	listRaw, err := json.Marshal(AccountSummaryFromService(src))
	require.NoError(t, err)
	require.NotContains(t, string(listRaw), "grok_model_diagnostics")
	require.NotContains(t, string(listRaw), "access-secret")
}
