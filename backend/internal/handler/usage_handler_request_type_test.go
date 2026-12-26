package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type userUsageRepoCapture struct {
	service.UsageLogRepository
	listParams         pagination.PaginationParams
	listFilters        usagestats.UsageLogFilters
	statsFilters       usagestats.UsageLogFilters
	trendFilters       usagestats.UsageLogFilters
	modelFilters       usagestats.UsageLogFilters
	modelSource        string
	groupFilters       usagestats.UsageLogFilters
	endpointFilters    usagestats.UsageLogFilters
	statsResult        *usagestats.UsageStats
	trendResult        []usagestats.TrendDataPoint
	modelResult        []usagestats.ModelStat
	groupResult        []usagestats.GroupStat
	endpointResult     []usagestats.EndpointStat
}

func (s *userUsageRepoCapture) ListWithFilters(ctx context.Context, params pagination.PaginationParams, filters usagestats.UsageLogFilters) ([]service.UsageLog, *pagination.PaginationResult, error) {
	s.listParams = params
	s.listFilters = filters
	return []service.UsageLog{}, &pagination.PaginationResult{
		Total:    0,
		Page:     params.Page,
		PageSize: params.PageSize,
		Pages:    0,
	}, nil
}

func (s *userUsageRepoCapture) GetStatsWithFilters(_ context.Context, filters usagestats.UsageLogFilters) (*usagestats.UsageStats, error) {
	s.statsFilters = filters
	if s.statsResult != nil {
		cp := *s.statsResult
		return &cp, nil
	}
	return &usagestats.UsageStats{}, nil
}

func (s *userUsageRepoCapture) GetUsageTrendWithUsageFilters(_ context.Context, _, _ time.Time, _ string, filters usagestats.UsageLogFilters) ([]usagestats.TrendDataPoint, error) {
	s.trendFilters = filters
	return s.trendResult, nil
}

func (s *userUsageRepoCapture) GetModelStatsWithUsageFiltersBySource(_ context.Context, _, _ time.Time, filters usagestats.UsageLogFilters, source string) ([]usagestats.ModelStat, error) {
	s.modelFilters = filters
	s.modelSource = source
	return s.modelResult, nil
}

func (s *userUsageRepoCapture) GetGroupStatsWithUsageFilters(_ context.Context, _, _ time.Time, filters usagestats.UsageLogFilters) ([]usagestats.GroupStat, error) {
	s.groupFilters = filters
	return s.groupResult, nil
}

func (s *userUsageRepoCapture) GetEndpointStatsWithUsageFilters(_ context.Context, _, _ time.Time, filters usagestats.UsageLogFilters) ([]usagestats.EndpointStat, error) {
	s.endpointFilters = filters
	return s.endpointResult, nil
}

func newUserUsageRequestTypeTestRouter(repo *userUsageRepoCapture) *gin.Engine {
	gin.SetMode(gin.TestMode)
	usageSvc := service.NewUsageService(repo, nil, nil, nil)
	apiKeyRepo := &dailyUsageAPIKeyRepoStub{
		keys: map[int64]*service.APIKey{
			5: {ID: 5, UserID: 42},
		},
	}
	apiKeySvc := service.NewAPIKeyService(apiKeyRepo, nil, nil, nil, nil, nil, nil)
	handler := NewUsageHandler(usageSvc, apiKeySvc, nil, nil)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 42})
		c.Next()
	})
	router.GET("/usage", handler.List)
	router.GET("/usage/stats", handler.Stats)
	router.GET("/usage/dashboard/trend", handler.DashboardTrend)
	router.GET("/usage/dashboard/models", handler.DashboardModels)
	router.GET("/usage/dashboard/snapshot-v2", handler.DashboardSnapshotV2)
	return router
}

func TestUserUsageListRequestTypePriority(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?request_type=ws_v2&stream=bad", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(42), repo.listFilters.UserID)
	require.NotNil(t, repo.listFilters.RequestType)
	require.Equal(t, int16(service.RequestTypeWSV2), *repo.listFilters.RequestType)
	require.Nil(t, repo.listFilters.Stream)
}

func TestUserUsageListInvalidRequestType(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?request_type=invalid", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestUserUsageListNativeCompactionFilter(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?request_type=stream&native_compaction_v2=true", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, repo.listFilters.RequestType)
	require.Equal(t, int16(service.RequestTypeStream), *repo.listFilters.RequestType)
	require.NotNil(t, repo.listFilters.NativeCompactionV2)
	require.True(t, *repo.listFilters.NativeCompactionV2)
}

func TestUserUsageListInvalidNativeCompactionFilter(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?native_compaction_v2=unknown", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestUserUsageListInvalidStream(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?stream=invalid", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestUserUsageSnapshotV2_IsolationStripsInternalFieldsAndSharesFilters(t *testing.T) {
	accountCost := 9.99
	repo := &userUsageRepoCapture{
		statsResult: &usagestats.UsageStats{
			TotalRequests:            10,
			TotalInputTokens:         100,
			TotalOutputTokens:        200,
			TotalCacheCreationTokens: 15,
			TotalCacheReadTokens:     25,
			TotalCacheTokens:         40,
			TotalTokens:              340,
			TotalCost:                2.5,
			TotalActualCost:          1.8,
			TotalAccountCost:         &accountCost,
			Endpoints:                []usagestats.EndpointStat{{Endpoint: "/v1/messages", Requests: 10, TotalTokens: 340, Cost: 2.5, ActualCost: 1.8}},
			UpstreamEndpoints:        []usagestats.EndpointStat{{Endpoint: "/internal/upstream", Requests: 10}},
			EndpointPaths:            []usagestats.EndpointStat{{Endpoint: "/v1/messages -> /internal/upstream", Requests: 10}},
		},
		trendResult: []usagestats.TrendDataPoint{
			{Date: "2026-09-01", Requests: 10, InputTokens: 100, OutputTokens: 200, CacheCreationTokens: 15, CacheReadTokens: 25, TotalTokens: 340, Cost: 2.5, ActualCost: 1.8},
		},
		modelResult: []usagestats.ModelStat{
			{Model: "claude-sonnet-4", Requests: 10, InputTokens: 100, OutputTokens: 200, TotalTokens: 340, Cost: 2.5, ActualCost: 1.8, AccountCost: 9.99},
		},
		groupResult: []usagestats.GroupStat{
			{GroupID: 7, GroupName: "vip", Requests: 10, TotalTokens: 340, Cost: 2.5, ActualCost: 1.8, AccountCost: 9.99},
		},
		endpointResult: []usagestats.EndpointStat{
			{Endpoint: "/v1/messages", Requests: 10, TotalTokens: 340, Cost: 2.5, ActualCost: 1.8},
		},
	}
	router := newUserUsageRequestTypeTestRouter(repo)

	url := "/usage/dashboard/snapshot-v2?user_id=999&account_id=888&api_key_id=5&group_id=7&model=claude-sonnet-4&model_source=requested&request_type=ws_v2&billing_type=0&include_group_stats=true&include_endpoint_stats=true&start_date=2026-09-01&end_date=2026-09-02"
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// All sub-queries MUST share identical filters forcing subject.UserID=42 and zero AccountID.
	for name, f := range map[string]usagestats.UsageLogFilters{
		"stats":  repo.statsFilters,
		"trend":  repo.trendFilters,
		"models": repo.modelFilters,
		"groups": repo.groupFilters,
	} {
		require.Equal(t, int64(42), f.UserID, name)
		require.Equal(t, int64(0), f.AccountID, name)
		require.Equal(t, int64(5), f.APIKeyID, name)
		require.Equal(t, int64(7), f.GroupID, name)
		require.Equal(t, "claude-sonnet-4", f.Model, name)
		require.Equal(t, usagestats.ModelSourceRequested, f.ModelFilterSource, name)
		require.NotNil(t, f.RequestType, name)
		require.Equal(t, int16(service.RequestTypeWSV2), *f.RequestType, name)
	}
	require.Equal(t, usagestats.ModelSourceRequested, repo.modelSource)

	rawBody := rec.Body.String()
	// Strip account_cost, total_account_cost, upstream_endpoints, endpoint_paths.
	for _, forbidden := range []string{
		`"account_cost"`, `"total_account_cost"`, `"upstream_endpoints"`, `"endpoint_paths"`, `/internal/upstream`,
	} {
		require.NotContains(t, rawBody, forbidden, "snapshot-v2 leaked %s", forbidden)
	}

	var resp struct {
		Code int `json:"code"`
		Data struct {
			Stats struct {
				TotalActualCost          float64 `json:"total_actual_cost"`
				TotalCacheCreationTokens int64   `json:"total_cache_creation_tokens"`
				TotalCacheReadTokens     int64   `json:"total_cache_read_tokens"`
			} `json:"stats"`
			Trend     []map[string]any `json:"trend"`
			Models    []map[string]any `json:"models"`
			Groups    []map[string]any `json:"groups"`
			Endpoints []map[string]any `json:"endpoints"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.InDelta(t, 1.8, resp.Data.Stats.TotalActualCost, 1e-9)
	require.Equal(t, int64(15), resp.Data.Stats.TotalCacheCreationTokens)
	require.Equal(t, int64(25), resp.Data.Stats.TotalCacheReadTokens)
	require.Len(t, resp.Data.Trend, 1)
	require.NotContains(t, resp.Data.Trend[0], "cost")
	require.InDelta(t, 1.8, resp.Data.Trend[0]["actual_cost"], 1e-9)
	require.Len(t, resp.Data.Models, 1)
	require.NotContains(t, resp.Data.Models[0], "cost")
	require.NotContains(t, resp.Data.Models[0], "account_cost")
	require.Len(t, resp.Data.Groups, 1)
	require.NotContains(t, resp.Data.Groups[0], "cost")
	require.NotContains(t, resp.Data.Groups[0], "account_cost")
	require.Len(t, resp.Data.Endpoints, 1)
	require.NotContains(t, resp.Data.Endpoints[0], "cost")

	// When include_stats=false & include_endpoint_stats=true, endpoint stats query is invoked directly with forced UserID=42.
	epRec := httptest.NewRecorder()
	router.ServeHTTP(epRec, httptest.NewRequest(
		http.MethodGet,
		"/usage/dashboard/snapshot-v2?user_id=999&account_id=888&api_key_id=5&group_id=7&model=claude-sonnet-4&request_type=ws_v2&include_stats=false&include_trend=false&include_model_stats=false&include_endpoint_stats=true",
		nil,
	))
	require.Equal(t, http.StatusOK, epRec.Code, epRec.Body.String())
	require.Equal(t, int64(42), repo.endpointFilters.UserID)
	require.Equal(t, int64(0), repo.endpointFilters.AccountID)
	require.Equal(t, int64(5), repo.endpointFilters.APIKeyID)
	require.Equal(t, int64(7), repo.endpointFilters.GroupID)
}

func TestUserUsageSnapshotV2_RejectsInvalidModelSourceAndRequestType(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	for _, url := range []string{
		"/usage/dashboard/snapshot-v2?model_source=mapped",
		"/usage/dashboard/snapshot-v2?model_source=upstream",
		"/usage/dashboard/snapshot-v2?request_type=not_a_type",
		"/usage/dashboard/snapshot-v2?include_trend=maybe",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		require.Equal(t, http.StatusBadRequest, rec.Code, url)
	}
}

func TestUserUsageStats_DefaultRangeIsToday(t *testing.T) {
	// P2-2: /usage/stats with no dates and no period must default to today (not 7 days).
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage/stats?timezone=UTC", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, repo.statsFilters.StartTime)
	require.NotNil(t, repo.statsFilters.EndTime)

	nowUTC := time.Now().UTC()
	todayStart := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	require.Equal(t, todayStart, repo.statsFilters.StartTime.UTC())
	require.True(t, repo.statsFilters.EndTime.UTC().Sub(todayStart) < 24*time.Hour)
}

func TestUserUsageSnapshotV2_InclusiveEndDateTodayAndDST(t *testing.T) {
	// P2-3: period=today must return today's end_date (not yesterday), and DST transition
	// days (23-hour spring-forward in America/New_York) must return the exact calendar date.
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	t.Run("period=today returns today as end_date", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage/dashboard/snapshot-v2?period=today&timezone=UTC", nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var resp struct {
			Data struct {
				StartDate string `json:"start_date"`
				EndDate   string `json:"end_date"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		today := time.Now().UTC().Format("2006-01-02")
		require.Equal(t, today, resp.Data.StartDate)
		require.Equal(t, today, resp.Data.EndDate)
	})

	t.Run("DST spring-forward day keeps exact inclusive end_date across trend/models/snapshot-v2", func(t *testing.T) {
		for _, path := range []string{
			"/usage/dashboard/snapshot-v2?start_date=2026-03-08&end_date=2026-03-08&timezone=America/New_York",
			"/usage/dashboard/trend?start_date=2026-03-08&end_date=2026-03-08&timezone=America/New_York",
			"/usage/dashboard/models?start_date=2026-03-08&end_date=2026-03-08&timezone=America/New_York",
		} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, http.StatusOK, rec.Code, path)

			var resp struct {
				Data struct {
					StartDate string `json:"start_date"`
					EndDate   string `json:"end_date"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			require.Equal(t, "2026-03-08", resp.Data.StartDate, path)
			require.Equal(t, "2026-03-08", resp.Data.EndDate, path)
		}
	})

	t.Run("default dashboard range spans 7 calendar days including today", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage/dashboard/snapshot-v2?timezone=UTC", nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var resp struct {
			Data struct {
				StartDate string `json:"start_date"`
				EndDate   string `json:"end_date"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		nowUTC := time.Now().UTC()
		require.Equal(t, nowUTC.AddDate(0, 0, -6).Format("2006-01-02"), resp.Data.StartDate)
		require.Equal(t, nowUTC.Format("2006-01-02"), resp.Data.EndDate)
	})
}
