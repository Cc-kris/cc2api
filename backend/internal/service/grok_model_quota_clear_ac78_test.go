//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestGrokAC78ModelQuotaClearFromServiceEntryPoints(t *testing.T) {
	ctx := context.Background()
	for _, entry := range []string{"rate limit", "temp unschedulable", "admin error"} {
		t.Run(entry, func(t *testing.T) {
			account := &Account{ID: 78361, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
			now := time.Now()
			markGrokModelQuotaBlock(account.ID, "grok-4.5", now.Add(time.Hour), now)
			markGrokModelQuotaBlock(account.ID, "grok-4.6", now.Add(time.Hour), now)
			markGrokModelQuotaBlock(account.ID+1, "grok-4.5", now.Add(time.Hour), now)
			require.False(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5"))
			repo := &rateLimitClearRepoStub{getByIDAccount: account}
			svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
			switch entry {
			case "rate limit":
				require.NoError(t, svc.ClearRateLimit(ctx, account.ID))
			case "temp unschedulable":
				require.NoError(t, svc.ClearTempUnschedulable(ctx, account.ID))
			case "admin error":
				admin := &adminServiceImpl{accountRepo: repo}
				_, err := admin.ClearAccountError(ctx, account.ID)
				require.NoError(t, err)
			}
			require.True(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5"))
			require.True(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.6"))
			require.True(t, isGrokModelQuotaBlocked(account.ID+1, "grok-4.5", now))
			require.NoError(t, clearAccountModelRateLimits(ctx, repo, account.ID+1))
		})
	}
}

func TestGrokAC78ModelQuotaClearRecognizesNewSnapshotGeneration(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	account := Account{ID: 78365, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
	markGrokModelQuotaBlockWithGeneration(account.ID, "grok-4.5", now.Add(time.Hour), now, 0)
	require.False(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5"))
	cleared := account
	cleared.Extra = map[string]any{GrokModelQuotaClearGenerationExtraKey: "1"}
	require.True(t, cleared.IsSchedulableForModelWithContext(ctx, "grok-4.5"))

	markGrokModelQuotaBlockWithGeneration(account.ID, "grok-4.5", now.Add(time.Hour), now, 1)
	markGrokModelQuotaBlockWithGeneration(account.ID, "grok-4.5", now.Add(2*time.Hour), now, 0)
	require.Equal(t, now.Add(time.Hour), grokModelQuotaBlockUntilForAccount(account.ID, "grok-4.5", 1, now))
	require.False(t, cleared.IsSchedulableForModelWithContext(ctx, "grok-4.5"))
	require.NoError(t, clearAccountModelRateLimits(ctx, &rateLimitClearRepoStub{}, account.ID))
}

type grokAC78ClearRepo struct {
	AccountRepository
	writeEntered chan struct{}
	allowWrite   chan struct{}
	durable      bool
	clearErr     error
}

func (r *grokAC78ClearRepo) SetModelRateLimit(context.Context, int64, string, time.Time) error {
	if r.writeEntered != nil {
		close(r.writeEntered)
		<-r.allowWrite
	}
	r.durable = true
	return nil
}

func (r *grokAC78ClearRepo) ClearModelRateLimits(context.Context, int64) error {
	if r.clearErr != nil {
		return r.clearErr
	}
	r.durable = false
	return nil
}

func TestGrokAC78ModelQuotaClearOrdersWithObservation(t *testing.T) {
	ctx := context.Background()
	repo := &grokAC78ClearRepo{writeEntered: make(chan struct{}), allowWrite: make(chan struct{})}
	account := &Account{ID: 78363, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
	svc := &OpenAIGatewayService{accountRepo: repo}
	body := []byte(`{"error":{"message":"Free usage exhausted for model grok-4.5"}}`)
	observationDone := make(chan bool, 1)
	go func() {
		observationDone <- svc.handleGrokModelFreeQuota(ctx, account, http.StatusTooManyRequests, nil, body, time.Now())
	}()
	<-repo.writeEntered
	require.False(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5"))
	clearDone := make(chan error, 1)
	go func() { clearDone <- clearAccountModelRateLimits(ctx, repo, account.ID) }()
	close(repo.allowWrite)
	require.True(t, <-observationDone)
	require.NoError(t, <-clearDone)
	require.False(t, repo.durable)
	require.True(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5"))

	repo.writeEntered = nil
	require.True(t, svc.handleGrokModelFreeQuota(ctx, account, http.StatusTooManyRequests, nil, body, time.Now()))
	repo.clearErr = errors.New("clear failed")
	require.ErrorIs(t, clearAccountModelRateLimits(ctx, repo, account.ID), repo.clearErr)
	require.True(t, repo.durable)
	require.False(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5"))
	repo.clearErr = nil
	require.NoError(t, clearAccountModelRateLimits(ctx, repo, account.ID))
}
