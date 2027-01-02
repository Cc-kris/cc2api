//go:build unit

package config

import (
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestLoadHTTPIngressSafetyDefaults(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	stubMemoryLimit(t, 0)
	t.Setenv("JWT_SECRET", "test-secret-for-unit-tests-only-1234567890")
	t.Setenv("TOTP_ENCRYPTION_KEY", "test-totp-key-for-unit-tests-1234567890")

	cfg, err := Load()
	require.NoError(t, err)
	// Local production default must stay 30s (not upstream 10s).
	require.Equal(t, 30, cfg.Server.ReadHeaderTimeout)
	require.Equal(t, 64*1024, cfg.Server.MaxHeaderBytes)
	require.Equal(t, int64(1<<30), cfg.Gateway.RequestBodyMemoryBudgetBytes)
	require.Equal(t, 120, cfg.Gateway.RequestBodyReadTimeoutSeconds)
	require.Equal(t, 120, cfg.Gateway.DownstreamWriteTimeoutSeconds)
	require.Equal(t, int64(32*1024*1024), cfg.Gateway.TextMaxBodySize)
	require.Equal(t, 500<<20, cfg.Gateway.MaxLineSize)
	require.Equal(t, int64(8<<20), cfg.Gateway.SSEQueueMaxBytes)
	require.Equal(t, int64(0), cfg.Gateway.SSEEventMaxBytes)
	require.Equal(t, 4096, cfg.Gateway.SSEEventMaxLines)
	require.True(t, cfg.APIKeyAuth.InvalidAbuse.Enabled)
	require.Equal(t, 120, cfg.APIKeyAuth.InvalidAbuse.Threshold)
	require.Equal(t, 60, cfg.APIKeyAuth.InvalidAbuse.WindowSeconds)
	require.Equal(t, 60, cfg.APIKeyAuth.InvalidAbuse.BlockSeconds)
	require.Equal(t, 16384, cfg.APIKeyAuth.InvalidAbuse.Capacity)
}

func TestValidateHTTPIngressSafetyErrors(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{
			name:    "server read header timeout zero",
			mutate:  func(c *Config) { c.Server.ReadHeaderTimeout = 0 },
			wantErr: "server.read_header_timeout",
		},
		{
			name:    "server read header timeout too large",
			mutate:  func(c *Config) { c.Server.ReadHeaderTimeout = 61 },
			wantErr: "server.read_header_timeout",
		},
		{
			name:    "server max header bytes too small",
			mutate:  func(c *Config) { c.Server.MaxHeaderBytes = 4096 },
			wantErr: "server.max_header_bytes",
		},
		{
			name:    "server idle timeout non-positive",
			mutate:  func(c *Config) { c.Server.IdleTimeout = 0 },
			wantErr: "server.idle_timeout",
		},
		{
			name:    "server max request body size negative",
			mutate:  func(c *Config) { c.Server.MaxRequestBodySize = -1 },
			wantErr: "server.max_request_body_size",
		},
		{
			name: "h2c zero concurrent streams",
			mutate: func(c *Config) {
				c.Server.H2C.Enabled = true
				c.Server.H2C.MaxConcurrentStreams = 0
			},
			wantErr: "server.h2c.max_concurrent_streams",
		},
		{
			name: "h2c oversized read frame",
			mutate: func(c *Config) {
				c.Server.H2C.Enabled = true
				c.Server.H2C.MaxReadFrameSize = 16 * 1024 * 1024
			},
			wantErr: "server.h2c.max_read_frame_size",
		},
		{
			name: "invalid auth abuse threshold too small",
			mutate: func(c *Config) {
				c.APIKeyAuth.InvalidAbuse.Threshold = 9
			},
			wantErr: "api_key_auth_cache.invalid_abuse.threshold",
		},
		{
			name: "invalid auth abuse capacity too small",
			mutate: func(c *Config) {
				c.APIKeyAuth.InvalidAbuse.Capacity = 255
			},
			wantErr: "api_key_auth_cache.invalid_abuse.capacity",
		},
		{
			name:    "gateway text body exceeds media body",
			mutate:  func(c *Config) { c.Gateway.TextMaxBodySize = c.Gateway.MaxBodySize + 1 },
			wantErr: "gateway.text_max_body_size",
		},
		{
			name:    "gateway request body memory budget negative",
			mutate:  func(c *Config) { c.Gateway.RequestBodyMemoryBudgetBytes = -1 },
			wantErr: "gateway.request_body_memory_budget_bytes",
		},
		{
			name:    "gateway request body read timeout negative",
			mutate:  func(c *Config) { c.Gateway.RequestBodyReadTimeoutSeconds = -1 },
			wantErr: "gateway.request_body_read_timeout_seconds",
		},
		{
			name:    "gateway request body read timeout too large",
			mutate:  func(c *Config) { c.Gateway.RequestBodyReadTimeoutSeconds = 3601 },
			wantErr: "gateway.request_body_read_timeout_seconds",
		},
		{
			name:    "gateway downstream write timeout negative",
			mutate:  func(c *Config) { c.Gateway.DownstreamWriteTimeoutSeconds = -1 },
			wantErr: "gateway.downstream_write_timeout_seconds",
		},
		{
			name:    "gateway downstream write timeout too large",
			mutate:  func(c *Config) { c.Gateway.DownstreamWriteTimeoutSeconds = 3601 },
			wantErr: "gateway.downstream_write_timeout_seconds",
		},
		{
			name:    "gateway sse queue max bytes negative",
			mutate:  func(c *Config) { c.Gateway.SSEQueueMaxBytes = -1 },
			wantErr: "gateway.sse_queue_max_bytes",
		},
		{
			name:    "gateway sse event max bytes negative",
			mutate:  func(c *Config) { c.Gateway.SSEEventMaxBytes = -1 },
			wantErr: "sse_event_max_bytes",
		},
		{
			name:    "gateway sse event max lines negative",
			mutate:  func(c *Config) { c.Gateway.SSEEventMaxLines = -1 },
			wantErr: "sse_event_max_lines",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			viper.Reset()
			t.Setenv("JWT_SECRET", "test-secret-for-unit-tests-only-1234567890")
			t.Setenv("TOTP_ENCRYPTION_KEY", "test-totp-key-for-unit-tests-1234567890")
			cfg, err := Load()
			require.NoError(t, err)
			tc.mutate(cfg)
			err = cfg.Validate()
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestValidateGatewayRequestBodyReadTimeoutBoundaries(t *testing.T) {
	for _, secs := range []int{0, 3600} {
		viper.Reset()
		t.Setenv("JWT_SECRET", "test-secret-for-unit-tests-only-1234567890")
		t.Setenv("TOTP_ENCRYPTION_KEY", "test-totp-key-for-unit-tests-only-1234567890")
		cfg, err := Load()
		require.NoError(t, err)
		cfg.Gateway.RequestBodyReadTimeoutSeconds = secs
		cfg.Gateway.DownstreamWriteTimeoutSeconds = secs
		cfg.Gateway.RequestBodyMemoryBudgetBytes = 0
		cfg.Gateway.SSEQueueMaxBytes = 0
		cfg.Gateway.SSEEventMaxBytes = 0
		cfg.Gateway.SSEEventMaxLines = 0
		require.NoError(t, cfg.Validate(), "seconds=%d", secs)
	}
}
