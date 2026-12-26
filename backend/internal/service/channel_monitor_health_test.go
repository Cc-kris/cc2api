//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestChannelMonitorHealthBoundaries(t *testing.T) {
	// Each row is a possible cumulative 7/15/30-day history, not disjoint buckets.
	for _, counts := range [][3]int{{0, 0, 0}, {0, 9, 10}, {9, 9, 9}, {9, 10, 20}, {10, 10, 10}, {10, 20, 20}, {20, 20, 20}} {
		for _, mode := range []string{MonitorModeActive, MonitorModePassive} {
			for _, minimum := range []int{10, 20} {
				t.Run(fmt.Sprintf("%s/min%d/%v", mode, minimum, counts), func(t *testing.T) {
					m := &ChannelMonitor{Mode: mode, PrimaryModel: "primary", ExtraModels: []string{"extra", "empty"}}
					windows := monitorAvailabilityWindows{}
					days := []int{7, 15, 30}
					for i, day := range days {
						windows[day] = map[string]*ChannelMonitorAvailability{"extra": {Model: "extra", TotalChecks: 20, AvailabilityPct: 0}}
						if n := counts[i]; n > 0 {
							windows[day]["primary"] = &ChannelMonitorAvailability{Model: "primary", TotalChecks: n, OperationalChecks: n - 1, AvailabilityPct: float64(n-1) * 100 / float64(n)}
						}
					}
					latest := []*ChannelMonitorLatest{{Model: "primary", Status: "degraded"}, {Model: "extra", Status: "failed"}}
					summary := buildStatusSummary(m, indexLatestByModel(latest), windows, minimum)
					detail := mergeModelDetails(m, latest, windows, minimum)
					require.Len(t, detail, 3)
					require.Len(t, summary.ExtraModels, 2)
					require.Equal(t, "degraded", summary.PrimaryStatus)
					require.Equal(t, "degraded", detail[0].LatestStatus)
					require.Equal(t, "failed", summary.ExtraModels[0].Status)
					require.Equal(t, summary.HealthWindows, detail[0].HealthWindows)
					require.Equal(t, summary.ExtraModels[0].HealthWindows, detail[1].HealthWindows)
					require.Equal(t, summary.ExtraModels[1].HealthWindows, detail[2].HealthWindows)
					legacy := []float64{detail[0].Availability7d, detail[0].Availability15d, detail[0].Availability30d}
					require.Equal(t, legacy[0], summary.Availability7d)
					require.Len(t, summary.HealthWindows, 3)
					for i, day := range days {
						n := counts[i]
						if n > 0 {
							require.Equal(t, windows[day]["primary"].AvailabilityPct, legacy[i])
						} else {
							require.Zero(t, legacy[i])
						}
						want := MonitorHealthWindow{Days: day, SampleCount: n, MinimumSample: minimum, Status: "unknown"}
						if n >= minimum {
							want.Status = "known"
							want.AvailabilityPct = &legacy[i]
						}
						require.Equal(t, want, summary.HealthWindows[i])
						zero := 0.0
						require.Equal(t, MonitorHealthWindow{Days: day, Status: "known", AvailabilityPct: &zero, SampleCount: 20, MinimumSample: minimum}, detail[1].HealthWindows[i])
						require.Equal(t, MonitorHealthWindow{Days: day, Status: "unknown", MinimumSample: minimum}, detail[2].HealthWindows[i])
					}
				})
			}
		}
	}
}

func TestChannelMonitorHealthInvalidAvailability(t *testing.T) {
	for _, pct := range []float64{-1, 101, math.NaN(), math.Inf(1), math.Inf(-1)} {
		m := &ChannelMonitor{Mode: MonitorModePassive, PrimaryModel: "m"}
		windows := monitorAvailabilityWindows{}
		for _, days := range []int{7, 15, 30} {
			windows[days] = map[string]*ChannelMonitorAvailability{"m": {TotalChecks: 10, AvailabilityPct: pct}}
		}
		summary := buildStatusSummary(m, nil, windows, 10)
		detail := mergeModelDetails(m, nil, windows, 10)
		require.Equal(t, summary.HealthWindows, detail[0].HealthWindows)
		for i, days := range []int{7, 15, 30} {
			require.Equal(t, MonitorHealthWindow{Days: days, Status: "unknown", SampleCount: 10, MinimumSample: 10}, summary.HealthWindows[i])
		}
		_, err := json.Marshal([]any{summary, detail})
		require.NoError(t, err)
	}
}

type monitorHealthBatchRepo struct {
	ChannelMonitorRepository
	calls []int
}

func (r *monitorHealthBatchRepo) ListLatestForMonitorIDs(context.Context, []int64) (map[int64][]*ChannelMonitorLatest, error) {
	return map[int64][]*ChannelMonitorLatest{2: {{Model: "shared", Status: "degraded"}}}, nil
}

func (r *monitorHealthBatchRepo) ComputeAvailabilityForMonitors(_ context.Context, ids []int64, days int) (map[int64][]*ChannelMonitorAvailability, error) {
	r.calls = append(r.calls, days)
	if days == 15 {
		return nil, errors.New("one unavailable window")
	}
	rows := make(map[int64][]*ChannelMonitorAvailability)
	for _, id := range ids {
		count := int(id) * 10
		rows[id] = []*ChannelMonitorAvailability{{Model: "shared", TotalChecks: count, OperationalChecks: count, AvailabilityPct: 100}}
	}
	return rows, nil
}

func TestChannelMonitorHealthBatchIsolation(t *testing.T) {
	repo := &monitorHealthBatchRepo{}
	settings := &channelMonitorQuotaMemRepo{values: map[string]string{SettingKeyChannelMonitorHealthMinimumSample: "20"}}
	svc := ProvideChannelMonitorService(repo, nil, nil, nil, NewSettingService(settings, &config.Config{}))
	monitors := []*ChannelMonitor{
		{ID: 1, PrimaryModel: "shared", Mode: MonitorModeActive},
		{ID: 2, PrimaryModel: "shared", Mode: MonitorModePassive},
		{ID: 3, PrimaryModel: "shared", Mode: MonitorModeQuota},
	}
	out := svc.BatchMonitorStatusSummary(context.Background(), monitors)
	require.Equal(t, []int{7, 15, 30}, repo.calls)
	require.Equal(t, "degraded", out[2].PrimaryStatus)
	for _, m := range monitors {
		require.Equal(t, MonitorHealthWindow{Days: 15, Status: "unknown", MinimumSample: 20}, out[m.ID].HealthWindows[1])
	}
	pct := 100.0
	for i, days := range map[int]int{0: 7, 2: 30} {
		require.Equal(t, MonitorHealthWindow{Days: days, Status: "unknown", SampleCount: 10, MinimumSample: 20}, out[1].HealthWindows[i])
		require.Equal(t, MonitorHealthWindow{Days: days, Status: "known", SampleCount: 20, MinimumSample: 20, AvailabilityPct: &pct}, out[2].HealthWindows[i])
		require.Equal(t, MonitorHealthWindow{Days: days, Status: "unknown", MinimumSample: 20}, out[3].HealthWindows[i])
	}
}

func TestChannelMonitorHealthMinimumSampleFallback(t *testing.T) {
	ctx := context.Background()
	repo := &channelMonitorQuotaMemRepo{values: map[string]string{}}
	svc := NewSettingService(repo, &config.Config{})
	require.Equal(t, 10, svc.GetChannelMonitorHealthMinimumSample(ctx))
	for value, want := range map[string]int{"": 10, "bad": 10, "1.5": 10, "0": 10, "-10": 10, "1001": 10, "1": 1, "20": 20, "1000": 1000} {
		repo.values[SettingKeyChannelMonitorHealthMinimumSample] = value
		require.Equal(t, want, svc.GetChannelMonitorHealthMinimumSample(ctx))
		settings, err := svc.GetAllSettings(ctx)
		require.NoError(t, err)
		require.Equal(t, want, settings.ChannelMonitorHealthMinimumSample)
	}
	repo.values[SettingKeyChannelMonitorHealthMinimumSample] = "20"
	repo.err = errors.New("read failed")
	require.Equal(t, 10, svc.GetChannelMonitorHealthMinimumSample(ctx))
}
