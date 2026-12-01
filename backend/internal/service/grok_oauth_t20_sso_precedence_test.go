//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

// V06-T20 second offline audit: SSO access/refresh token precedence. An SSO
// conversion response that carries a refresh token but no usable access token
// must fail closed with the same 502 ACCESS_TOKEN_MISSING classification — a
// refresh token is never promoted into an access token. The mirror case pins
// the intended precedence for a complete response: the access token is
// authoritative while the SSO refresh token is persisted unchanged for later
// rotation. In-process stub only; no transport, listener or network.
func TestGrokT20SSORefreshTokenCannotReplaceMissingAccessToken(t *testing.T) {
	svc := NewGrokOAuthService(nil, &grokOAuthClientStub{
		ssoResponse: &xai.TokenResponse{
			AccessToken:  "   ", // whitespace-only: not a usable access token
			RefreshToken: "sso-refresh-only",
			ExpiresIn:    3600,
		},
	})
	defer svc.Stop()

	info, err := svc.ConvertFromSSO(context.Background(), "sso-token", nil)
	require.ErrorContains(t, err, "GROK_OAUTH_ACCESS_TOKEN_MISSING")
	require.Nil(t, info, "a refresh-token-only response must not yield token info")

	svc.oauthClient = &grokOAuthClientStub{
		ssoResponse: &xai.TokenResponse{
			AccessToken:  "sso-access",
			RefreshToken: "sso-refresh",
			ExpiresIn:    3600,
		},
	}
	info, err = svc.ConvertFromSSO(context.Background(), "sso-token", nil)
	require.NoError(t, err)

	creds := svc.BuildAccountCredentials(info)
	require.Equal(t, "sso-access", creds["access_token"], "the access token stays authoritative")
	require.Equal(t, "sso-refresh", creds["refresh_token"], "the SSO refresh token is persisted for rotation")
}
