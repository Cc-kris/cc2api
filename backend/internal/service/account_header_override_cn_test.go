//go:build unit

package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestApplyHeaderOverrides_CNProviderAPIKey covers AC46 for a DeepSeek API-key
// account: a forbidden Authorization override is rejected, and a custom header
// override is applied.
func TestApplyHeaderOverrides_CNProviderAPIKey(t *testing.T) {
	account := headerOverrideTestAccount(PlatformDeepSeek, AccountTypeAPIKey, map[string]any{
		credKeyHeaderOverrideEnabled: true,
		credKeyHeaderOverrides: map[string]any{
			"Authorization": "Bearer hacked",
			"X-Custom":      "custom-value",
		},
	})

	h := http.Header{}
	h.Set("Authorization", "Bearer real-key")
	account.ApplyHeaderOverrides(h)

	require.Equal(t, "Bearer real-key", h.Get("Authorization"))
	// Overrides are stored under the lowercase normalized name, so the raw
	// map key is checked. h.Get would canonicalize to X-Custom and miss it.
	require.Equal(t, []string{"custom-value"}, h["x-custom"]) //nolint:staticcheck // SA1008: the raw lowercase key is the assertion; Header.Get would canonicalize to X-Custom and miss it.
}

// TestApplyHeaderOverrides_CNProviderOAuthIgnored keeps OAuth accounts of
// domestic providers out of the override path, matching the API-key-only rule.
func TestApplyHeaderOverrides_CNProviderOAuthIgnored(t *testing.T) {
	for _, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		account := headerOverrideTestAccount(platform, AccountTypeOAuth, map[string]any{
			credKeyHeaderOverrideEnabled: true,
			credKeyHeaderOverrides:       map[string]any{"X-Custom": "custom-value"},
		})
		h := http.Header{}
		account.ApplyHeaderOverrides(h)
		require.Empty(t, h.Get("X-Custom"), platform)
	}
}
