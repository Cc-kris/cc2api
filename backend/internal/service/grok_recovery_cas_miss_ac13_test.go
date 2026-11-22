//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// AC13 cross-step gate: a successful request that loaded a cooldown generation
// which a concurrent 429 has since replaced must lose the observed-generation
// CAS and leave the newer cooldown, the account snapshot and the stored extra
// untouched. Synthetic fixtures only; no network.
func TestGrokRecoveryCASMissLeavesNewerCooldownUntouched(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	staleReset := now.Add(-time.Second)
	staleLimited := staleReset.Add(-grokRateLimitRepeatCooldown)
	account := &Account{
		ID:               665,
		Platform:         PlatformGrok,
		Type:             AccountTypeOAuth,
		RateLimitedAt:    &staleLimited,
		RateLimitResetAt: &staleReset,
	}
	repo := &grokQuotaAccountRepo{recoveryClearResult: false}
	svc := &OpenAIGatewayService{
		accountRepo:           repo,
		codexSnapshotThrottle: newAccountWriteThrottle(time.Hour),
	}

	svc.updateGrokUsageFromResponse(context.Background(), account, nil, http.StatusOK)

	require.Equal(t, 1, repo.recoveryClearCalls, "the stale generation must still be offered to the CAS")
	require.Equal(t, staleLimited, repo.recoveryObservedAt)
	require.Equal(t, staleReset, repo.recoveryObservedReset)
	require.Zero(t, repo.updateCalls, "a CAS miss must not write an empty or headerless snapshot")
	require.Zero(t, repo.rateLimitedCalls, "a CAS miss must not re-arm or shorten a cooldown")
	require.Zero(t, repo.tempUnschedCalls)
	require.Same(t, &staleReset, account.RateLimitResetAt, "shared account snapshot must not be mutated")
	require.Same(t, &staleLimited, account.RateLimitedAt, "shared account snapshot must not be mutated")
}
