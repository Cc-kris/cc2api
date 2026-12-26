package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDeepSeekUnmappedModelAllowlist(t *testing.T) {
	t.Parallel()

	account := &Account{
		Platform: PlatformDeepSeek,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "sk-test",
		},
	}

	for _, model := range []string{
		"deepseek-flash",
		"deepseek-v4-pro",
		"deepseek-v4-flash",
		"deepseek-flash[1m]",
		"DeepSeek-V4-Pro",
	} {
		require.True(t, account.IsModelSupported(model), "official model %q must pass", model)
	}

	for _, model := range []string{
		"deepseek-chat-unknown",
		"gpt-4o",
		"deepseek-v9",
	} {
		require.False(t, account.IsModelSupported(model), "unlisted model %q must be rejected", model)
	}
}

func TestDeepSeekMappedModelIgnoresOfficialAllowlist(t *testing.T) {
	t.Parallel()

	account := &Account{
		Platform: PlatformDeepSeek,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "sk-test",
			"model_mapping": map[string]any{
				"my-alias": "deepseek-flash",
			},
		},
	}

	require.True(t, account.IsModelSupported("my-alias"))
}
