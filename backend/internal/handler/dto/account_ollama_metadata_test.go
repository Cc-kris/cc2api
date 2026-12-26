package dto

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountOllamaMetadataResponse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		account    service.Account
		eligible   bool
		configured bool
	}{
		{
			name: "full official account",
			account: service.Account{Platform: service.PlatformKimi, Type: service.AccountTypeAPIKey, Credentials: map[string]any{
				"base_url": "https://ollama.com/v1", "api_key": "synthetic-key", "session_cookie": "session=synthetic",
			}},
			eligible: true, configured: true,
		},
		{
			name: "lite metadata",
			account: service.Account{Platform: service.PlatformOllama, Type: service.AccountTypeAPIKey,
				OllamaCloudUsageEligible: true, OllamaCloudSessionConfigured: true},
			eligible: true, configured: true,
		},
		{
			name: "full credentials override stale flags",
			account: service.Account{Platform: service.PlatformKimi, Type: service.AccountTypeAPIKey,
				OllamaCloudUsageEligible: true, OllamaCloudSessionConfigured: true,
				Credentials: map[string]any{"base_url": "https://ollama.com.example", "session_cookie": "\t\n　"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			full := AccountFromServiceShallow(&tc.account)
			lite := AccountListItemFromService(&tc.account)
			require.Equal(t, tc.eligible, full.OllamaCloudUsageEligible)
			require.Equal(t, tc.configured, full.OllamaCloudSessionConfigured)
			require.Equal(t, tc.eligible, lite.OllamaCloudUsageEligible)
			require.Equal(t, tc.configured, lite.OllamaCloudSessionConfigured)
			body, err := json.Marshal(lite)
			require.NoError(t, err)
			require.NotContains(t, string(body), `"credentials"`)
			require.NotContains(t, string(body), "synthetic-key")
			require.NotContains(t, string(body), "session=synthetic")
		})
	}
}
