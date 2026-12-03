package service

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func openAIAgentIdentityCompatAccount(mode any) *Account {
	return &Account{
		ID:       42,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"user_agent":    "codex_cli_rs/0.125.0",
			"access_token":  "must-not-appear",
			"refresh_token": "must-not-appear-either",
		},
		Extra: map[string]any{
			codexFingerprintModeExtraKey: mode,
			"openai_device_id":          "device-account-42",
			"openai_session_id":         "session-account-42",
		},
	}
}

// Test backward compatibility: old codex_identity_mode key with disabled value
func openAIAgentIdentityCompatAccountWithOldKey(mode any) *Account {
	return &Account{
		ID:       42,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"user_agent":    "codex_cli_rs/0.125.0",
			"access_token":  "must-not-appear",
			"refresh_token": "must-not-appear-either",
		},
		Extra: map[string]any{
			oldCodexIdentityModeExtraKey: mode,
			"openai_device_id":           "device-account-42",
			"openai_session_id":          "session-account-42",
		},
	}
}

func TestCodexFingerprintModeDefaultsToOff(t *testing.T) {
	tests := []struct {
		name string
		acct *Account
		want codexFingerprintMode
	}{
		{name: "nil account", acct: nil, want: codexFingerprintOff},
		{name: "missing extra", acct: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, want: codexFingerprintOff},
		{name: "invalid string", acct: openAIAgentIdentityCompatAccount("unknown"), want: codexFingerprintOff},
		{name: "non string", acct: openAIAgentIdentityCompatAccount(true), want: codexFingerprintOff},
		{name: "backward compat: old key disabled", acct: openAIAgentIdentityCompatAccountWithOldKey("disabled"), want: codexFingerprintOff},
		{name: "backward compat: old key device", acct: openAIAgentIdentityCompatAccountWithOldKey("device"), want: codexFingerprintDevice},
		{name: "backward compat: old key session", acct: openAIAgentIdentityCompatAccountWithOldKey("session"), want: codexFingerprintSession},
		{name: "backward compat: old key full", acct: openAIAgentIdentityCompatAccountWithOldKey("full"), want: codexFingerprintFull},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var extra map[string]any
			if tt.acct != nil {
				extra = tt.acct.Extra
			}
			got := codexFingerprintModeFromExtra(extra)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestCodexFingerprintModeRequiresSeed(t *testing.T) {
	tests := []struct {
		mode string
		want bool
	}{
		{"off", false},
		{"device", true},
		{"session", true},
		{"full", true},
		{"unknown", false},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			got := codexFingerprintModeRequiresSeed(codexFingerprintMode(tt.mode))
			require.Equal(t, tt.want, got)
		})
	}
}

func TestCodexFingerprintSeedGeneration(t *testing.T) {
	t.Run("new seed generates valid UUID", func(t *testing.T) {
		seed := newCodexFingerprintSeed()
		require.NotEmpty(t, seed)
		// Validate it's a valid UUID by trying to parse it
		parsed, err := uuid.Parse(seed)
		require.NoError(t, err)
		require.NotEqual(t, uuid.Nil, parsed)
	})

	t.Run("canonical seed validates", func(t *testing.T) {
		validSeed := "550e8400-e29b-41d4-a716-446655440000"
		got, ok := canonicalCodexFingerprintSeed(validSeed)
		require.True(t, ok)
		require.Equal(t, validSeed, got)
	})

	t.Run("canonical seed rejects invalid", func(t *testing.T) {
		tests := []any{
			"not-a-uuid",
			"550e8400-e29b-41d4-a716-",
			123,
			true,
			nil,
		}
		for _, invalid := range tests {
			_, ok := canonicalCodexFingerprintSeed(invalid)
			require.False(t, ok)
		}
	})
}

func TestStripCodexFingerprintSeed(t *testing.T) {
	extra := map[string]any{
		"codex_fingerprint_mode": "device",
		"codex_fingerprint_seed": "550e8400-e29b-41d4-a716-446655440000",
		"other_key":              "value",
	}
	stripped := stripCodexFingerprintSeed(extra)
	require.Equal(t, "device", stripped["codex_fingerprint_mode"])
	require.Equal(t, "value", stripped["other_key"])
	require.NotContains(t, stripped, "codex_fingerprint_seed")
	// Original should be unchanged
	require.Contains(t, extra, "codex_fingerprint_seed")
}
