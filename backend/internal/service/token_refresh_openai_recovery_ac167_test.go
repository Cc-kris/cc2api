//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// TestPostRefreshActionsOpenAIErrorRecoveredOnRealRefresh covers the second half
// of AC167. A successful usage query must NOT clear a persisted refresh error
// (see account_usage_openai_refresh_error_test.go); only a real credential
// refresh may restore the account. This exercises postRefreshActions directly,
// which is the single place a successful refresh runs its follow-up work.
func TestPostRefreshActionsOpenAIErrorRecoveredOnRealRefresh(t *testing.T) {
	account := &Account{
		ID:           918,
		Platform:     PlatformOpenAI,
		Type:         AccountTypeOAuth,
		Status:       StatusError,
		ErrorMessage: "Token refresh failed (non-retryable): invalid_grant",
		Schedulable:  false,
		Credentials:  map[string]any{"access_token": "at", "refresh_token": "rt"},
		Extra:        map[string]any{},
	}
	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}

	svc := NewTokenRefreshService(repo, nil, nil, nil, nil, nil, nil, &config.Config{
		TokenRefresh: config.TokenRefreshConfig{MaxRetries: 1, RetryBackoffSeconds: 0},
	}, nil)

	partial := svc.postRefreshActions(context.Background(), account)

	require.False(t, partial)
	require.Equal(t, 1, repo.clearErrorCalls, "a real refresh success must clear the refresh error")
}

// TestPostRefreshActionsOpenAIDoesNotClearUnrelatedError is the negative half:
// an OpenAI OAuth account blocked for some other reason must keep its error, so
// the new branch does not over-clear account health.
func TestPostRefreshActionsOpenAIDoesNotClearUnrelatedError(t *testing.T) {
	account := &Account{
		ID:           919,
		Platform:     PlatformOpenAI,
		Type:         AccountTypeOAuth,
		Status:       StatusError,
		ErrorMessage: "account suspended by provider",
		Schedulable:  false,
		Credentials:  map[string]any{"access_token": "at", "refresh_token": "rt"},
		Extra:        map[string]any{},
	}
	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}

	svc := NewTokenRefreshService(repo, nil, nil, nil, nil, nil, nil, &config.Config{
		TokenRefresh: config.TokenRefreshConfig{MaxRetries: 1, RetryBackoffSeconds: 0},
	}, nil)

	partial := svc.postRefreshActions(context.Background(), account)

	require.False(t, partial)
	require.Zero(t, repo.clearErrorCalls, "an unrelated error must survive a refresh success")
}

// TestPostRefreshActionsOtherPlatformKeepsRefreshError guards the platform scope:
// the new recovery branch must not touch Anthropic or Gemini accounts.
func TestPostRefreshActionsOtherPlatformKeepsRefreshError(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini} {
		account := &Account{
			ID:           920,
			Platform:     platform,
			Type:         AccountTypeOAuth,
			Status:       StatusError,
			ErrorMessage: "Token refresh failed (non-retryable): invalid_grant",
			Schedulable:  false,
			Credentials:  map[string]any{"access_token": "at", "refresh_token": "rt"},
			Extra:        map[string]any{},
		}
		repo := &tokenRefreshAccountRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}

		svc := NewTokenRefreshService(repo, nil, nil, nil, nil, nil, nil, &config.Config{
			TokenRefresh: config.TokenRefreshConfig{MaxRetries: 1, RetryBackoffSeconds: 0},
		}, nil)

		partial := svc.postRefreshActions(context.Background(), account)

		require.False(t, partial)
		require.Zero(t, repo.clearErrorCalls, "platform %s must not be recovered by the OpenAI branch", platform)
	}
}
