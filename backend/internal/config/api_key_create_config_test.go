package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAPIKeyCreateConfigDefaultsAndValidation(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		cfg, err := Load()
		require.NoError(t, err)
		require.Equal(t, 200, cfg.APIKeyCreate.MaxActivePerUser)
		require.Equal(t, 60, cfg.APIKeyCreate.MaxPerUserPerHour)
	})

	t.Run("zero disables limits", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("API_KEY_CREATE_MAX_ACTIVE_PER_USER", "0")
		t.Setenv("API_KEY_CREATE_MAX_PER_USER_PER_HOUR", "0")
		cfg, err := Load()
		require.NoError(t, err)
		require.Equal(t, 0, cfg.APIKeyCreate.MaxActivePerUser)
		require.Equal(t, 0, cfg.APIKeyCreate.MaxPerUserPerHour)
	})

	t.Run("negative max_active_per_user rejected", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("API_KEY_CREATE_MAX_ACTIVE_PER_USER", "-1")
		_, err := Load()
		require.ErrorContains(t, err, "api_key_create.max_active_per_user must be non-negative")
	})

	t.Run("negative max_per_user_per_hour rejected", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("API_KEY_CREATE_MAX_PER_USER_PER_HOUR", "-1")
		_, err := Load()
		require.ErrorContains(t, err, "api_key_create.max_per_user_per_hour must be non-negative")
	})
}
