package admin

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type groupUsageSummaryRepoFake struct {
	service.UsageLogRepository
	window  usagestats.GroupUsageSummaryWindow
	results []usagestats.GroupUsageSummary
	calls   int
}

func (r *groupUsageSummaryRepoFake) GetAllGroupUsageSummary(_ context.Context, window usagestats.GroupUsageSummaryWindow) ([]usagestats.GroupUsageSummary, error) {
	r.calls++
	r.window = window
	return r.results, nil
}

func TestGetUsageSummaryUsesServerTimezoneAndSerializesNullPeriods(t *testing.T) {
	gin.SetMode(gin.TestMode)
	require.NoError(t, timezone.Init("UTC"))
	t.Cleanup(func() { require.NoError(t, timezone.Init("Asia/Shanghai")) })

	zero := 0.0
	month := 1.25
	repo := &groupUsageSummaryRepoFake{results: []usagestats.GroupUsageSummary{{
		GroupID: 7, TodayCost: 2.5, TotalCost: 8.75,
		YesterdayCost: &zero, ThisWeekCost: nil, ThisMonthCost: &month,
	}}}
	dashboard := service.NewDashboardService(repo, nil, nil, &config.Config{})
	handler := NewGroupHandler(nil, dashboard, nil)
	router := gin.New()
	router.GET("/admin/groups/usage-summary", handler.GetUsageSummary)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest("GET", "/admin/groups/usage-summary?timezone=Pacific%2FAuckland", nil))

	require.Equal(t, 200, recorder.Code)
	require.Equal(t, 1, repo.calls)
	loc, err := time.LoadLocation("UTC")
	require.NoError(t, err)
	require.Equal(t, loc.String(), repo.window.SnapshotNow.Location().String())
	localDate := repo.window.SnapshotNow.In(loc)
	require.Equal(t, time.Date(localDate.Year(), localDate.Month(), localDate.Day(), 0, 0, 0, 0, loc), repo.window.TodayStart)
	require.Equal(t, repo.window.TodayStart.AddDate(0, 0, -1), repo.window.YesterdayStart)
	require.Equal(t, time.Monday, repo.window.WeekStart.Weekday())
	require.Equal(t, 1, repo.window.MonthStart.Day())
	require.True(t, repo.window.SnapshotNow.Before(repo.window.TodayStart.AddDate(0, 0, 1)))

	var body struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Len(t, body.Data, 1)
	require.Equal(t, float64(7), body.Data[0]["group_id"])
	require.Equal(t, float64(2.5), body.Data[0]["today_cost"])
	require.Equal(t, float64(8.75), body.Data[0]["total_cost"])
	require.Equal(t, float64(0), body.Data[0]["yesterday_cost"], "available true zero remains numeric zero")
	require.Nil(t, body.Data[0]["this_week_cost"], "unavailable period serializes as null")
	require.Equal(t, month, body.Data[0]["this_month_cost"])
}

func TestGroupUsageSummaryWindowUsesLocalCalendarAcrossDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)

	// Use the next day's snapshot so yesterday spans the entire local DST transition day.
	spring := groupUsageSummaryWindow(time.Date(2024, 3, 11, 12, 0, 0, 0, time.UTC), loc)
	require.Equal(t, time.Date(2024, 3, 10, 0, 0, 0, 0, loc), spring.YesterdayStart)
	require.Equal(t, 23*time.Hour, spring.TodayStart.Sub(spring.YesterdayStart))

	fall := groupUsageSummaryWindow(time.Date(2024, 11, 4, 12, 0, 0, 0, time.UTC), loc)
	require.Equal(t, time.Date(2024, 11, 3, 0, 0, 0, 0, loc), fall.YesterdayStart)
	require.Equal(t, 25*time.Hour, fall.TodayStart.Sub(fall.YesterdayStart))
}

func TestGetUsageSummaryRejectsInvalidLegacyTimezone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &groupUsageSummaryRepoFake{}
	dashboard := service.NewDashboardService(repo, nil, nil, &config.Config{})
	router := gin.New()
	router.GET("/admin/groups/usage-summary", NewGroupHandler(nil, dashboard, nil).GetUsageSummary)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest("GET", "/admin/groups/usage-summary?timezone=Not%2FAZone", nil))

	require.Equal(t, 422, recorder.Code)
	require.Zero(t, repo.calls)
}
