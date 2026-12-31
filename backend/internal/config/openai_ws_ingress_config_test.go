package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestOpenAIWSIngressConfigDefaultsAndValidation_V12R65(t *testing.T) {
	viper.Reset()
	t.Setenv("JWT_SECRET", "test-jwt-secret-value-for-v12-config-validation-123456")
	t.Setenv("TOTP_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, DefaultOpenAIWSIngressInterTurnIdleTimeoutSeconds, cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds)
	require.Equal(t, 300, cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds)
	require.Equal(t, DefaultOpenAIWSMaxIngressConnectionsPerAPIKey, cfg.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey)
	require.Equal(t, 64, cfg.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey)

	t.Run("zero disables inter-turn idle and per-key connection cap", func(t *testing.T) {
		c := newValidConfigForV12IngressTest(t)
		c.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 0
		c.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey = 0
		require.NoError(t, c.Validate())
	})

	t.Run("negative per-key connection cap rejected", func(t *testing.T) {
		c := newValidConfigForV12IngressTest(t)
		c.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey = -1
		err := c.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "max_ingress_connections_per_api_key")
	})

	t.Run("negative inter-turn idle timeout rejected", func(t *testing.T) {
		c := newValidConfigForV12IngressTest(t)
		c.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = -5
		err := c.Validate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "ingress_inter_turn_idle_timeout_seconds")
	})

	t.Run("deploy config example documents 300s idle and 64 per-key cap", func(t *testing.T) {
		examplePath := filepath.Join("..", "..", "..", "deploy", "config.example.yaml")
		raw, err := os.ReadFile(examplePath)
		require.NoError(t, err)
		text := string(raw)
		require.Contains(t, text, "ingress_inter_turn_idle_timeout_seconds: 300")
		require.Contains(t, text, "max_ingress_connections_per_api_key: 64")
	})
}

func newValidConfigForV12IngressTest(t *testing.T) *Config {
	t.Helper()
	viper.Reset()
	t.Setenv("JWT_SECRET", "test-jwt-secret-value-for-v12-config-validation-123456")
	t.Setenv("TOTP_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	cfg, err := Load()
	require.NoError(t, err)
	return cfg
}
