//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type thresholdRuntimeRepo struct {
	AccountRepository
	writes      int
	reason      string
	fail        bool
	modelWrites int
}

func (r *thresholdRuntimeRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, reason string) error {
	r.writes++
	r.reason = reason
	if r.fail {
		return errors.New("db down")
	}
	return nil
}
func (r *thresholdRuntimeRepo) SetModelRateLimit(_ context.Context, _ int64, _ string, _ time.Time) error {
	r.modelWrites++
	return nil
}

func TestThresholdRuntimePersistsWithoutMutatingSharedSnapshot(t *testing.T) {
	repo := &thresholdRuntimeRepo{}
	settings := &SettingService{settingRepo: &openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyAccountSchedulingThresholds: `{"openai":90}`}}}
	rl := &RateLimitService{accountRepo: repo, settingService: settings}
	until := time.Now().Add(time.Hour)
	account := &Account{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Extra: map[string]any{"codex_5h_used_percent": 95.0, "codex_5h_reset_at": until.Format(time.RFC3339)}}
	require.True(t, rl.ApplyAccountSchedulingThreshold(context.Background(), account))
	require.Equal(t, 1, repo.writes)
	require.Nil(t, account.TempUnschedulableUntil)
	require.Empty(t, account.TempUnschedulableReason)
	require.True(t, IsAccountSchedulingThresholdReason(repo.reason))
	account.Extra["codex_5h_reset_at"] = time.Now().Add(-time.Minute).Format(time.RFC3339)
	require.False(t, rl.ApplyAccountSchedulingThreshold(context.Background(), account))
	repo.fail = true
	account.Extra["codex_5h_reset_at"] = until.Format(time.RFC3339)
	require.True(t, rl.ApplyAccountSchedulingThreshold(context.Background(), account))
	repo.fail = false
	require.True(t, rl.ApplyAccountSchedulingThreshold(context.Background(), account))
	require.Equal(t, 3, repo.writes)
}

func TestThresholdRuntimeDisabledAndModelScope(t *testing.T) {
	repo := &thresholdRuntimeRepo{}
	settings := &SettingService{settingRepo: &openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{}}}
	rl := &RateLimitService{accountRepo: repo, settingService: settings}
	until := time.Now().Add(time.Hour).Format(time.RFC3339)
	account := &Account{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Extra: map[string]any{"codex_5h_used_percent": 99.0, "codex_5h_reset_at": until}}
	require.False(t, rl.ApplyAccountSchedulingThreshold(context.Background(), account))
	require.Zero(t, repo.writes)
	settings = &SettingService{settingRepo: &openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyAccountSchedulingThresholds: `{"anthropic":90}`}}}
	rl.settingService = settings
	account.Platform = PlatformAnthropic
	account.Extra = map[string]any{"passive_usage_7d_oi_utilization": .95, "passive_usage_7d_oi_reset": until}
	require.False(t, rl.ApplyAccountSchedulingThreshold(context.Background(), account))
	require.False(t, rl.ApplyModelSchedulingThreshold(context.Background(), account, "claude-sonnet-4-6"))
	require.True(t, rl.ApplyModelSchedulingThreshold(context.Background(), account, "claude-fable-5-1"))
	require.Equal(t, 1, repo.modelWrites)
}

type fableSchedulingThresholdRepoStub struct {
	rateLimitAccountRepoStub
	modelCalls     int
	lastModelScope string
	lastModelReset time.Time
}

func (r *fableSchedulingThresholdRepoStub) SetModelRateLimit(_ context.Context, _ int64, scope string, resetAt time.Time) error {
	r.modelCalls++
	r.lastModelScope = scope
	r.lastModelReset = resetAt
	return nil
}

func TestRateLimitService_ApplyAccountSchedulingThreshold_FableOnlyLimitsFableModels(t *testing.T) {
	accountSchedulingThresholdsSF.Forget(SettingKeyAccountSchedulingThresholds)
	accountSchedulingThresholdsCache.Store(&cachedAccountSchedulingThresholds{})

	settingsRepo := newMockSettingRepo()
	settingsRepo.data[SettingKeyAccountSchedulingThresholds] = `{"anthropic":100}`

	accountRepo := &fableSchedulingThresholdRepoStub{}
	rl := NewRateLimitService(accountRepo, nil, &config.Config{}, nil, nil)
	rl.SetSettingService(NewSettingService(settingsRepo, &config.Config{}))

	until := time.Now().UTC().Add(4 * 24 * time.Hour).Truncate(time.Second)
	account := &Account{
		ID:          1004,
		Platform:    PlatformAnthropic,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"account_scheduling_threshold": 60,
		},
		Extra: map[string]any{
			"passive_usage_7d_utilization":    0.40,
			"passive_usage_7d_reset":          float64(time.Now().UTC().Add(3 * 24 * time.Hour).Unix()),
			"passive_usage_7d_oi_utilization": 0.61,
			"passive_usage_7d_oi_reset":       float64(until.Unix()),
		},
	}

	blocked := rl.ApplyAccountSchedulingThreshold(context.Background(), account)

	require.False(t, blocked, "the Fable-only window must not pause the whole account")
	require.Zero(t, accountRepo.tempCalls)
	require.Equal(t, 1, accountRepo.modelCalls)
	require.Equal(t, anthropicFableRateLimitKey, accountRepo.lastModelScope)
	require.WithinDuration(t, until, accountRepo.lastModelReset, time.Second)
	require.False(t, account.IsSchedulableForModel("claude-fable-5"))
	require.False(t, account.IsSchedulableForModel("claude-fable-5[1m]"))
	require.True(t, account.IsSchedulableForModel("claude-opus-4-8"))
	require.True(t, account.IsSchedulableForModel("claude-sonnet-4-6"))

	blocked = rl.ApplyAccountSchedulingThreshold(context.Background(), account)
	require.False(t, blocked)
	require.Equal(t, 1, accountRepo.modelCalls, "an active model limit should not be persisted twice")
}
