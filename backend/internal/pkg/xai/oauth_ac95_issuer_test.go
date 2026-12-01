//go:build unit

package xai

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// V06-AC95 (OAuth issuer): the issuer/discovery pair is fixed and the
// authorize/token endpoints are derived from it. Pinning the literal strings
// keeps a future refactor from quietly pointing the Grok CLI flow at another
// host, which would also move where the one-time OAuth session is redeemed.
func TestAC95OAuthIssuerIsFixedAndEndpointsDeriveFromIt(t *testing.T) {
	require.Equal(t, "https://auth.x.ai", OAuthIssuer)
	require.Equal(t, "https://auth.x.ai/.well-known/openid-configuration", DiscoveryURL)
	require.Equal(t, "https://auth.x.ai/oauth2/authorize", DefaultAuthorizeURL)
	require.Equal(t, "https://auth.x.ai/oauth2/token", DefaultTokenURL)

	issuer, err := url.Parse(OAuthIssuer)
	require.NoError(t, err)
	require.Equal(t, "https", issuer.Scheme)
	require.Equal(t, "auth.x.ai", issuer.Host)
	require.Empty(t, issuer.RawQuery)
	require.Empty(t, issuer.Fragment)
	require.Nil(t, issuer.User)

	for _, endpoint := range []string{DiscoveryURL, DefaultAuthorizeURL, DefaultTokenURL} {
		require.True(t, strings.HasPrefix(endpoint, OAuthIssuer+"/"), "endpoint %q must hang off the issuer", endpoint)
	}
}

// Without an override, every accessor resolves straight to the issuer-derived
// default — no second host and no decorated path can sneak in at runtime.
func TestAC95OAuthEndpointsDefaultToIssuerWhenUnset(t *testing.T) {
	t.Setenv(EnvAuthorizeURL, "")
	t.Setenv(EnvTokenURL, "")

	require.Equal(t, DefaultAuthorizeURL, EffectiveAuthorizeURL())
	authorizeURL, err := ValidatedAuthorizeURL()
	require.NoError(t, err)
	require.Equal(t, DefaultAuthorizeURL, authorizeURL)

	require.Equal(t, DefaultTokenURL, EffectiveTokenURL())
	tokenURL, err := ValidatedTokenURL()
	require.NoError(t, err)
	require.Equal(t, DefaultTokenURL, tokenURL)

	authURL, err := BuildAuthorizationURL("fixture-state", "fixture-challenge", "http://127.0.0.1:56121/callback", "fixture-nonce")
	require.NoError(t, err)
	parsed, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "https", parsed.Scheme)
	require.Equal(t, "auth.x.ai", parsed.Host)
	require.Equal(t, "/oauth2/authorize", parsed.Path)
	require.Equal(t, "fixture-state", parsed.Query().Get("state"))
}

// An authorize override that is not the official host — lookalike domain or
// plain HTTP — is refused at the safe-default boundary. Userinfo on the
// official host is left to the shared validator, matching the reference
// implementation; only the token endpoint additionally forbids it.
func TestAC95ForeignIssuerOverrideIsRejected(t *testing.T) {
	t.Setenv(EnvAllowUnsafeURLOverrides, "")

	for _, override := range []string{
		"https://auth.x.ai.evil.test/oauth2/authorize",
		"https://evil.test/oauth2/authorize",
		"http://auth.x.ai/oauth2/authorize",
	} {
		t.Run(override, func(t *testing.T) {
			t.Setenv(EnvAuthorizeURL, override)
			_, err := ValidatedAuthorizeURL()
			require.Error(t, err)
			_, buildErr := BuildAuthorizationURL("state", "challenge", "http://127.0.0.1:56121/callback", "nonce")
			require.Error(t, buildErr)
		})
	}
}
