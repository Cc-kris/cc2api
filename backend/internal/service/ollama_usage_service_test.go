package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

type ollamaUsageRepoStub struct{ UsageLogRepository }

func (ollamaUsageRepoStub) GetAccountWindowStats(context.Context, int64, time.Time) (*usagestats.AccountStats, error) {
	return &usagestats.AccountStats{Requests: 3, Tokens: 120}, nil
}

func TestOllamaCloudUsageReadback(t *testing.T) {
	for _, platform := range []string{PlatformOllama, PlatformKimi, PlatformOpenAI} {
		t.Run(platform, func(t *testing.T) {
			account := ollamaAccountWithKey(7, platform, "https://ollama.com", "readback-key")
			fetched := time.Now().Add(-time.Minute)
			reset := fetched.Add(2 * time.Hour)
			repo := &ollamaProbeTestRepo{snap: &OllamaCloudUsageSnapshot{
				AccountID: account.ID, Generation: 1, KeyGroup: OllamaCloudUsageKeyGroup(account),
				Status: OllamaCloudUsageStatusOK, FetchedAt: &fetched,
				FiveHour: &OllamaCloudUsageWindow{UsedPercent: 42, ResetAt: &reset},
				SevenDay: &OllamaCloudUsageWindow{UsedPercent: 12},
			}}
			svc := &AccountUsageService{usageLogRepo: ollamaUsageRepoStub{}, ollamaCloudSnapshots: repo}
			ctx := context.Background()
			usage, err := svc.getUsageForAccount(ctx, account, false, false)
			require.NoError(t, err)
			require.Equal(t, "official", usage.Source)
			require.Equal(t, fetched, *usage.UpdatedAt)
			require.Equal(t, float64(42), usage.FiveHour.Utilization)
			require.Equal(t, reset, *usage.FiveHour.ResetsAt)
			require.Equal(t, float64(12), usage.SevenDay.Utilization)

			account.Credentials["api_key"] = "rotated-key"
			usage, err = svc.getUsageForAccount(ctx, account, false, false)
			require.NoError(t, err)
			require.Equal(t, "estimate", usage.Source)
			require.EqualValues(t, 3, usage.FiveHour.WindowStats.Requests)
			require.Nil(t, usage.SevenDay)
		})
	}
}

func TestOllamaUsageServiceReturnsExplicitLocalSnapshot(t *testing.T) {
	usage, err := NewOllamaUsageService(ollamaUsageRepoStub{}).GetUsage(context.Background(), 7, time.Unix(1, 0))
	require.NoError(t, err)
	require.Equal(t, "passive", usage.Source)
	require.EqualValues(t, 3, usage.FiveHour.WindowStats.Requests)
	require.EqualValues(t, 120, usage.FiveHour.WindowStats.Tokens)
}
