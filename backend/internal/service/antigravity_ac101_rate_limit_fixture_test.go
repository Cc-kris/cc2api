package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// ac101RateLimitBody builds a Google RPC 429 body that names the upstream model
// in ErrorInfo metadata and asks for a 10s retry, which is above the 7s
// threshold that triggers a model-level rate limit and account switch.
func ac101RateLimitBody(t *testing.T, upstreamModel string) []byte {
	t.Helper()
	body := map[string]any{
		"error": map[string]any{
			"code":    429,
			"status":  googleRPCStatusResourceExhausted,
			"message": "rate limited",
			"details": []any{
				map[string]any{
					"@type":    googleRPCTypeErrorInfo,
					"reason":   googleRPCReasonRateLimitExceeded,
					"metadata": map[string]any{"model": upstreamModel},
				},
				map[string]any{
					"@type":      googleRPCTypeRetryInfo,
					"retryDelay": "10s",
				},
			},
		},
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	return raw
}

func TestAntigravityAC101_Sonnet45WireNameRateKeyMatrix(t *testing.T) {
	account := &Account{
		ID:          101,
		Platform:    PlatformAntigravity,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "token", "project_id": "proj"},
	}

	cases := []struct {
		name     string
		wire     string
		thinking bool
		wantKey  string
	}{
		{"sonnet45_canonical", "claude-sonnet-4-5", false, "claude-sonnet-4-5"},
		{"sonnet45_canonical_thinking_field", "claude-sonnet-4-5", true, "claude-sonnet-4-5-thinking"},
		{"sonnet45_thinking_wire", "claude-sonnet-4-5-thinking", false, "claude-sonnet-4-5-thinking"},
		{"sonnet45_thinking_wire_thinking_field", "claude-sonnet-4-5-thinking", true, "claude-sonnet-4-5-thinking"},
		{"sonnet45_date_alias", "claude-sonnet-4-5-20250929", false, "claude-sonnet-4-5"},
		{"sonnet45_date_alias_thinking_field", "claude-sonnet-4-5-20250929", true, "claude-sonnet-4-5-thinking"},
		// Controls: Sonnet 4.6 must keep its own key, and Opus/Haiku keep their existing mappings.
		{"control_sonnet46", "claude-sonnet-4-6", false, "claude-sonnet-4-6"},
		{"control_opus46", "claude-opus-4-6", false, "claude-opus-4-6-thinking"},
		{"control_haiku45", "claude-haiku-4-5", false, "claude-sonnet-4-6"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &AntigravityGatewayService{}
			mapped := svc.getMappedModelForThinkingLevel(account, tc.wire, "")
			require.NotEmpty(t, mapped, "wire %q must be mapped", tc.wire)
			final := applyThinkingModelSuffix(mapped, tc.thinking)
			require.Equal(t, tc.wantKey, final)
			require.Equal(t, []string{tc.wantKey}, antigravityModelRateLimitKeys(account, final))
		})
	}

	t.Run("sonnet46_key_is_distinct_from_sonnet45_keys", func(t *testing.T) {
		svc := &AntigravityGatewayService{}
		sonnet46 := applyThinkingModelSuffix(svc.getMappedModelForThinkingLevel(account, "claude-sonnet-4-6", ""), false)
		for _, wire := range []string{"claude-sonnet-4-5", "claude-sonnet-4-5-thinking", "claude-sonnet-4-5-20250929"} {
			key := applyThinkingModelSuffix(svc.getMappedModelForThinkingLevel(account, wire, ""), wire == "claude-sonnet-4-5")
			require.NotEqual(t, sonnet46, key, "wire %q must not share the Sonnet 4.6 key", wire)
		}
	})
}
