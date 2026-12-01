package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDeployConfigExampleLoadsWithV06Defaults(t *testing.T) {
	examplePath := filepath.Join("..", "..", "..", "deploy", "config.example.yaml")
	raw, err := os.ReadFile(examplePath)
	require.NoError(t, err, "deploy/config.example.yaml must be readable from backend/internal/config")
	exampleText := string(raw)

	// Password auth route was removed and capabilities hardcodes password_enabled=false;
	// config.example.yaml must not introduce a dead runtime-unread key.
	require.NotContains(t, exampleText, "password_auth_enabled",
		"config.example.yaml must not contain the removed gateway.grok.password_auth_enabled key")

	for _, key := range []string{
		"min_output_tokens:",
		"grok_response_header_timeout:",
		"models_list_read_max_bytes:",
		"free_quota_soft_gate_enabled:",
		"free_quota_token_limit:",
		"free_quota_soft_gate_percent:",
		"free_quota_window_hours:",
		"free_quota_stats_cache_seconds:",
		"user_platform_quota_cache_ttl_seconds:",
		"user_platform_quota_sentinel_ttl_seconds:",
		"user_platform_quota_flusher_enabled:",
		"user_platform_quota_flush_interval_ms:",
		"user_platform_quota_flush_batch_size:",
	} {
		require.Contains(t, exampleText, key, "deploy/config.example.yaml missing V06 key %s", key)
	}

	resetViperWithJWTSecret(t)
	t.Setenv("CONFIG_FILE", examplePath)

	cfg, err := Load()
	require.NoError(t, err, "deploy/config.example.yaml must load and pass Config.Validate()")

	require.Equal(t, 128, cfg.Gateway.MinOutputTokens)
	require.Equal(t, DefaultGrokResponseHeaderTimeout, cfg.Gateway.GrokResponseHeaderTimeout)
	require.Equal(t, 120, cfg.Gateway.GrokResponseHeaderTimeout)
	require.Equal(t, DefaultModelsListReadMaxBytes, cfg.Gateway.ModelsListReadMaxBytes)
	require.Equal(t, GatewayGrokConfig{
		FreeQuotaSoftGateEnabled:   true,
		FreeQuotaTokenLimit:        500_000,
		FreeQuotaSoftGatePercent:   95,
		FreeQuotaWindowHours:       24,
		FreeQuotaStatsCacheSeconds: 60,
	}, cfg.Gateway.Grok)

	require.Equal(t, 86400, cfg.Billing.UserPlatformQuotaCacheTTLSeconds)
	require.Equal(t, 3600, cfg.Billing.UserPlatformQuotaSentinelTTLSeconds)
	require.False(t, cfg.Billing.UserPlatformQuotaFlusherEnabled)
	require.Equal(t, 2000, cfg.Billing.UserPlatformQuotaFlushIntervalMs)
	require.Equal(t, 1000, cfg.Billing.UserPlatformQuotaFlushBatchSize)
}

func TestLoadV06BillingQuotaDefaultsMatchExample(t *testing.T) {
	resetViperWithJWTSecret(t)

	cfg, err := Load()
	require.NoError(t, err)

	require.Equal(t, 86400, cfg.Billing.UserPlatformQuotaCacheTTLSeconds)
	require.Equal(t, 3600, cfg.Billing.UserPlatformQuotaSentinelTTLSeconds)
	require.False(t, cfg.Billing.UserPlatformQuotaFlusherEnabled)
	require.Equal(t, 2000, cfg.Billing.UserPlatformQuotaFlushIntervalMs)
	require.Equal(t, 1000, cfg.Billing.UserPlatformQuotaFlushBatchSize)
	require.Equal(t, 128, cfg.Gateway.MinOutputTokens)
	require.Equal(t, 120, cfg.Gateway.GrokResponseHeaderTimeout)
}
