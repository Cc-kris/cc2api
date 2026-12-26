//go:build unit

package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type monitorHealthRepo struct {
	service.ChannelMonitorRepository
	monitor *service.ChannelMonitor
	batches []int
}

func (r *monitorHealthRepo) List(context.Context, service.ChannelMonitorListParams) ([]*service.ChannelMonitor, int64, error) {
	return []*service.ChannelMonitor{r.monitor}, 1, nil
}
func (r *monitorHealthRepo) ListEnabled(context.Context) ([]*service.ChannelMonitor, error) {
	return []*service.ChannelMonitor{r.monitor}, nil
}
func (r *monitorHealthRepo) GetByID(context.Context, int64) (*service.ChannelMonitor, error) {
	return r.monitor, nil
}
func (r *monitorHealthRepo) ListLatestPerModel(context.Context, int64) ([]*service.ChannelMonitorLatest, error) {
	ping := 12
	return []*service.ChannelMonitorLatest{{Model: "main", Status: "degraded", PingLatencyMs: &ping}, {Model: "other", Status: "operational"}}, nil
}
func (r *monitorHealthRepo) ListLatestForMonitorIDs(ctx context.Context, ids []int64) (map[int64][]*service.ChannelMonitorLatest, error) {
	rows, err := r.ListLatestPerModel(ctx, ids[0])
	return map[int64][]*service.ChannelMonitorLatest{ids[0]: rows}, err
}
func (r *monitorHealthRepo) ListRecentHistoryForMonitors(context.Context, []int64, map[int64]string, int) (map[int64][]*service.ChannelMonitorHistoryEntry, error) {
	return nil, nil
}
func (r *monitorHealthRepo) ComputeAvailability(_ context.Context, _ int64, days int) ([]*service.ChannelMonitorAvailability, error) {
	count := map[int]int{7: 10, 15: 20, 30: 40}[days]
	return []*service.ChannelMonitorAvailability{
		{Model: "main", TotalChecks: count, OperationalChecks: count - 1, AvailabilityPct: 100 - 100/float64(count)},
		{Model: "other", TotalChecks: 20, OperationalChecks: 20, AvailabilityPct: 100},
	}, nil
}
func (r *monitorHealthRepo) ComputeAvailabilityForMonitors(ctx context.Context, ids []int64, days int) (map[int64][]*service.ChannelMonitorAvailability, error) {
	r.batches = append(r.batches, days)
	rows, err := r.ComputeAvailability(ctx, ids[0], days)
	return map[int64][]*service.ChannelMonitorAvailability{ids[0]: rows}, err
}

type monitorHealthUsage struct{ state string }

func (u monitorHealthUsage) GetUsage(context.Context, int64, ...bool) (*service.UsageInfo, error) {
	return &service.UsageInfo{Source: "private-source", GrokQuotaSnapshotState: u.state, FiveHour: &service.UsageProgress{Utilization: 42}}, nil
}

func TestChannelMonitorHealthEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ mode, state string }{{service.MonitorModeActive, ""}, {service.MonitorModePassive, ""}, {service.MonitorModeQuota, "fresh"}, {service.MonitorModeQuota, "degraded"}} {
		t.Run(tc.mode+"/"+tc.state, func(t *testing.T) {
			accountID := int64(1234567)
			repo := &monitorHealthRepo{monitor: &service.ChannelMonitor{ID: 1, Enabled: true, Mode: tc.mode, PrimaryModel: "main", ExtraModels: []string{"other"}, AccountID: &accountID}}
			settingsRepo := &channelMonitorUserQuotaSettingRepo{values: map[string]string{service.SettingKeyChannelMonitorPublicEnabled: "true", service.SettingKeyChannelMonitorShowQuota: "true", service.SettingKeyChannelMonitorHealthMinimumSample: "20"}}
			settings := service.NewSettingService(settingsRepo, nil)
			svc := service.ProvideChannelMonitorService(repo, nil, nil, nil, settings)
			minSample := 20
			quota := tc.mode == service.MonitorModeQuota
			if quota {
				// Deliberately keep historical probes from the previous mode.
				svc = service.NewChannelMonitorService(repo, nil, nil, monitorHealthUsage{tc.state})
				minSample = 10
				delete(settingsRepo.values, service.SettingKeyChannelMonitorHealthMinimumSample)
			}
			a := admin.NewChannelMonitorHandler(svc, settings)
			u := NewChannelMonitorUserHandler(svc, settings)
			router := gin.New()
			router.GET("/admin/channel-monitors", a.List)
			router.GET("/admin/channel-monitors/:id", a.Get)
			router.GET("/channel-monitors", u.List)
			router.GET("/channel-monitors/:id/status", u.GetStatus)
			get := func(path string) gjson.Result {
				t.Helper()
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				require.Equal(t, 200, rec.Code)
				data := gjson.GetBytes(rec.Body.Bytes(), "data")
				require.True(t, data.Exists())
				return data
			}
			checkWindows := func(model gjson.Result, extra bool) {
				t.Helper()
				windows := model.Get("health_windows").Array()
				require.Len(t, windows, 3)
				for i, days := range []int{7, 15, 30} {
					n := []int{10, 20, 40}[i]
					pct := []string{"90", "95", "97.5"}[i]
					if extra {
						n, pct = 20, "100"
					}
					if quota {
						n = 0
					}
					status := "known"
					if n < minSample {
						status, pct = "unknown", "null"
					}
					require.JSONEq(t, fmt.Sprintf(`{"days":%d,"status":%q,"availability_pct":%s,"sample_count":%d,"minimum_sample":%d}`, days, status, pct, n, minSample), windows[i].Raw)
				}
			}
			adminList := get("/admin/channel-monitors").Get("items.0")
			adminGet := get("/admin/channel-monitors/1")
			for _, item := range []gjson.Result{adminList, adminGet} {
				checkWindows(item, false)
				require.JSONEq(t, `["other"]`, item.Get("extra_models").Raw)
				checkWindows(item.Get("extra_models_status.0"), true)
				if quota {
					require.Equal(t, tc.state, item.Get("quota_snapshot.state").String())
					require.Equal(t, "42", item.Get("quota_snapshot.quota_summary.0.utilization").Raw)
				}
			}
			repo.monitor.APIKey = "never-public"
			list := get("/channel-monitors").Get("items.0")
			status := get("/channel-monitors/1/status")
			require.Equal(t, []int{7, 15, 30, 7, 15, 30, 7, 15, 30}, repo.batches)
			for _, item := range []gjson.Result{list, adminList} {
				require.Equal(t, "degraded", item.Get("primary_status").String())
				require.Equal(t, "90", item.Get("availability_7d").Raw)
			}
			require.Equal(t, "12", list.Get("primary_ping_latency_ms").Raw)
			checkWindows(list, false)
			checkWindows(list.Get("extra_models.0"), true)
			checkWindows(status.Get("models.0"), false)
			checkWindows(status.Get("models.1"), true)
			require.Equal(t, "degraded", status.Get("models.0.latest_status").String())
			for key, want := range map[string]string{"availability_7d": "90", "availability_15d": "95", "availability_30d": "97.5"} {
				require.Equal(t, want, status.Get("models.0."+key).Raw)
			}
			for _, item := range []gjson.Result{list, status} {
				for _, private := range []string{"account_id", "1234567", "api_key", "credentials", "never-public", "raw_extra", "provider_balance", "quota_snapshot", "financial", "private-source", "grok_billing"} {
					require.NotContains(t, item.Raw, private)
				}
				if quota {
					require.JSONEq(t, `[{"window":"5h","utilization":42,"resets_at":null}]`, item.Get("quota_summary").Raw)
				} else {
					require.False(t, item.Get("quota_summary").Exists())
				}
			}
			settingsRepo.values[service.SettingKeyChannelMonitorShowQuota] = "false"
			hidden := get("/channel-monitors/1/status")
			require.False(t, hidden.Get("quota_summary").Exists())
			checkWindows(hidden.Get("models.0"), false)
		})
	}
}
