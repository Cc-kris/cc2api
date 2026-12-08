package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestRequestLogRetention_DisabledAggregationDefaultsToZeroAndSkipsCleanup(t *testing.T) {
	repo := &dashboardAggregationRepoTestStub{}
	settings := newRuntimeSettingRepoStub()
	svc := NewDashboardAggregationService(repo, nil, &config.Config{
		DashboardAgg: config.DashboardAggregationConfig{
			Enabled: false,
			Retention: config.DashboardAggregationRetentionConfig{
				UsageLogsDays:         90,
				UsageBillingDedupDays: 365,
				HourlyDays:            30,
				DailyDays:             365,
			},
		},
	})
	svc.settingRepo = settings

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	svc.maybeCleanupRetention(context.Background(), now)

	require.Equal(t, 0, repo.cleanupAggregateCalls)
	require.Equal(t, 0, repo.cleanupUsageCalls)
	require.Equal(t, 0, repo.cleanupDedupCalls)
	require.NotNil(t, svc.lastRetentionCleanup.Load())
}

func TestRequestLogRetention_ExplicitSettingWorksWhenAggregationDisabled(t *testing.T) {
	repo := &dashboardAggregationRepoTestStub{}
	settings := newRuntimeSettingRepoStub()
	settings.values[SettingKeyOpsRuntimeLogConfig] = `{"request_retention_days":14}`
	svc := NewDashboardAggregationService(repo, nil, &config.Config{
		DashboardAgg: config.DashboardAggregationConfig{
			Enabled: false,
			Retention: config.DashboardAggregationRetentionConfig{
				UsageLogsDays:         90,
				UsageBillingDedupDays: 7,
				HourlyDays:            30,
				DailyDays:             365,
			},
		},
	})
	svc.settingRepo = settings

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	svc.maybeCleanupRetention(context.Background(), now)

	require.Equal(t, 0, repo.cleanupAggregateCalls)
	require.Equal(t, 1, repo.cleanupUsageCalls)
	require.Equal(t, 1, repo.cleanupDedupCalls)
	require.Equal(t, now.AddDate(0, 0, -14), repo.cleanupUsageCutoff)
	// dedupDays must be at least max(dedupDays, usageDays).
	require.Equal(t, now.AddDate(0, 0, -14), repo.cleanupDedupCutoff)
}

func TestRequestLogRetention_ZeroKeepsUsageAndDedupForever(t *testing.T) {
	repo := &dashboardAggregationRepoTestStub{}
	settings := newRuntimeSettingRepoStub()
	settings.values[SettingKeyOpsRuntimeLogConfig] = `{"request_retention_days":0}`
	svc := NewDashboardAggregationService(repo, nil, &config.Config{
		DashboardAgg: config.DashboardAggregationConfig{
			Enabled: true,
			Retention: config.DashboardAggregationRetentionConfig{
				UsageLogsDays:         90,
				UsageBillingDedupDays: 365,
				HourlyDays:            30,
				DailyDays:             365,
			},
		},
	})
	svc.settingRepo = settings

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	svc.maybeCleanupRetention(context.Background(), now)

	require.Equal(t, 1, repo.cleanupAggregateCalls)
	require.Equal(t, 0, repo.cleanupUsageCalls)
	require.Equal(t, 0, repo.cleanupDedupCalls)
}

func TestRequestLogRetention_SettingsReadFailureSkipsCleanup(t *testing.T) {
	repo := &dashboardAggregationRepoTestStub{}
	settings := newRuntimeSettingRepoStub()
	settings.getValueFn = func(key string) (string, error) {
		return "", errors.New("db unavailable")
	}
	svc := NewDashboardAggregationService(repo, nil, &config.Config{
		DashboardAgg: config.DashboardAggregationConfig{
			Enabled: true,
			Retention: config.DashboardAggregationRetentionConfig{
				UsageLogsDays:         7,
				UsageBillingDedupDays: 365,
				HourlyDays:            30,
				DailyDays:             365,
			},
		},
	})
	svc.settingRepo = settings

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	svc.maybeCleanupRetention(context.Background(), now)

	require.Equal(t, 0, repo.cleanupAggregateCalls)
	require.Equal(t, 0, repo.cleanupUsageCalls)
	require.Equal(t, 0, repo.cleanupDedupCalls)
	require.Nil(t, svc.lastRetentionCleanup.Load())
}

func TestRequestLogRetention_InvalidJSONOrOutOfRangeSkipsCleanup(t *testing.T) {
	for _, raw := range []string{`{invalid`, `{"request_retention_days":-1}`, `{"request_retention_days":3651}`} {
		repo := &dashboardAggregationRepoTestStub{}
		settings := newRuntimeSettingRepoStub()
		settings.values[SettingKeyOpsRuntimeLogConfig] = raw
		svc := NewDashboardAggregationService(repo, nil, &config.Config{
			DashboardAgg: config.DashboardAggregationConfig{
				Enabled: true,
				Retention: config.DashboardAggregationRetentionConfig{
					UsageLogsDays:         7,
					UsageBillingDedupDays: 365,
				},
			},
		})
		svc.settingRepo = settings

		svc.maybeCleanupRetention(context.Background(), time.Now().UTC())

		require.Equal(t, 0, repo.cleanupUsageCalls, "raw=%s", raw)
		require.Nil(t, svc.lastRetentionCleanup.Load(), "raw=%s", raw)
	}
}

func TestRequestLogRetention_NilRequestRetentionDaysPreservesExisting(t *testing.T) {
	repo := newRuntimeSettingRepoStub()
	existingDays := 180
	repo.values[SettingKeyOpsRuntimeLogConfig] = `{"level":"info","enable_sampling":false,"sampling_initial":100,"sampling_thereafter":100,"caller":true,"stacktrace_level":"error","retention_days":30,"request_retention_days":180}`
	svc := &OpsService{
		settingRepo: repo,
		cfg: &config.Config{
			DashboardAgg: config.DashboardAggregationConfig{
				Enabled: true,
				Retention: config.DashboardAggregationRetentionConfig{
					UsageLogsDays: 90,
				},
			},
		},
	}

	updated, err := svc.UpdateRuntimeLogConfig(context.Background(), &OpsRuntimeLogConfig{
		Level:                "info",
		EnableSampling:       false,
		SamplingInitial:      100,
		SamplingNext:         100,
		Caller:               true,
		StacktraceLevel:      "error",
		RetentionDays:        30,
		RequestRetentionDays: nil,
	}, 1)
	require.NoError(t, err)
	require.NotNil(t, updated.RequestRetentionDays)
	require.Equal(t, existingDays, *updated.RequestRetentionDays)
}
