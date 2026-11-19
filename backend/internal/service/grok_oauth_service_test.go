//go:build unit

package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type grokOAuthClientStub struct {
	refreshResponse *xai.TokenResponse
	ssoResponse     *xai.TokenResponse
	exchangeCalls   int
}

func (s *grokOAuthClientStub) ExchangeCode(context.Context, string, string, string, string, string) (*xai.TokenResponse, error) {
	s.exchangeCalls++
	return &xai.TokenResponse{AccessToken: "fixture-access"}, nil
}

func (s *grokOAuthClientStub) RefreshToken(context.Context, string, string, string) (*xai.TokenResponse, error) {
	return s.refreshResponse, nil
}

func (s *grokOAuthClientStub) ConvertSSOToBuild(context.Context, string, string) (*xai.TokenResponse, error) {
	return s.ssoResponse, nil
}

func TestGrokOAuthServiceRefreshTokenPreservesOriginalRefreshTokenWhenNotRotated(t *testing.T) {
	svc := NewGrokOAuthService(nil, &grokOAuthClientStub{
		refreshResponse: &xai.TokenResponse{
			AccessToken: "new-access-token",
			TokenType:   "Bearer",
			ExpiresIn:   3600,
		},
	})
	defer svc.Stop()

	info, err := svc.RefreshToken(context.Background(), "original-refresh-token", "", "client-id")
	require.NoError(t, err)
	require.Equal(t, "new-access-token", info.AccessToken)
	require.Equal(t, "original-refresh-token", info.RefreshToken)
	require.Equal(t, "client-id", info.ClientID)
}

func TestGrokOAuthServiceCrossInstanceValidatesBeforeConsumingSession(t *testing.T) {
	mr := miniredis.RunT(t)
	client := &grokOAuthClientStub{}
	newInstance := func() *GrokOAuthService {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
		t.Cleanup(func() { _ = rdb.Close() })
		svc := ProvideGrokOAuthService(nil, client, rdb)
		t.Cleanup(svc.Stop)
		return svc
	}
	issuer, svc := newInstance(), newInstance()

	auth, err := issuer.GenerateAuthURL(context.Background(), nil, "")
	require.NoError(t, err)

	_, err = svc.ExchangeCode(context.Background(), &GrokExchangeCodeInput{
		SessionID: auth.SessionID,
		Code:      "http://127.0.0.1:56121/callback?code=code-without-state",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "GROK_OAUTH_STATE_REQUIRED")
	require.Zero(t, client.exchangeCalls)

	valid := &GrokExchangeCodeInput{SessionID: auth.SessionID, Code: "fixture-code", State: auth.State}
	invalid := *valid
	invalid.State = ""
	_, err = svc.ExchangeCode(context.Background(), &invalid)
	require.ErrorContains(t, err, "GROK_OAUTH_STATE_REQUIRED")
	invalid = *valid
	invalid.Code = "http://127.0.0.1:56121/callback?code=fixture-code&state=other-session"
	_, err = svc.ExchangeCode(context.Background(), &invalid)
	require.ErrorContains(t, err, "GROK_OAUTH_INVALID_STATE")
	invalid = *valid
	invalid.RedirectURI = "https://example.test/callback"
	_, err = svc.ExchangeCode(context.Background(), &invalid)
	require.ErrorContains(t, err, "GROK_OAUTH_REDIRECT_URI_MISMATCH")
	require.Zero(t, client.exchangeCalls)

	info, err := svc.ExchangeCode(context.Background(), valid)
	require.NoError(t, err)
	require.Equal(t, "fixture-access", info.AccessToken)
	_, err = issuer.ExchangeCode(context.Background(), valid)
	require.ErrorContains(t, err, "GROK_OAUTH_SESSION_NOT_FOUND")
	require.Equal(t, 1, client.exchangeCalls)
}

func TestGrokOAuthServiceBuildAccountCredentialsDefaultsToSubscriptionProxy(t *testing.T) {
	svc := NewGrokOAuthService(nil, &grokOAuthClientStub{})
	defer svc.Stop()

	credentials := svc.BuildAccountCredentials(&GrokTokenInfo{
		AccessToken: "access-token",
		ExpiresAt:   time.Now().Add(time.Hour).Unix(),
	})

	require.Equal(t, xai.DefaultCLIBaseURL, credentials["base_url"])
}

func TestGrokOAuthServiceConvertFromSSOExtractsBuildClaims(t *testing.T) {
	svc := NewGrokOAuthService(nil, &grokOAuthClientStub{
		ssoResponse: &xai.TokenResponse{
			AccessToken:  makeGrokOAuthJWT(map[string]any{"sub": "user-sub", "team_id": "team-1"}),
			RefreshToken: "refresh-token",
			IDToken:      makeGrokOAuthJWT(map[string]any{"email": "user@example.com"}),
			ExpiresIn:    3600,
		},
	})
	defer svc.Stop()

	info, err := svc.ConvertFromSSO(context.Background(), "sso-token", nil)
	require.NoError(t, err)
	require.Equal(t, "user@example.com", info.Email)
	require.Equal(t, "user-sub", info.Subject)
	require.Equal(t, "team-1", info.TeamID)

	credentials := svc.BuildAccountCredentials(info)
	require.Equal(t, "user@example.com", credentials["email"])
	require.Equal(t, "user-sub", credentials["sub"])
	require.Equal(t, "team-1", credentials["team_id"])
}

func TestGrokOAuthServiceFailsClosedWithoutClientOrAccessToken(t *testing.T) {
	ctx := context.Background()
	svc := NewGrokOAuthService(nil, nil)
	defer svc.Stop()
	_, err := svc.GenerateAuthURL(ctx, nil, "")
	require.ErrorContains(t, err, "GROK_OAUTH_CLIENT_UNAVAILABLE")
	_, err = svc.ExchangeCode(ctx, nil)
	require.ErrorContains(t, err, "GROK_OAUTH_CLIENT_UNAVAILABLE")
	_, err = svc.RefreshToken(ctx, "fixture", "", "")
	require.ErrorContains(t, err, "GROK_OAUTH_CLIENT_UNAVAILABLE")
	_, err = svc.ConvertFromSSO(ctx, "fixture", nil)
	require.ErrorContains(t, err, "GROK_OAUTH_CLIENT_UNAVAILABLE")

	svc.oauthClient = &grokOAuthClientStub{refreshResponse: &xai.TokenResponse{}}
	_, err = svc.RefreshToken(ctx, "fixture", "", "")
	require.ErrorContains(t, err, "GROK_OAUTH_ACCESS_TOKEN_MISSING")
	_, err = svc.ConvertFromSSO(ctx, "fixture", nil)
	require.ErrorContains(t, err, "GROK_OAUTH_ACCESS_TOKEN_MISSING")
	proxyID := int64(1)
	_, err = svc.RefreshTokenWithProxy(ctx, "fixture", &proxyID, "")
	require.ErrorContains(t, err, "GROK_OAUTH_PROXY_NOT_AVAILABLE")
}

func TestGrokOAuthSanitizeStoredCredentialsKeepsOperationalKeys(t *testing.T) {
	input := map[string]any{" Password ": "fixture", "sso_token": "fixture", "cookie": "fixture", "refresh_token": "fixture-rt", "base_url": "https://api.x.ai/v1"}
	out := SanitizeStoredCredentials(input)
	require.Equal(t, map[string]any{"refresh_token": "fixture-rt", "base_url": "https://api.x.ai/v1"}, out)
	require.Len(t, input, 5)
}

func makeGrokOAuthJWT(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}
