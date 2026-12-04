package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// stubQuotaAccountRepo is a multi-account AccountRepository stub. Only GetByID is
// implemented; any other repository call panics, which fails the test loudly if
// a rejected reset path ever reaches a write (for example task recovery).
type stubQuotaAccountRepo struct {
	AccountRepository
	accounts map[int64]*Account
}

func (r *stubQuotaAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	acc, ok := r.accounts[id]
	if !ok {
		return nil, fmt.Errorf("account %d not found", id)
	}
	return acc, nil
}

// stubQuotaTokenCache implements OpenAITokenCache with preset static tokens.
type stubQuotaTokenCache struct {
	tokens map[string]string
}

func (c *stubQuotaTokenCache) GetAccessToken(_ context.Context, key string) (string, error) {
	if t, ok := c.tokens[key]; ok {
		return t, nil
	}
	return "", errors.New("token not found")
}

func (c *stubQuotaTokenCache) SetAccessToken(_ context.Context, _ string, _ string, _ time.Duration) error {
	return nil
}

func (c *stubQuotaTokenCache) DeleteAccessToken(_ context.Context, _ string) error { return nil }

func (c *stubQuotaTokenCache) AcquireRefreshLock(_ context.Context, _ string, _ time.Duration) (bool, error) {
	return true, nil
}

func (c *stubQuotaTokenCache) ReleaseRefreshLock(_ context.Context, _ string) error { return nil }

// newQuotaRedirectingFactory returns a PrivacyClientFactory that redirects every
// request to the httptest server.
func newQuotaRedirectingFactory(srv *httptest.Server) PrivacyClientFactory {
	targetURL, _ := url.Parse(srv.URL)
	return func(_ string) (*req.Client, error) {
		c := req.C().WrapRoundTripFunc(func(rt req.RoundTripper) req.RoundTripFunc {
			return func(r *req.Request) (*req.Response, error) {
				r.URL.Scheme = targetURL.Scheme
				r.URL.Host = targetURL.Host
				return rt.RoundTrip(r)
			}
		})
		return c, nil
	}
}

// TestResetCreditAgentIdentityRejectedBeforeUpstream (AC80): an Agent Identity
// account must get a 409 before any upstream request, and the rejection must not
// register a task or write account state.
func TestResetCreditAgentIdentityRejectedBeforeUpstream(t *testing.T) {
	account := &Account{
		ID:       201,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode": OpenAIAuthModeAgentIdentity,
		},
	}
	repo := &stubQuotaAccountRepo{accounts: map[int64]*Account{account.ID: account}}

	var upstreamCalls int
	factory := func(string) (*req.Client, error) {
		upstreamCalls++
		return nil, errors.New("upstream must not be reached for agent identity reset")
	}
	svc := NewOpenAIQuotaService(repo, nil, nil, factory)

	_, err := svc.ResetCredit(context.Background(), account.ID)
	require.ErrorIs(t, err, ErrAgentIdentityResetNotSupported)
	require.Equal(t, http.StatusConflict, infraerrors.Code(err))
	require.Zero(t, upstreamCalls, "agent identity reset must not issue any upstream request")
}

// TestResetCreditShadowRejected keeps the Spark shadow rejection covered: a
// shadow account must return 409 and never reach the upstream client.
func TestResetCreditShadowRejected(t *testing.T) {
	parentID := int64(10)
	shadow := &Account{
		ID:              11,
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		ParentAccountID: &parentID,
	}
	repo := &stubQuotaAccountRepo{accounts: map[int64]*Account{shadow.ID: shadow}}

	var upstreamCalls int
	factory := func(string) (*req.Client, error) {
		upstreamCalls++
		return nil, errors.New("upstream must not be reached for shadow reset")
	}
	svc := NewOpenAIQuotaService(repo, nil, nil, factory)

	_, err := svc.ResetCredit(context.Background(), shadow.ID)
	require.ErrorIs(t, err, ErrSparkShadowResetNotSupported)
	require.Equal(t, http.StatusConflict, infraerrors.Code(err))
	require.Zero(t, upstreamCalls)
}
