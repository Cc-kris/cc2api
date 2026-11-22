//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// antigravity401MarkFailRepo makes only the Antigravity 401 force-refresh
// marker write fail, leaving the rest of the stub behavior intact.
type antigravity401MarkFailRepo struct {
	*rateLimitAccountRepoStub
}

func (r antigravity401MarkFailRepo) UpdateExtra(ctx context.Context, id int64, updates map[string]any) error {
	r.updateExtraCalls++
	return errors.New("synthetic extra write failure")
}

// TestRateLimitService_HandleUpstreamError_AntigravityMarkFailureStillTempUnschedulable
// marker 写入失败时仍应临时不可调度，且不应在账号上留下强制刷新标记。
func TestRateLimitService_HandleUpstreamError_AntigravityMarkFailureStillTempUnschedulable(t *testing.T) {
	base := &rateLimitAccountRepoStub{}
	repo := antigravity401MarkFailRepo{rateLimitAccountRepoStub: base}
	invalidator := &tokenCacheInvalidatorRecorder{}
	service := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	service.SetTokenCacheInvalidator(invalidator)
	account := &Account{
		ID:       101,
		Platform: PlatformAntigravity,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"refresh_token": "rt-antigravity-mark-fail",
		},
	}

	shouldDisable := service.HandleUpstreamError(context.Background(), account, 401, http.Header{}, []byte("unauthorized"))

	require.True(t, shouldDisable)
	require.Equal(t, 1, base.updateExtraCalls, "marker write must be attempted once")
	require.Equal(t, 0, base.setErrorCalls, "Antigravity OAuth 401 must not fall back to SetError")
	require.Equal(t, 1, base.tempCalls)
	require.Equal(t, int64(101), base.lastTempID)
	require.Nil(t, base.lastExtraUpdates, "failed write must not be recorded as applied")
	require.NotContains(t, account.Extra, antigravityForceTokenRefreshExtraKey, "failed marker write must not mutate in-memory account extra")
	require.Len(t, invalidator.accounts, 1)
	require.Equal(t, int64(101), invalidator.accounts[0].ID)
}
