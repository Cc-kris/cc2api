//go:build unit

package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAIQuotaHeadroomFactorCanonicalQuotaWindows(t *testing.T) {
	now := time.Now().UTC()
	shortMins, longMins := 300, 10080
	shortReset, longReset := 3600, 86400
	shortUsed, longUsed := 96.0, 25.0
	for _, primaryIs5h := range []bool{true, false} {
		name := "primary_is_7d"
		snapshot := &OpenAICodexUsageSnapshot{
			PrimaryUsedPercent: &longUsed, PrimaryWindowMinutes: &longMins, PrimaryResetAfterSeconds: &longReset,
			SecondaryUsedPercent: &shortUsed, SecondaryWindowMinutes: &shortMins, SecondaryResetAfterSeconds: &shortReset,
		}
		if primaryIs5h {
			name = "primary_is_5h"
			snapshot = &OpenAICodexUsageSnapshot{
				PrimaryUsedPercent: &shortUsed, PrimaryWindowMinutes: &shortMins, PrimaryResetAfterSeconds: &shortReset,
				SecondaryUsedPercent: &longUsed, SecondaryWindowMinutes: &longMins, SecondaryResetAfterSeconds: &longReset,
			}
		}
		t.Run(name, func(t *testing.T) {
			for _, rawOnly := range []bool{false, true} {
				fields := "canonical_and_raw"
				if rawOnly {
					fields = "raw_only"
				}
				t.Run(fields, func(t *testing.T) {
					extra := buildCodexUsageExtraUpdates(snapshot, now)
					if rawOnly {
						for key := range extra {
							if strings.HasPrefix(key, "codex_5h_") || strings.HasPrefix(key, "codex_7d_") {
								delete(extra, key)
							}
						}
					}
					// 周余量 75%，5h 余量低于 10% 时沿用现有的减半规则。
					require.InDelta(t, 0.375, openAIQuotaHeadroomFactor(&Account{Extra: extra}, now), 1e-9)
				})
			}
		})
	}
}

func TestOpenAIQuotaHeadroomFactorCanonicalQuotaPrecedence(t *testing.T) {
	now := time.Now().UTC()
	extra := map[string]any{
		"codex_primary_used_percent":   40.0,
		"codex_secondary_used_percent": 20.0,
		"codex_usage_updated_at":       now.Format(time.RFC3339),
	}
	// 没有窗口长度的历史数据仍沿用 primary=7d、secondary=5h。
	require.InDelta(t, 0.6, openAIQuotaHeadroomFactor(&Account{Extra: extra}, now), 1e-9)
	extra["codex_7d_used_percent"] = 80.0
	extra["codex_5h_used_percent"] = 10.0
	require.InDelta(t, 0.2, openAIQuotaHeadroomFactor(&Account{Extra: extra}, now), 1e-9)

	// 规范窗口有效时，不应被另一个原始窗口的过期时间误判为已重置。
	extra["codex_7d_reset_at"] = now.Add(time.Hour).Format(time.RFC3339)
	extra["codex_primary_reset_at"] = now.Add(-time.Minute).Format(time.RFC3339)
	require.InDelta(t, 0.2, openAIQuotaHeadroomFactor(&Account{Extra: extra}, now), 1e-9)
	extra["codex_7d_reset_at"] = now.Add(-time.Minute).Format(time.RFC3339)
	require.Equal(t, openAIQuotaHeadroomNeutralFactor, openAIQuotaHeadroomFactor(&Account{Extra: extra}, now))
}

func TestOpenAIQuotaHeadroomFactorCanonicalQuotaRawWindowReset(t *testing.T) {
	now := time.Now().UTC()
	extra := map[string]any{
		"codex_primary_used_percent":   96.0,
		"codex_primary_window_minutes": 300,
		"codex_primary_reset_at":       now.Add(-time.Minute).Format(time.RFC3339),
		"codex_secondary_used_percent": 25.0,
		"codex_secondary_reset_at":     now.Add(time.Hour).Format(time.RFC3339),
		"codex_usage_updated_at":       now.Add(-time.Hour).Format(time.RFC3339),
	}
	require.InDelta(t, 0.75, openAIQuotaHeadroomFactor(&Account{Extra: extra}, now), 1e-9)
	extra["codex_secondary_reset_at"] = now.Add(-time.Minute).Format(time.RFC3339)
	require.Equal(t, openAIQuotaHeadroomNeutralFactor, openAIQuotaHeadroomFactor(&Account{Extra: extra}, now))
}

func TestOpenAISchedulerCanonicalQuotaResetScoresMatchPreview(t *testing.T) {
	now := time.Now().UTC()
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Reset = 1
	accounts := []Account{
		{ID: 1, Platform: PlatformOpenAI, GroupIDs: []int64{9}, Extra: map[string]any{"codex_5h_reset_at": now.Add(10 * time.Minute).Format(time.RFC3339)}},
		{ID: 2, Platform: PlatformOpenAI, GroupIDs: []int64{9}, Extra: map[string]any{"codex_5h_reset_at": now.Add(4 * time.Hour).Format(time.RFC3339)}},
	}
	ptrs := []*Account{&accounts[0], &accounts[1]}
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg}}
	plan := scheduler.buildOpenAIAccountLoadPlan(OpenAIAccountScheduleRequest{}, ptrs, nil)
	scores := map[int64]float64{}
	for _, c := range plan.candidates {
		scores[c.account.ID] = c.score
	}
	require.InDelta(t, 1, scores[1]-scores[2], 1e-9)

	rl := &RateLimitService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}}
	preview := rl.PreviewOpenAISchedulerScores(context.Background(), accounts, nil)
	require.Len(t, preview[1], 1)
	require.Len(t, preview[2], 1)
	require.InDelta(t, scores[1], preview[1][0].Score, 1e-9)
	require.InDelta(t, scores[2], preview[2][0].Score, 1e-9)
}

func TestOpenAISchedulingResetWindowEndCanonicalQuota(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	updated := now.Add(-30 * time.Minute)
	account := &Account{Extra: map[string]any{
		"codex_usage_updated_at":       updated.Format(time.RFC3339),
		"codex_5h_reset_after_seconds": 3600,
	}}
	end, ok := openAISchedulingResetWindowEnd(account, now)
	require.True(t, ok)
	require.Equal(t, updated.Add(time.Hour), end)

	account.Extra["codex_5h_reset_at"] = now.Add(10 * time.Minute).Format(time.RFC3339)
	end, ok = openAISchedulingResetWindowEnd(account, now)
	require.True(t, ok)
	require.Equal(t, now.Add(10*time.Minute), end)

	delete(account.Extra, "codex_5h_reset_at")
	account.Extra["codex_5h_reset_after_seconds"] = 60
	_, ok = openAISchedulingResetWindowEnd(account, now)
	require.False(t, ok)
	account.Extra["codex_5h_reset_after_seconds"] = 3600
	delete(account.Extra, "codex_usage_updated_at")
	_, ok = openAISchedulingResetWindowEnd(account, now)
	require.False(t, ok, "缺少采样时间时不能把相对倒计时锚定到当前时间")
	account.Extra["codex_usage_updated_at"] = "invalid"
	_, ok = openAISchedulingResetWindowEnd(account, now)
	require.False(t, ok)

	sessionEnd := now.Add(2 * time.Hour)
	account.SessionWindowEnd = &sessionEnd
	end, ok = openAISchedulingResetWindowEnd(account, now)
	require.True(t, ok)
	require.Equal(t, sessionEnd, end)
	_, ok = openAISchedulingResetWindowEnd(nil, now)
	require.False(t, ok)
}

func TestOpenAIScheduler_T09_RawOnlyCanonical5hResetScoresMatchCanonicalAndPreview(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	soon := now.Add(15 * time.Minute)
	later := now.Add(4 * time.Hour)
	weekLater := now.Add(5 * 24 * time.Hour)
	updated := now.Add(-20 * time.Minute)

	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Reset = 1

	scoreAccounts := func(accounts []Account) map[int64]float64 {
		ptrs := make([]*Account, len(accounts))
		for i := range accounts {
			ptrs[i] = &accounts[i]
		}
		scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg}}
		plan := scheduler.buildOpenAIAccountLoadPlan(OpenAIAccountScheduleRequest{}, ptrs, nil)
		scores := make(map[int64]float64, len(plan.candidates))
		for _, c := range plan.candidates {
			scores[c.account.ID] = c.score
		}
		return scores
	}

	canonicalAccounts := []Account{
		{ID: 1, Platform: PlatformOpenAI, GroupIDs: []int64{9}, Extra: map[string]any{"codex_5h_reset_at": soon.Format(time.RFC3339)}},
		{ID: 2, Platform: PlatformOpenAI, GroupIDs: []int64{9}, Extra: map[string]any{"codex_5h_reset_at": later.Format(time.RFC3339)}},
	}
	wantScores := scoreAccounts(canonicalAccounts)
	require.InDelta(t, 1.0, wantScores[1]-wantScores[2], 1e-9)

	variants := []struct {
		name     string
		accounts []Account
	}{
		{
			name: "raw primary=5h with used_percent",
			accounts: []Account{
				{
					ID: 1, Platform: PlatformOpenAI, GroupIDs: []int64{9},
					Extra: map[string]any{
						"codex_primary_used_percent":     40.0,
						"codex_primary_window_minutes":   300,
						"codex_primary_reset_at":         soon.Format(time.RFC3339),
						"codex_secondary_used_percent":   20.0,
						"codex_secondary_window_minutes": 10080,
						"codex_secondary_reset_at":       weekLater.Format(time.RFC3339),
						"codex_usage_updated_at":         updated.Format(time.RFC3339),
					},
				},
				{
					ID: 2, Platform: PlatformOpenAI, GroupIDs: []int64{9},
					Extra: map[string]any{
						"codex_primary_used_percent":     40.0,
						"codex_primary_window_minutes":   300,
						"codex_primary_reset_at":         later.Format(time.RFC3339),
						"codex_secondary_used_percent":   20.0,
						"codex_secondary_window_minutes": 10080,
						"codex_secondary_reset_at":       weekLater.Format(time.RFC3339),
						"codex_usage_updated_at":         updated.Format(time.RFC3339),
					},
				},
			},
		},
		{
			name: "raw primary=5h reset-only without used_percent",
			accounts: []Account{
				{
					ID: 1, Platform: PlatformOpenAI, GroupIDs: []int64{9},
					Extra: map[string]any{
						"codex_primary_window_minutes": 300,
						"codex_primary_reset_at":       soon.Format(time.RFC3339),
					},
				},
				{
					ID: 2, Platform: PlatformOpenAI, GroupIDs: []int64{9},
					Extra: map[string]any{
						"codex_primary_window_minutes": 300,
						"codex_primary_reset_at":       later.Format(time.RFC3339),
					},
				},
			},
		},
		{
			name: "raw secondary=5h with primary=7d",
			accounts: []Account{
				{
					ID: 1, Platform: PlatformOpenAI, GroupIDs: []int64{9},
					Extra: map[string]any{
						"codex_primary_used_percent":     20.0,
						"codex_primary_window_minutes":   10080,
						"codex_primary_reset_at":         weekLater.Format(time.RFC3339),
						"codex_secondary_used_percent":   40.0,
						"codex_secondary_window_minutes": 300,
						"codex_secondary_reset_at":       soon.Format(time.RFC3339),
						"codex_usage_updated_at":         updated.Format(time.RFC3339),
					},
				},
				{
					ID: 2, Platform: PlatformOpenAI, GroupIDs: []int64{9},
					Extra: map[string]any{
						"codex_primary_used_percent":     20.0,
						"codex_primary_window_minutes":   10080,
						"codex_primary_reset_at":         weekLater.Format(time.RFC3339),
						"codex_secondary_used_percent":   40.0,
						"codex_secondary_window_minutes": 300,
						"codex_secondary_reset_at":       later.Format(time.RFC3339),
						"codex_usage_updated_at":         updated.Format(time.RFC3339),
					},
				},
			},
		},
		{
			name: "raw primary=5h reset_after_seconds anchored to updated_at",
			accounts: []Account{
				{
					ID: 1, Platform: PlatformOpenAI, GroupIDs: []int64{9},
					Extra: map[string]any{
						"codex_primary_window_minutes":      300,
						"codex_primary_reset_after_seconds": int(soon.Sub(updated).Seconds()),
						"codex_usage_updated_at":            updated.Format(time.RFC3339),
					},
				},
				{
					ID: 2, Platform: PlatformOpenAI, GroupIDs: []int64{9},
					Extra: map[string]any{
						"codex_primary_window_minutes":      300,
						"codex_primary_reset_after_seconds": int(later.Sub(updated).Seconds()),
						"codex_usage_updated_at":            updated.Format(time.RFC3339),
					},
				},
			},
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			end1, ok1 := openAISchedulingResetWindowEnd(&tc.accounts[0], now)
			require.True(t, ok1)
			require.Equal(t, soon, end1)
			end2, ok2 := openAISchedulingResetWindowEnd(&tc.accounts[1], now)
			require.True(t, ok2)
			require.Equal(t, later, end2)

			gotScores := scoreAccounts(tc.accounts)
			require.InDelta(t, wantScores[1], gotScores[1], 1e-6)
			require.InDelta(t, wantScores[2], gotScores[2], 1e-6)

			rl := &RateLimitService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: tc.accounts}}
			preview := rl.PreviewOpenAISchedulerScores(context.Background(), tc.accounts, nil)
			require.Len(t, preview[1], 1)
			require.Len(t, preview[2], 1)
			require.InDelta(t, gotScores[1], preview[1][0].Score, 1e-6)
			require.InDelta(t, gotScores[2], preview[2][0].Score, 1e-6)
		})
	}

	t.Run("raw 7d-only window is not misclassified as 5h reset", func(t *testing.T) {
		acc := &Account{Extra: map[string]any{
			"codex_primary_window_minutes": 10080,
			"codex_primary_reset_at":       weekLater.Format(time.RFC3339),
		}}
		_, ok := openAISchedulingResetWindowEnd(acc, now)
		require.False(t, ok)
	})
}
