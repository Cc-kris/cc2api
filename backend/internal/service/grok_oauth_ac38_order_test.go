//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type ac38ProxyRepoStub struct {
	ProxyRepository
	err error
}

func (r ac38ProxyRepoStub) GetByID(context.Context, int64) (*Proxy, error) {
	return nil, r.err
}

// V06-AC38: an already-consumed authorization session reports exhaustion
// before the token endpoint is touched, so a provider-side entitlement or
// denial response can never mask the one-time-consumption error.
func TestAC38ExhaustedSessionErrorPrecedesUpstreamExchange(t *testing.T) {
	client := &grokOAuthClientStub{}
	svc := NewGrokOAuthService(nil, client)
	defer svc.Stop()

	auth, err := svc.GenerateAuthURL(context.Background(), nil, "")
	require.NoError(t, err)
	require.True(t, svc.sessionStore.TryConsumeSession(auth.SessionID))

	_, err = svc.ExchangeCode(context.Background(), &GrokExchangeCodeInput{
		SessionID: auth.SessionID,
		Code:      "fixture-code",
		State:     auth.State,
	})
	require.ErrorContains(t, err, "GROK_OAUTH_SESSION_ALREADY_USED")
	require.Zero(t, client.exchangeCalls)

	// The same session still reports exhaustion on a replay, and the code is
	// never redeemed twice upstream.
	_, err = svc.ExchangeCode(context.Background(), &GrokExchangeCodeInput{
		SessionID: auth.SessionID,
		Code:      "fixture-code-second",
		State:     auth.State,
	})
	require.ErrorContains(t, err, "GROK_OAUTH_SESSION_ALREADY_USED")
	require.Zero(t, client.exchangeCalls)
}

// V06-AC38: a failing proxy lookup fails closed without burning the session;
// the same session can then be redeemed once, and only once, on success.
func TestAC38ProxyLookupFailureDoesNotConsumeSession(t *testing.T) {
	client := &grokOAuthClientStub{}
	svc := NewGrokOAuthService(ac38ProxyRepoStub{err: ErrProxyNotFound}, client)
	defer svc.Stop()

	auth, err := svc.GenerateAuthURL(context.Background(), nil, "")
	require.NoError(t, err)

	proxyID := int64(7)
	_, err = svc.ExchangeCode(context.Background(), &GrokExchangeCodeInput{
		SessionID: auth.SessionID,
		Code:      "fixture-code",
		State:     auth.State,
		ProxyID:   &proxyID,
	})
	require.ErrorContains(t, err, "GROK_OAUTH_PROXY_NOT_FOUND")
	require.Zero(t, client.exchangeCalls)

	info, err := svc.ExchangeCode(context.Background(), &GrokExchangeCodeInput{
		SessionID: auth.SessionID,
		Code:      "fixture-code",
		State:     auth.State,
	})
	require.NoError(t, err)
	require.Equal(t, "fixture-access", info.AccessToken)
	require.Equal(t, 1, client.exchangeCalls)

	_, err = svc.ExchangeCode(context.Background(), &GrokExchangeCodeInput{
		SessionID: auth.SessionID,
		Code:      "fixture-code",
		State:     auth.State,
	})
	require.Error(t, err)
	require.Equal(t, 1, client.exchangeCalls)
}

// V06-AC38: with no OAuth client configured, all four service entry points
// return the configuration error instead of panicking.
func TestAC38ServiceNilClientFailsClosedOnAllEntrypoints(t *testing.T) {
	svc := NewGrokOAuthService(nil, nil)
	defer svc.Stop()

	_, err := svc.GenerateAuthURL(context.Background(), nil, "")
	require.ErrorContains(t, err, "GROK_OAUTH_CLIENT_UNAVAILABLE")

	_, err = svc.ExchangeCode(context.Background(), &GrokExchangeCodeInput{SessionID: "s", Code: "c", State: "t"})
	require.ErrorContains(t, err, "GROK_OAUTH_CLIENT_UNAVAILABLE")

	_, err = svc.RefreshToken(context.Background(), "rt", "", "")
	require.ErrorContains(t, err, "GROK_OAUTH_CLIENT_UNAVAILABLE")

	_, err = svc.ConvertFromSSO(context.Background(), "sso-token", nil)
	require.ErrorContains(t, err, "GROK_OAUTH_CLIENT_UNAVAILABLE")

	_, err = svc.RefreshAccountToken(context.Background(), &Account{Platform: PlatformGrok, Type: AccountTypeOAuth})
	require.ErrorContains(t, err, "GROK_OAUTH_CLIENT_UNAVAILABLE")
}
