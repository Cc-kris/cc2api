//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type setupTokenUsageAccountRepoT38 struct {
	stubOpenAIAccountRepo
}

func (r setupTokenUsageAccountRepoT38) GetByIDs(_ context.Context, ids []int64) ([]*Account, error) {
	accounts := make([]*Account, 0, len(ids))
	for i := range r.accounts {
		for _, id := range ids {
			if r.accounts[i].ID == id {
				account := r.accounts[i]
				accounts = append(accounts, &account)
				break
			}
		}
	}
	return accounts, nil
}

func TestAccountUsageService_SetupTokenWeeklyUsageT38(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	sampledAt := now.Add(-10 * time.Minute)
	resetAt := now.Add(48 * time.Hour)
	fableResetAt := now.Add(72 * time.Hour)

	for _, scenario := range []string{"without_5h", "active_5h", "expired_5h", "zero_weekly_usage", "no_samples"} {
		t.Run(scenario, func(t *testing.T) {
			account := Account{
				ID: 8508, Platform: PlatformAnthropic, Type: AccountTypeSetupToken,
				Extra: map[string]any{
					"passive_usage_7d_utilization":    0.42,
					"passive_usage_7d_reset":          resetAt.Unix(),
					"passive_usage_7d_oi_utilization": 0.73,
					"passive_usage_7d_oi_reset":       fableResetAt.Unix(),
					"passive_usage_sampled_at":        sampledAt.Format(time.RFC3339),
				},
			}
			weeklyUtilization, fableUtilization := 42.0, 73.0
			switch scenario {
			case "active_5h":
				end := now.Add(2 * time.Hour)
				account.SessionWindowEnd = &end
				account.Extra["session_window_utilization"] = 0.15
			case "expired_5h":
				end := now.Add(-time.Hour)
				account.SessionWindowEnd = &end
				account.Extra["session_window_utilization"] = 0.95
			case "zero_weekly_usage":
				weeklyUtilization, fableUtilization = 0, 0
				account.Extra["passive_usage_7d_utilization"] = 0.0
				account.Extra["passive_usage_7d_oi_utilization"] = 0.0
			case "no_samples":
				account.Extra = nil
			}

			repo := setupTokenUsageAccountRepoT38{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}}}
			svc := &AccountUsageService{accountRepo: repo, usageLogRepo: &windowStatsStartRepo{}, cache: NewUsageCache()}
			ctx := t.Context()
			usage, err := svc.GetUsage(ctx, account.ID)
			require.NoError(t, err)
			forced, err := svc.GetUsage(ctx, account.ID, true)
			require.NoError(t, err)
			passive, err := svc.GetPassiveUsage(ctx, account.ID)
			require.NoError(t, err)
			batch, failures, err := svc.GetUsageBatch(ctx, []int64{account.ID}, true)
			require.NoError(t, err)
			require.Empty(t, failures)

			for name, result := range map[string]*UsageInfo{"explicit": usage, "forced": forced, "passive": passive, "batch": batch[account.ID]} {
				t.Run(name, func(t *testing.T) {
					require.NotNil(t, result)
					require.Equal(t, "passive", result.Source)
					if scenario == "no_samples" {
						require.Nil(t, result.SevenDay)
						require.Nil(t, result.SevenDayFable)
						require.Nil(t, result.UpdatedAt)
						return
					}
					require.NotNil(t, result.UpdatedAt)
					require.True(t, sampledAt.Equal(*result.UpdatedAt))
					require.NotNil(t, result.SevenDay)
					require.InDelta(t, weeklyUtilization, result.SevenDay.Utilization, 1e-9)
					require.NotNil(t, result.SevenDay.ResetsAt)
					require.True(t, resetAt.Equal(*result.SevenDay.ResetsAt))
					require.Positive(t, result.SevenDay.RemainingSeconds)
					require.NotNil(t, result.SevenDayFable)
					require.InDelta(t, fableUtilization, result.SevenDayFable.Utilization, 1e-9)
					require.NotNil(t, result.SevenDayFable.ResetsAt)
					require.True(t, fableResetAt.Equal(*result.SevenDayFable.ResetsAt))
					require.Positive(t, result.SevenDayFable.RemainingSeconds)
					if scenario == "active_5h" {
						require.NotNil(t, result.FiveHour)
						require.InDelta(t, 15.0, result.FiveHour.Utilization, 1e-9)
					}
				})
			}
		})
	}
}

func TestAccountUsageService_NonAnthropicSetupTokenPreservesEstimateT38(t *testing.T) {
	resetAt := time.Now().Add(time.Hour)
	account := Account{ID: 8509, Platform: PlatformOpenAI, Type: AccountTypeSetupToken, SessionWindowEnd: &resetAt, SessionWindowStatus: "allowed_warning"}
	svc := &AccountUsageService{
		accountRepo:  setupTokenUsageAccountRepoT38{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}}},
		usageLogRepo: &windowStatsStartRepo{},
		cache:        NewUsageCache(),
	}
	usage, err := svc.GetUsage(t.Context(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, usage.FiveHour)
	require.Equal(t, 80.0, usage.FiveHour.Utilization)
	require.Nil(t, usage.SevenDay)
	require.Empty(t, usage.Source)
}
