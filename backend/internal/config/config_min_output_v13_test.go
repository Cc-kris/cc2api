package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// V13-R09 (upstream 2a8cb088af): gateway.min_output_tokens defaults to 128.
func TestV13R09_LoadDefaultMinOutputTokens(t *testing.T) {
	resetViperWithJWTSecret(t)
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, 128, cfg.Gateway.MinOutputTokens)
}

// V13-R09 (upstream 2a8cb088af): GATEWAY_MIN_OUTPUT_TOKENS overrides the default.
func TestV13R09_LoadMinOutputTokensFromEnv(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("GATEWAY_MIN_OUTPUT_TOKENS", "16")
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, 16, cfg.Gateway.MinOutputTokens)
}

// V13-R09 (upstream 2a8cb088af): values below 16 must be rejected by Validate().
func TestV13R09_ValidateMinOutputTokensMinimum(t *testing.T) {
	resetViperWithJWTSecret(t)
	cfg, err := Load()
	require.NoError(t, err)
	cfg.Gateway.MinOutputTokens = 15
	require.EqualError(t, cfg.Validate(), "gateway.min_output_tokens must be at least 16")
}
