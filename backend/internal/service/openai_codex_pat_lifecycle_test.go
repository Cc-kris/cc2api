package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A PAT account has no refresh token. Even with an expired expires_at it must
// return its stored access token and must not reach the missing-refresh-token
// disable path. The provider has nil repo and cache, so any attempt to refresh
// or disable would fail the test.
func TestOpenAITokenProviderPATReturnsStoredTokenWithoutRefreshOrDisable(t *testing.T) {
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	account := &Account{
		ID:       7,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			openAIAuthModeCredentialKey: OpenAIAuthModePersonalAccessToken,
			"access_token":              "  at-stored  ",
			"expires_at":                past,
		},
	}
	provider := &OpenAITokenProvider{}

	token, err := provider.GetAccessToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "at-stored", token)
}

func TestOpenAITokenProviderPATMissingAccessTokenFailsWithoutDisable(t *testing.T) {
	account := &Account{
		ID:          8,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{openAIAuthModeCredentialKey: OpenAIAuthModePersonalAccessToken},
	}
	provider := &OpenAITokenProvider{}

	token, err := provider.GetAccessToken(context.Background(), account)
	require.Error(t, err)
	require.Empty(t, token)
}
