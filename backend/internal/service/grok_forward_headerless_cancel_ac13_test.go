//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// cancelAfterDispatchUpstream is a synthetic transport. It counts dispatches and,
// when cancel is set, cancels the parent request context after the request has
// been dispatched and just before it returns the headerless 200. No sockets.
type cancelAfterDispatchUpstream struct {
	calls  int
	cancel context.CancelFunc
	body   string
}

func (u *cancelAfterDispatchUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls++
	if u.cancel != nil {
		u.cancel()
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func (u *cancelAfterDispatchUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

const headerlessGrokResponseBody = `{"id":"resp_grok_headerless","object":"response","model":"grok-4.3","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`

// runHeaderlessGrokForward builds a fresh fixture with an observed OAuth cooldown
// generation, then runs the real non-stream Responses path. parent is attached to
// the Gin request so the synthetic transport can cancel that same context.
func runHeaderlessGrokForward(t *testing.T, parent context.Context, cancel context.CancelFunc) (*OpenAIForwardResult, error, *grokQuotaAccountRepo, *cancelAfterDispatchUpstream, *Account, *httptest.ResponseRecorder, time.Time, time.Time) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	body := []byte(`{"model":"grok","input":"hi","stream":false}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)).WithContext(parent)
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key", &APIKey{ID: 5207})

	account := healthyGrokOAuthGatewayTestAccount(57, "access-token")
	observedResetAt := time.Now().Add(-time.Second).UTC().Truncate(time.Second)
	observedLimitedAt := observedResetAt.Add(-grokRateLimitRepeatCooldown)
	account.RateLimitedAt = &observedLimitedAt
	account.RateLimitResetAt = &observedResetAt
	repo := &grokQuotaAccountRepo{
		mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
			accountsByID: map[int64]*Account{57: account},
		},
		recoveryClearResult: true,
	}
	upstream := &cancelAfterDispatchUpstream{cancel: cancel, body: headerlessGrokResponseBody}
	svc := &OpenAIGatewayService{
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		accountRepo:       repo,
	}

	result, err := svc.forwardGrokResponses(parent, c, account, body, "grok", false, time.Now())
	return result, err, repo, upstream, account, recorder, observedLimitedAt, observedResetAt
}

// AC13 Forward-level boundary. A headerless 200 from the real non-stream Responses
// path whose parent is cancelled after dispatch must not clear the observed Grok
// OAuth cooldown generation, and must not mutate the shared account snapshot.
func TestForwardGrokResponsesHeaderlessSuccessCancelledParentKeepsCooldown(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()

	result, err, repo, upstream, account, recorder, observedLimitedAt, observedResetAt :=
		runHeaderlessGrokForward(t, parent, cancel)

	require.Equal(t, 1, upstream.calls, "the upstream must be dispatched exactly once")
	require.Equal(t, 0, repo.recoveryClearCalls, "a cancelled parent must not clear the observed cooldown generation")
	require.Zero(t, repo.updateCalls)
	require.Equal(t, &observedResetAt, account.RateLimitResetAt, "shared account snapshot must not be mutated")
	require.Equal(t, &observedLimitedAt, account.RateLimitedAt, "shared account snapshot must not be mutated")
	require.ErrorIs(t, parent.Err(), context.Canceled)
	// A synthetic response arrives after cancellation; exercise its actual handling
	// without treating the recorder as a live client that can receive bytes.
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "resp_grok_headerless", result.ResponseID)
	require.Equal(t, http.StatusOK, recorder.Code)
}

// Live-parent control on a fresh fixture: the same wired path must attempt the
// observed-generation clear exactly once with the observed generation values.
func TestForwardGrokResponsesHeaderlessSuccessLiveParentClearsObservedGenerationOnce(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()

	result, err, repo, upstream, _, recorder, observedLimitedAt, observedResetAt :=
		runHeaderlessGrokForward(t, parent, nil)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "resp_grok_headerless", result.ResponseID)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, 1, upstream.calls, "the upstream must be dispatched exactly once")
	require.Equal(t, 1, repo.recoveryClearCalls, "a live parent must attempt the observed-generation clear once")
	require.Equal(t, observedLimitedAt, repo.recoveryObservedAt)
	require.Equal(t, observedResetAt, repo.recoveryObservedReset)
}
