//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// transientFixtureCredentials mixes transient login inputs (which must never be
// stored) with operational keys (which must survive) for every naming variant
// the shared sanitizer promises to catch.
func transientFixtureCredentials() map[string]any {
	return map[string]any{
		"cookie":             "fixture-cookie",
		"Cookie":             "fixture-cookie-upper",
		"cookies":            "fixture-cookies",
		"password":           "fixture-password",
		"clearTextPassword":  "fixture-password-camel",
		"cleartextpassword":  "fixture-password-lower",
		" Password ":         "fixture-password-padded",
		"sso":                "fixture-sso",
		"sso-rw":             "fixture-sso-rw",
		"sso_rw":             "fixture-sso-rw-underscore",
		"sso_token":          "fixture-sso-token",
		"sso_tokenS":         "fixture-sso-tokens",
		"sso_cookie":         "fixture-sso-cookie",
		"raw_sso":            "fixture-raw-sso",
		"SSO":                "fixture-sso-upper",
		"access_token":       "fixture-access",
		"refresh_token":      "fixture-refresh",
		"base_url":           "https://cli-chat-proxy.grok.com/v1",
		"subscription_tier":  "pro",
		"_token_version":     float64(1730000000000),
		"api_key":            "fixture-api-key",
		"expires_at":         "2030-01-01T00:00:00Z",
		"header_overrides":   map[string]any{"x-app": "cli"},
		"entitlement_status": "active",
	}
}

func transientFixtureSurvivors() map[string]any {
	return map[string]any{
		"access_token":       "fixture-access",
		"refresh_token":      "fixture-refresh",
		"base_url":           "https://cli-chat-proxy.grok.com/v1",
		"subscription_tier":  "pro",
		"_token_version":     float64(1730000000000),
		"api_key":            "fixture-api-key",
		"expires_at":         "2030-01-01T00:00:00Z",
		"header_overrides":   map[string]any{"x-app": "cli"},
		"entitlement_status": "active",
	}
}

// TestSanitizeStoredCredentialsStripsTransientInputsForEveryPlatform pins the
// platform-agnostic scope of the shared sanitizer: identical input is cleaned
// the same way whether the account is Grok, another provider, or has no
// platform at all (batch imports and bulk edits leave it empty).
func TestSanitizeStoredCredentialsStripsTransientInputsForEveryPlatform(t *testing.T) {
	platforms := []string{
		"",
		PlatformGrok,
		PlatformOpenAI,
		PlatformAnthropic,
		PlatformGemini,
		PlatformAntigravity,
		"unknown-provider",
	}
	for _, platform := range platforms {
		t.Run("platform="+platform, func(t *testing.T) {
			input := transientFixtureCredentials()
			out := SanitizeStoredCredentials(input)

			require.Equal(t, transientFixtureSurvivors(), out, "platform %q", platform)
			// The caller's map is never mutated.
			require.Len(t, input, len(transientFixtureCredentials()))
			require.Equal(t, "fixture-cookie", input["cookie"])
		})
	}
}

func TestSanitizeStoredCredentialsKeepsCleanMapUntouched(t *testing.T) {
	input := map[string]any{"access_token": "a", "base_url": "https://cli-chat-proxy.grok.com/v1"}
	out := SanitizeStoredCredentials(input)
	require.Equal(t, input, out)
}

func TestIsTransientLoginCredentialKeyCoversPasswordAndCookieVariants(t *testing.T) {
	transient := []string{
		"cookie", "COOKIE", "Cookie", " cookies ", "cookies",
		"password", "Password", " password ", "clearTextPassword", "cleartextpassword", "CLEARTEXTPASSWORD",
		"sso", "SSO", "sso-rw", "sso_rw", "sso_token", "sso_tokens", "sso_cookie", "raw_sso",
	}
	for _, key := range transient {
		require.True(t, IsTransientLoginCredentialKey(key), "key %q must be transient", key)
	}
	kept := []string{
		"access_token", "refresh_token", "id_token", "api_key", "session_key",
		"base_url", "expires_at", "header_overrides", "subscription_tier", "",
	}
	for _, key := range kept {
		require.False(t, IsTransientLoginCredentialKey(key), "key %q must be stored", key)
	}
}

type transientSanitizeCreateRepo struct {
	*accountRepoStubForBulkUpdate
	created []Account
}

func (r *transientSanitizeCreateRepo) Create(_ context.Context, account *Account) error {
	if account == nil {
		return ErrAccountNilInput
	}
	r.created = append(r.created, *account)
	return nil
}

// TestCreateAccountSanitizesTransientCredentialsWithoutPlatform covers the
// create path for an account whose platform is empty: the persisted row must
// not carry a cookie, password or SSO token.
func TestCreateAccountSanitizesTransientCredentialsWithoutPlatform(t *testing.T) {
	repo := &transientSanitizeCreateRepo{accountRepoStubForBulkUpdate: &accountRepoStubForBulkUpdate{}}
	svc := &adminServiceImpl{accountRepo: repo}

	account, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
		Name:                 "fixture-account",
		Platform:             "",
		Type:                 AccountTypeAPIKey,
		SkipDefaultGroupBind: true,
		Credentials: map[string]any{
			"cookie":            "fixture-cookie",
			"password":          "fixture-password",
			"sso":               "fixture-sso",
			"clearTextPassword": "fixture-password-camel",
			"api_key":           "fixture-api-key",
		},
	})
	require.NoError(t, err)
	require.Len(t, repo.created, 1)

	want := map[string]any{"api_key": "fixture-api-key"}
	require.Equal(t, want, repo.created[0].Credentials)
	require.Equal(t, want, account.Credentials)
	require.NotContains(t, repo.created[0].Credentials, "cookie")
	require.NotContains(t, repo.created[0].Credentials, "password")
	require.NotContains(t, repo.created[0].Credentials, "sso")
}
