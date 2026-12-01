//go:build unit

package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/testutil/redisfake"
	"github.com/stretchr/testify/require"
)

// ac11ConcurrentOAuthClient is a concurrency-safe GrokOAuthClient stub that
// records every token-endpoint redemption, so the test can assert that an
// authorization code is redeemed at most once across instances.
type ac11ConcurrentOAuthClient struct {
	calls     atomic.Int32
	mu        sync.Mutex
	verifiers []string
	redirects []string
}

func (c *ac11ConcurrentOAuthClient) ExchangeCode(_ context.Context, _, codeVerifier, redirectURI, _, _ string) (*xai.TokenResponse, error) {
	c.calls.Add(1)
	c.mu.Lock()
	c.verifiers = append(c.verifiers, codeVerifier)
	c.redirects = append(c.redirects, redirectURI)
	c.mu.Unlock()
	return &xai.TokenResponse{AccessToken: "ac11-access", TokenType: "Bearer"}, nil
}

func (c *ac11ConcurrentOAuthClient) RefreshToken(context.Context, string, string, string) (*xai.TokenResponse, error) {
	return nil, nil
}

func (c *ac11ConcurrentOAuthClient) ConvertSSOToBuild(context.Context, string, string) (*xai.TokenResponse, error) {
	return nil, nil
}

// V06-AC11: two service instances share one Redis session store. When
// concurrent callbacks race through the service-level exchange path, exactly
// one may claim and redeem the session; every other attempt must fail closed
// on the consumed session without reaching the token endpoint. The winning
// redemption runs on an instance that only saw Redis state, so the forwarded
// PKCE verifier and redirect URI must match what the issuing instance
// persisted — covering PKCE/state propagation across processes.
func TestAC11ConcurrentCrossInstanceExchangeRedeemsSessionOnce(t *testing.T) {
	srv := redisfake.New(t)
	client := &ac11ConcurrentOAuthClient{}
	newInstance := func() *GrokOAuthService {
		svc := ProvideGrokOAuthService(nil, client, srv.NewClient(t))
		t.Cleanup(svc.Stop)
		return svc
	}
	issuer, callback := newInstance(), newInstance()

	auth, err := issuer.GenerateAuthURL(context.Background(), nil, "")
	require.NoError(t, err)

	// The callback instance never issued this session; it must resolve it from
	// the shared Redis store, not from process-local state.
	prefetched, ok := callback.sessionStore.Get(auth.SessionID)
	require.True(t, ok, "callback instance must read the session the issuer wrote to Redis")
	require.Equal(t, auth.State, prefetched.State)

	const attempts = 16
	var (
		start     = make(chan struct{})
		wg        sync.WaitGroup
		successes atomic.Int32
		errs      = make(chan error, attempts)
	)
	for i := 0; i < attempts; i++ {
		svc := issuer
		if i%2 == 1 {
			svc = callback
		}
		wg.Add(1)
		go func(svc *GrokOAuthService) {
			defer wg.Done()
			<-start
			_, err := svc.ExchangeCode(context.Background(), &GrokExchangeCodeInput{
				SessionID: auth.SessionID,
				Code:      "ac11-fixture-code",
				State:     auth.State,
			})
			if err == nil {
				successes.Add(1)
			}
			errs <- err
		}(svc)
	}
	close(start)
	wg.Wait()
	close(errs)

	require.EqualValues(t, 1, successes.Load(), "exactly one concurrent callback may redeem the session")
	require.EqualValues(t, 1, client.calls.Load(), "the authorization code must be redeemed at the token endpoint exactly once")
	for err := range errs {
		if err == nil {
			continue
		}
		msg := err.Error()
		require.True(t,
			strings.Contains(msg, "GROK_OAUTH_SESSION_ALREADY_USED") || strings.Contains(msg, "GROK_OAUTH_SESSION_NOT_FOUND"),
			"losing attempts must fail closed on the consumed session, got %q", msg)
	}

	require.Len(t, client.verifiers, 1)
	sum := sha256.Sum256([]byte(client.verifiers[0]))
	require.Equal(t, ac11AuthURLQuery(t, auth.AuthURL, "code_challenge"), base64.RawURLEncoding.EncodeToString(sum[:]),
		"callback instance must forward the PKCE verifier issued by the other instance")
	require.Equal(t, ac11AuthURLQuery(t, auth.AuthURL, "redirect_uri"), client.redirects[0],
		"callback instance must forward the persisted redirect URI")
}

func ac11AuthURLQuery(t *testing.T, raw, key string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	require.NoError(t, err)
	value := parsed.Query().Get(key)
	require.NotEmpty(t, value, "authorization URL must carry %s", key)
	return value
}
