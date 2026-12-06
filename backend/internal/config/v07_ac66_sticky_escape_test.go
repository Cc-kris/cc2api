package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// V07-AC66B: sticky health escape 配置语义。
// 缺省 true（显式 false 生效），阈值默认 15000ms / 0.5，且参与 Validate 校验。

func TestLoadDefaultOpenAISchedulerStickyEscape(t *testing.T) {
	resetViperWithJWTSecret(t)

	cfg, err := Load()
	require.NoError(t, err)
	require.True(t, cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled, "sticky escape should default to true")
	require.Equal(t, 15000, cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs)
	require.Equal(t, 0.5, cfg.Gateway.OpenAIScheduler.StickyEscapeErrorRate)
}

func TestLoadOpenAISchedulerStickyEscapeExplicitFalse(t *testing.T) {
	resetViperWithJWTSecret(t)
	configFile := filepath.Join(t.TempDir(), "sticky-escape-disabled.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`gateway:
  openai_scheduler:
    sticky_escape_enabled: false
`), 0o600))
	t.Setenv("CONFIG_FILE", configFile)

	cfg, err := Load()
	require.NoError(t, err)
	require.False(t, cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled, "explicit false must be honored")
	require.Equal(t, 15000, cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs)
	require.Equal(t, 0.5, cfg.Gateway.OpenAIScheduler.StickyEscapeErrorRate)
}

func TestLoadOpenAISchedulerStickyEscapeExplicitValues(t *testing.T) {
	resetViperWithJWTSecret(t)
	configFile := filepath.Join(t.TempDir(), "sticky-escape-explicit.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`gateway:
  openai_scheduler:
    sticky_escape_enabled: true
    sticky_escape_ttft_ms: 8000
    sticky_escape_error_rate: 0.25
`), 0o600))
	t.Setenv("CONFIG_FILE", configFile)

	cfg, err := Load()
	require.NoError(t, err)
	require.True(t, cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled)
	require.Equal(t, 8000, cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs)
	require.Equal(t, 0.25, cfg.Gateway.OpenAIScheduler.StickyEscapeErrorRate)
}

func TestValidateConfig_OpenAISchedulerStickyEscapeRules(t *testing.T) {
	buildValid := func(t *testing.T) *Config {
		t.Helper()
		resetViperWithJWTSecret(t)
		cfg, err := Load()
		require.NoError(t, err)
		return cfg
	}

	cases := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{
			name:    "sticky_escape_ttft_ms 必须为正数",
			mutate:  func(c *Config) { c.Gateway.OpenAIScheduler.StickyEscapeTTFTMs = 0 },
			wantErr: "gateway.openai_scheduler.sticky_escape_ttft_ms",
		},
		{
			name:    "sticky_escape_error_rate 不能小于 0",
			mutate:  func(c *Config) { c.Gateway.OpenAIScheduler.StickyEscapeErrorRate = -0.1 },
			wantErr: "gateway.openai_scheduler.sticky_escape_error_rate",
		},
		{
			name:    "sticky_escape_error_rate 不能大于 1",
			mutate:  func(c *Config) { c.Gateway.OpenAIScheduler.StickyEscapeErrorRate = 1.1 },
			wantErr: "gateway.openai_scheduler.sticky_escape_error_rate",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := buildValid(t)
			tc.mutate(cfg)
			require.ErrorContains(t, cfg.Validate(), tc.wantErr)
		})
	}
}
