//go:build unit

package service

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// AC13 forward-level generation boundary. The real non-stream Responses path
// loads an observed Grok OAuth cooldown generation (old). A concurrent 429 has
// replaced it with a newer generation in storage, so the observed-generation
// clear returns no row. The headerless 200 must still reach the client, but it
// must leave the newer cooldown, the shared snapshot and the stored extra alone.
// Synthetic transport and fake repository only; no sockets.
func TestForwardGrokResponsesHeaderlessSuccessCASMissKeepsNewerGeneration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	body := []byte(`{"model":"grok","input":"hi","stream":false}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)).WithContext(context.Background())
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key", &APIKey{ID: 5208})

	now := time.Now().UTC().Truncate(time.Second)
	oldResetAt := now.Add(-time.Second)
	oldLimitedAt := oldResetAt.Add(-grokRateLimitRepeatCooldown)
	// The shared snapshot still carries the old generation that the request loaded.
	account := healthyGrokOAuthGatewayTestAccount(58, "access-token")
	account.RateLimitedAt = &oldLimitedAt
	account.RateLimitResetAt = &oldResetAt
	// The fake repository models storage that already holds a newer generation
	// written by a concurrent 429: the observed-generation clear matches no row.
	repo := &grokQuotaAccountRepo{
		mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
			accountsByID: map[int64]*Account{58: account},
		},
		recoveryClearResult: false,
	}
	upstream := &cancelAfterDispatchUpstream{body: headerlessGrokResponseBody}
	svc := &OpenAIGatewayService{
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		accountRepo:       repo,
	}

	result, err := svc.forwardGrokResponses(context.Background(), c, account, body, "grok", false, time.Now())

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "resp_grok_headerless", result.ResponseID)
	require.Equal(t, http.StatusOK, recorder.Code, "the successful client response must still be delivered")
	require.Equal(t, 1, upstream.calls, "the upstream must be dispatched exactly once")
	require.Equal(t, 1, repo.recoveryClearCalls, "the stale generation must be offered to the CAS exactly once")
	require.Equal(t, oldLimitedAt, repo.recoveryObservedAt)
	require.Equal(t, oldResetAt, repo.recoveryObservedReset)
	require.Zero(t, repo.updateCalls, "a CAS miss must not write a headerless snapshot")
	require.Zero(t, repo.rateLimitedCalls, "a CAS miss must not re-arm or shorten the newer cooldown")
	require.Zero(t, repo.tempUnschedCalls)
	require.Same(t, &oldResetAt, account.RateLimitResetAt, "shared account snapshot must not be mutated")
	require.Same(t, &oldLimitedAt, account.RateLimitedAt, "shared account snapshot must not be mutated")
}
