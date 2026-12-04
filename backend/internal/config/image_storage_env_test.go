package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestImageStorageDefaults(t *testing.T) {
	resetViperWithJWTSecret(t)

	cfg, err := Load()
	require.NoError(t, err)

	storage := cfg.ImageStorage
	require.False(t, storage.Enabled)
	require.Equal(t, "auto", storage.Region)
	require.Equal(t, "images/", storage.Prefix)
	require.False(t, storage.ForcePathStyle)
	require.Equal(t, 24, storage.PresignExpiry)
	require.Equal(t, int64(33554432), storage.MaxDownloadByte)
	require.False(t, storage.Active())
	require.Equal(t, []string{
		"image_storage.bucket",
		"image_storage.access_key_id",
		"image_storage.secret_access_key",
	}, storage.MissingCredentialKeys())
}

// TestImageStorageEnvironmentEquivalence proves every image_storage key is
// reachable purely from IMAGE_STORAGE_* environment variables — the deployment
// mode used by docker-compose, where no image_storage section exists in
// config.yaml. Without zero-valued SetDefault registrations viper would drop
// these keys and silently disable async image tasks.
func TestImageStorageEnvironmentEquivalence(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("IMAGE_STORAGE_ENABLED", "true")
	t.Setenv("IMAGE_STORAGE_ENDPOINT", "https://account.r2.cloudflarestorage.com")
	t.Setenv("IMAGE_STORAGE_REGION", "auto")
	t.Setenv("IMAGE_STORAGE_BUCKET", "generated-images")
	t.Setenv("IMAGE_STORAGE_ACCESS_KEY_ID", "access-key-from-env")
	t.Setenv("IMAGE_STORAGE_SECRET_ACCESS_KEY", "secret-key-from-env")
	t.Setenv("IMAGE_STORAGE_PREFIX", "async/")
	t.Setenv("IMAGE_STORAGE_FORCE_PATH_STYLE", "true")
	t.Setenv("IMAGE_STORAGE_PUBLIC_BASE_URL", "https://img.example.test")
	t.Setenv("IMAGE_STORAGE_PRESIGN_EXPIRY_HOURS", "6")
	t.Setenv("IMAGE_STORAGE_MAX_DOWNLOAD_BYTES", "1048576")

	cfg, err := Load()
	require.NoError(t, err)

	storage := cfg.ImageStorage
	require.True(t, storage.Enabled)
	require.Equal(t, "https://account.r2.cloudflarestorage.com", storage.Endpoint)
	require.Equal(t, "auto", storage.Region)
	require.Equal(t, "generated-images", storage.Bucket)
	require.Equal(t, "access-key-from-env", storage.AccessKeyID)
	require.Equal(t, "secret-key-from-env", storage.SecretAccessKey)
	require.Equal(t, "async/", storage.Prefix)
	require.True(t, storage.ForcePathStyle)
	require.Equal(t, "https://img.example.test", storage.PublicBaseURL)
	require.Equal(t, 6, storage.PresignExpiry)
	require.Equal(t, int64(1048576), storage.MaxDownloadByte)
	require.True(t, storage.Active())
	require.Empty(t, storage.MissingCredentialKeys())
}

// TestImageStorageEnabledWithoutCredentials verifies the enable switch alone
// does not activate the feature, and that the startup warning names exactly the
// missing keys without revealing any values.
func TestImageStorageEnabledWithoutCredentials(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("IMAGE_STORAGE_ENABLED", "true")
	t.Setenv("IMAGE_STORAGE_BUCKET", "generated-images")

	cfg, err := Load()
	require.NoError(t, err)

	storage := cfg.ImageStorage
	require.True(t, storage.Enabled)
	require.False(t, storage.Active(), "credentials are required to activate the feature")
	require.Equal(t, []string{
		"image_storage.access_key_id",
		"image_storage.secret_access_key",
	}, storage.MissingCredentialKeys())
}

// TestImageStorageYAMLAndEnvironmentEquivalence loads the same image_storage
// settings once from YAML and once purely from IMAGE_STORAGE_* environment
// variables, then requires identical decode results.
func TestImageStorageYAMLAndEnvironmentEquivalence(t *testing.T) {
	const yaml = `jwt:
  secret: xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
image_storage:
  enabled: true
  endpoint: https://account.r2.cloudflarestorage.com
  region: auto
  bucket: generated-images
  access_key_id: access-key
  secret_access_key: secret-key
  prefix: async/
  force_path_style: true
  public_base_url: https://img.example.test
  presign_expiry_hours: 6
  max_download_bytes: 1048576
`
	resetViperWithJWTSecret(t)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(yaml), 0o600))
	t.Setenv("CONFIG_FILE", configPath)
	t.Setenv("JWT_SECRET", "")

	yamlCfg, err := Load()
	require.NoError(t, err)

	resetViperWithJWTSecret(t)
	t.Setenv("IMAGE_STORAGE_ENABLED", "true")
	t.Setenv("IMAGE_STORAGE_ENDPOINT", "https://account.r2.cloudflarestorage.com")
	t.Setenv("IMAGE_STORAGE_REGION", "auto")
	t.Setenv("IMAGE_STORAGE_BUCKET", "generated-images")
	t.Setenv("IMAGE_STORAGE_ACCESS_KEY_ID", "access-key")
	t.Setenv("IMAGE_STORAGE_SECRET_ACCESS_KEY", "secret-key")
	t.Setenv("IMAGE_STORAGE_PREFIX", "async/")
	t.Setenv("IMAGE_STORAGE_FORCE_PATH_STYLE", "true")
	t.Setenv("IMAGE_STORAGE_PUBLIC_BASE_URL", "https://img.example.test")
	t.Setenv("IMAGE_STORAGE_PRESIGN_EXPIRY_HOURS", "6")
	t.Setenv("IMAGE_STORAGE_MAX_DOWNLOAD_BYTES", "1048576")

	envCfg, err := Load()
	require.NoError(t, err)

	require.Equal(t, yamlCfg.ImageStorage, envCfg.ImageStorage)
	require.True(t, envCfg.ImageStorage.Active())
}

// TestImageStorageEnvReachabilityGuard is the focused reflection guard for the
// env-only configuration bug: every image_storage key must have a registered
// default, otherwise viper.Unmarshal drops it and an env-driven deployment
// silently disables async image tasks.
func TestImageStorageEnvReachabilityGuard(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	setDefaults()

	registered := map[string]struct{}{}
	for _, key := range viper.AllKeys() {
		registered[key] = struct{}{}
	}

	var missing []string
	var walk func(reflect.Type, string)
	walk = func(rt reflect.Type, prefix string) {
		for i := 0; i < rt.NumField(); i++ {
			field := rt.Field(i)
			if field.PkgPath != "" {
				continue
			}
			name, _, _ := strings.Cut(field.Tag.Get("mapstructure"), ",")
			if name == "" || name == "-" {
				continue
			}
			key := name
			if prefix != "" {
				key = prefix + "." + name
			}
			ft := field.Type
			for ft.Kind() == reflect.Ptr {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				walk(ft, key)
				continue
			}
			if _, ok := registered[key]; !ok {
				missing = append(missing, key)
			}
		}
	}
	walk(structTypeOfImageStorage(t), "image_storage")

	require.Empty(t, missing, "image_storage keys have no registered default: %v", missing)
}

func structTypeOfImageStorage(t *testing.T) reflect.Type {
	t.Helper()
	field, ok := reflect.TypeOf(Config{}).FieldByName("ImageStorage")
	require.True(t, ok)
	return field.Type
}
