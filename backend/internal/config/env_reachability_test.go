// Package config_test drives the configuration loader from outside the package
// so this card can also assert on the startup diagnostic that consumes the
// decoded image_storage config (service.ProvideImageStorageSettingService).
package config_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// imageStorageEnvKeys is every IMAGE_STORAGE_* variable the loader understands.
// Tests clear them first so a developer's real shell environment can never
// change the expected decode result.
var imageStorageEnvKeys = []string{
	"IMAGE_STORAGE_ENABLED",
	"IMAGE_STORAGE_ENDPOINT",
	"IMAGE_STORAGE_REGION",
	"IMAGE_STORAGE_BUCKET",
	"IMAGE_STORAGE_ACCESS_KEY_ID",
	"IMAGE_STORAGE_SECRET_ACCESS_KEY",
	"IMAGE_STORAGE_PREFIX",
	"IMAGE_STORAGE_FORCE_PATH_STYLE",
	"IMAGE_STORAGE_PUBLIC_BASE_URL",
	"IMAGE_STORAGE_PRESIGN_EXPIRY_HOURS",
	"IMAGE_STORAGE_MAX_DOWNLOAD_BYTES",
}

// unsetEnv removes key for the duration of the test and restores the original
// value (if any) afterwards. t.Setenv registers that restore; the immediate
// os.Unsetenv then makes the variable genuinely absent, so viper falls back to
// the registered defaults instead of decoding an empty string as zero.
func unsetEnv(t *testing.T, key string) {
	t.Helper()
	if value, ok := os.LookupEnv(key); ok {
		t.Setenv(key, value)
		require.NoError(t, os.Unsetenv(key))
	}
}

// resetConfigEnv isolates a Load() call from the host environment and from
// viper state left behind by previous tests.
func resetConfigEnv(t *testing.T) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	for _, key := range imageStorageEnvKeys {
		unsetEnv(t, key)
	}
	unsetEnv(t, "CONFIG_FILE")
	unsetEnv(t, "DATA_DIR")
	t.Setenv("JWT_SECRET", strings.Repeat("x", 32))
}

// TestImageStorageReachabilityYAMLAndEnvParity loads the same image storage
// settings once from config.yaml only and once from IMAGE_STORAGE_* variables
// only. Both sources must decode to the same struct and both must activate the
// feature: an env-driven deployment (docker-compose) has no image_storage
// section in config.yaml at all.
func TestImageStorageReachabilityYAMLAndEnvParity(t *testing.T) {
	const yamlConfig = `jwt:
  secret: xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
image_storage:
  enabled: true
  endpoint: https://account.ac66.example.test
  region: auto
  bucket: ac66-bucket
  access_key_id: ac66-access-key
  secret_access_key: ac66-secret-key
  prefix: ac66/
  force_path_style: true
  public_base_url: https://cdn.ac66.example.test
  presign_expiry_hours: 12
  max_download_bytes: 2097152
`
	resetConfigEnv(t)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(yamlConfig), 0o600))
	t.Setenv("CONFIG_FILE", configPath)
	t.Setenv("JWT_SECRET", "")

	yamlCfg, err := config.Load()
	require.NoError(t, err)

	resetConfigEnv(t)
	t.Setenv("IMAGE_STORAGE_ENABLED", "true")
	t.Setenv("IMAGE_STORAGE_ENDPOINT", "https://account.ac66.example.test")
	t.Setenv("IMAGE_STORAGE_REGION", "auto")
	t.Setenv("IMAGE_STORAGE_BUCKET", "ac66-bucket")
	t.Setenv("IMAGE_STORAGE_ACCESS_KEY_ID", "ac66-access-key")
	t.Setenv("IMAGE_STORAGE_SECRET_ACCESS_KEY", "ac66-secret-key")
	t.Setenv("IMAGE_STORAGE_PREFIX", "ac66/")
	t.Setenv("IMAGE_STORAGE_FORCE_PATH_STYLE", "true")
	t.Setenv("IMAGE_STORAGE_PUBLIC_BASE_URL", "https://cdn.ac66.example.test")
	t.Setenv("IMAGE_STORAGE_PRESIGN_EXPIRY_HOURS", "12")
	t.Setenv("IMAGE_STORAGE_MAX_DOWNLOAD_BYTES", "2097152")

	envCfg, err := config.Load()
	require.NoError(t, err)

	require.Equal(t, yamlCfg.ImageStorage, envCfg.ImageStorage,
		"YAML-only and env-only image storage configs must decode identically")
	require.True(t, yamlCfg.ImageStorage.Active())
	require.True(t, envCfg.ImageStorage.Active())
	require.Equal(t, yamlCfg.ImageStorage.Active(), envCfg.ImageStorage.Active())
	require.Empty(t, envCfg.ImageStorage.MissingCredentialKeys())
}

// TestImageStorageEnvOnlyCredentialsRetained asserts the credentials supplied
// purely through IMAGE_STORAGE_* actually land in the in-memory config. This is
// the exact regression the zero-valued defaults in setDefaults guard against:
// viper silently drops keys absent from AllKeys().
func TestImageStorageEnvOnlyCredentialsRetained(t *testing.T) {
	const (
		accessKey = "ac66-env-access-key"
		secretKey = "ac66-env-secret-key"
	)
	resetConfigEnv(t)
	t.Setenv("IMAGE_STORAGE_ENABLED", "true")
	t.Setenv("IMAGE_STORAGE_BUCKET", "ac66-bucket")
	t.Setenv("IMAGE_STORAGE_ACCESS_KEY_ID", accessKey)
	t.Setenv("IMAGE_STORAGE_SECRET_ACCESS_KEY", secretKey)

	cfg, err := config.Load()
	require.NoError(t, err)

	require.Equal(t, accessKey, cfg.ImageStorage.AccessKeyID)
	require.Equal(t, secretKey, cfg.ImageStorage.SecretAccessKey)
	require.Equal(t, "ac66-bucket", cfg.ImageStorage.Bucket)
	require.True(t, cfg.ImageStorage.IsConfigured())
	require.True(t, cfg.ImageStorage.Active())
	require.Empty(t, cfg.ImageStorage.MissingCredentialKeys())
}

// TestImageStorageMissingKeyDiagnosticOmitsSecretValues captures the real
// startup warning emitted by service.ProvideImageStorageSettingService. The
// log may name the missing key, but must never echo a credential value.
func TestImageStorageMissingKeyDiagnosticOmitsSecretValues(t *testing.T) {
	const secretKey = "ac66-secret-must-not-appear-in-logs"
	resetConfigEnv(t)
	t.Setenv("IMAGE_STORAGE_ENABLED", "true")
	t.Setenv("IMAGE_STORAGE_BUCKET", "ac66-bucket")
	t.Setenv("IMAGE_STORAGE_SECRET_ACCESS_KEY", secretKey)
	// access_key_id intentionally absent -> Enabled but not Active.

	cfg, err := config.Load()
	require.NoError(t, err)
	require.True(t, cfg.ImageStorage.Enabled)
	require.False(t, cfg.ImageStorage.Active())
	require.Equal(t, []string{"image_storage.access_key_id"}, cfg.ImageStorage.MissingCredentialKeys())

	sink := captureLogger(t)
	service.ProvideImageStorageSettingService(nil, nil, nil, nil, cfg)

	events := sink.snapshot()
	require.Len(t, events, 1, "expected exactly one startup diagnostic")
	event := events[0]
	require.Contains(t, event.Message, "not fully configured")
	require.Equal(t, []string{"image_storage.access_key_id"}, stringSliceField(t, event.Fields, "missing_keys"))

	// The diagnostic is a key list only. Neither the message nor any field may
	// carry the secret value that is present in the in-memory config.
	require.NotContains(t, event.Message, secretKey)
	for name, value := range event.Fields {
		require.NotContains(t, fmt.Sprint(value), secretKey,
			"log field %q leaked the image storage secret", name)
	}
}

// TestImageStorageStickyEscapeDefault documents the sticky-escape sub-case of
// V07-AC66. This fork has not ported the upstream sticky health escape, so
// there is no real function to exercise.
//
// Evidence: GatewayConfig jumps from openai_ws (config.go:841) straight to
// openai_http2 (config.go:843) with no OpenAIScheduler section, and
// "openai_scheduler" has zero occurrences in config.go. The upstream feature
// landed in 415d08f25 and 37db8d031, neither an ancestor of this branch
// (git merge-base --is-ancestor returns false).
func TestImageStorageStickyEscapeDefault(t *testing.T) {
	t.Skip("gateway.openai_scheduler.sticky_escape_enabled is absent on this branch (config.go:841-843; grep openai_scheduler -> 0)")
}

// captureLogger installs an in-memory sink on the package logger and restores
// the sink when the test ends.
func captureLogger(t *testing.T) *captureSink {
	t.Helper()
	require.NoError(t, logger.Init(logger.InitOptions{
		Level:       "debug",
		Format:      "json",
		ServiceName: "sub2api",
		Environment: "test",
		Output:      logger.OutputOptions{ToStdout: true, ToFile: false},
		Sampling:    logger.SamplingOptions{Enabled: false},
	}))
	sink := &captureSink{}
	logger.SetSink(sink)
	t.Cleanup(func() { logger.SetSink(nil) })
	return sink
}

type captureSink struct {
	mu     sync.Mutex
	events []*logger.LogEvent
}

func (s *captureSink) WriteLogEvent(event *logger.LogEvent) {
	if event == nil {
		return
	}
	cloned := *event
	if event.Fields != nil {
		cloned.Fields = make(map[string]any, len(event.Fields))
		for key, value := range event.Fields {
			cloned.Fields[key] = value
		}
	}
	s.mu.Lock()
	s.events = append(s.events, &cloned)
	s.mu.Unlock()
}

func (s *captureSink) snapshot() []*logger.LogEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*logger.LogEvent(nil), s.events...)
}

// stringSliceField reads a zap.Strings field back from the map encoder, which
// stores it as []any rather than []string.
func stringSliceField(t *testing.T, fields map[string]any, key string) []string {
	t.Helper()
	switch value := fields[key].(type) {
	case []string:
		return value
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			out = append(out, fmt.Sprint(item))
		}
		return out
	default:
		t.Fatalf("field %q has unexpected type %T", key, fields[key])
		return nil
	}
}
