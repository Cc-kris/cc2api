package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type liteListSchedulerRepo struct {
	service.AccountRepository
	pool       []service.Account
	groupCalls []int64
	ungrouped  int
}

func (r *liteListSchedulerRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, groupID int64, platform string) ([]service.Account, error) {
	if platform != service.PlatformOpenAI {
		return nil, nil
	}
	r.groupCalls = append(r.groupCalls, groupID)
	return r.pool, nil
}

func (r *liteListSchedulerRepo) ListSchedulableUngroupedByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	if platform != service.PlatformOpenAI {
		return nil, nil
	}
	r.ungrouped++
	return r.pool, nil
}

func TestAccountsListLiteHTTP_SchedulerGating(t *testing.T) {
	for _, tc := range []struct {
		name, platform, query string
		groupIDs              []int64
		wantScores            bool
		wantGroups            []int64
		wantUngrouped         int
	}{
		{name: "default hidden", platform: service.PlatformOpenAI, groupIDs: []int64{7}},
		{name: "explicit false", platform: service.PlatformOpenAI, query: "&include_scheduler_score=false", groupIDs: []int64{7}},
		{name: "no openai on page", platform: service.PlatformAnthropic, query: "&include_scheduler_score=true", groupIDs: []int64{7}},
		{name: "visible grouped openai", platform: service.PlatformOpenAI, query: "&include_scheduler_score=true", groupIDs: []int64{7, 8}, wantScores: true, wantGroups: []int64{7, 8}},
		{name: "visible ungrouped openai", platform: service.PlatformOpenAI, query: "&include_scheduler_score=1", wantScores: true, wantUngrouped: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := syntheticLiteAccount(9, "synthetic-score", "synthetic-only")
			row.Platform = tc.platform
			row.GroupIDs = tc.groupIDs
			repo := &liteListSchedulerRepo{pool: []service.Account{row}}
			svc := &listLiteRouteAdminService{stubAdminService: &stubAdminService{}, rows: []service.Account{row}}
			handler := &AccountHandler{
				adminService:     svc,
				rateLimitService: service.NewRateLimitService(repo, nil, &config.Config{}, nil, nil),
			}
			gin.SetMode(gin.TestMode)
			router := gin.New()
			router.GET("/api/v1/admin/accounts", handler.List)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts?lite=1"+tc.query, nil))
			require.Equal(t, http.StatusOK, rec.Code)
			require.ElementsMatch(t, tc.wantGroups, repo.groupCalls)
			require.Equal(t, tc.wantUngrouped, repo.ungrouped)
			var envelope struct {
				Code int `json:"code"`
				Data struct {
					Items []map[string]any `json:"items"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
			require.Zero(t, envelope.Code)
			require.Len(t, envelope.Data.Items, 1)
			_, hasScores := envelope.Data.Items[0]["scheduler_scores"]
			require.Equal(t, tc.wantScores, hasScores)
		})
	}
}

// listLiteRouteAdminService serves a fixed page of accounts to the list handler.
type listLiteRouteAdminService struct {
	*stubAdminService
	rows []service.Account
}

func (s *listLiteRouteAdminService) ListAccounts(_ context.Context, _, _ int, _, _, _, _ string, _ int64, _, _, _ string, _ bool) ([]service.Account, int64, error) {
	return s.rows, int64(len(s.rows)), nil
}

func setupLiteListRouter(rows []service.Account) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	svc := &listLiteRouteAdminService{stubAdminService: &stubAdminService{}, rows: rows}
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router.GET("/api/v1/admin/accounts", handler.List)
	return router
}

func doLiteList(t *testing.T, router *gin.Engine, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts?lite=1&page=1&page_size=20", nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestAccountsListLiteHTTP_OllamaMetadataETag(t *testing.T) {
	row := service.Account{ID: 81, Name: "synthetic official", Platform: service.PlatformKimi,
		Type: service.AccountTypeAPIKey, OllamaCloudUsageEligible: true}
	first := doLiteList(t, setupLiteListRouter([]service.Account{row}), "")
	require.Equal(t, http.StatusOK, first.Code)
	require.Contains(t, first.Body.String(), `"ollama_cloud_usage_eligible":true`)
	require.Contains(t, first.Body.String(), `"ollama_cloud_session_configured":false`)
	require.NotContains(t, first.Body.String(), `"credentials"`)
	etag := first.Header().Get("ETag")

	row.OllamaCloudSessionConfigured = true
	configured := doLiteList(t, setupLiteListRouter([]service.Account{row}), etag)
	require.Equal(t, http.StatusOK, configured.Code)
	require.Contains(t, configured.Body.String(), `"ollama_cloud_session_configured":true`)
	require.NotEqual(t, etag, configured.Header().Get("ETag"))

	row.OllamaCloudUsageEligible = false
	ineligible := doLiteList(t, setupLiteListRouter([]service.Account{row}), configured.Header().Get("ETag"))
	require.Equal(t, http.StatusOK, ineligible.Code)
	require.NotEqual(t, configured.Header().Get("ETag"), ineligible.Header().Get("ETag"))
}

func TestAccountsListLiteHTTP_OpenCodeGoMetadataETag(t *testing.T) {
	goEligible := true
	zenIneligible := false

	zenRow := service.Account{
		ID:                      82,
		Name:                    "synthetic opencode zen",
		Platform:                service.PlatformOpenCodeGo,
		Type:                    service.AccountTypeAPIKey,
		OpenCodeGoUsageEligible: &zenIneligible,
	}
	zenRes := doLiteList(t, setupLiteListRouter([]service.Account{zenRow}), "")
	require.Equal(t, http.StatusOK, zenRes.Code)
	require.NotContains(t, zenRes.Body.String(), `"opencode_go_usage"`)
	require.NotContains(t, zenRes.Body.String(), `"credentials"`)
	zenETag := zenRes.Header().Get("ETag")

	zenRow.OpenCodeGoUsageEligible = &goEligible
	goRes := doLiteList(t, setupLiteListRouter([]service.Account{zenRow}), zenETag)
	require.Equal(t, http.StatusOK, goRes.Code)
	require.Contains(t, goRes.Body.String(), `"opencode_go_usage"`)
	require.Contains(t, goRes.Body.String(), `"eligible":true`)
	require.NotEqual(t, zenETag, goRes.Header().Get("ETag"))
}

// HTTP-level check of the lite list: the body omits credentials and group graphs, the ETag
// answers If-None-Match with 304, and a change in returned content changes the ETag.
func TestAccountsListLiteHTTP_ETagAndBody(t *testing.T) {
	router := setupLiteListRouter([]service.Account{syntheticLiteAccount(9, "synthetic", "secret-a")})

	first := doLiteList(t, router, "")
	require.Equal(t, http.StatusOK, first.Code)
	etag := first.Header().Get("ETag")
	require.NotEmpty(t, etag)
	require.NotContains(t, first.Body.String(), "secret-a")
	require.NotContains(t, first.Body.String(), `"credentials"`)
	require.NotContains(t, first.Body.String(), `"groups"`)
	require.NotContains(t, first.Body.String(), `"account_groups"`)

	var envelope struct {
		Code int `json:"code"`
		Data struct {
			Items    []map[string]any `json:"items"`
			Total    int64            `json:"total"`
			Page     int              `json:"page"`
			PageSize int              `json:"page_size"`
			Pages    int              `json:"pages"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &envelope))
	require.Zero(t, envelope.Code)
	require.EqualValues(t, 1, envelope.Data.Total)
	require.Equal(t, 1, envelope.Data.Page)
	require.Equal(t, 20, envelope.Data.PageSize)
	require.Equal(t, 1, envelope.Data.Pages)
	require.Len(t, envelope.Data.Items, 1)
	require.Equal(t, []any{float64(1), float64(2)}, envelope.Data.Items[0]["group_ids"])

	for _, conditional := range []string{etag, "W/" + etag, `"different", ` + etag, "*"} {
		notModified := doLiteList(t, router, conditional)
		require.Equal(t, http.StatusNotModified, notModified.Code)
		require.Equal(t, etag, notModified.Header().Get("ETag"))
		require.Empty(t, notModified.Body.Bytes())
	}

	rotated := setupLiteListRouter([]service.Account{syntheticLiteAccount(9, "synthetic", "secret-b")})
	require.Equal(t, http.StatusNotModified, doLiteList(t, rotated, etag).Code)

	renamed := setupLiteListRouter([]service.Account{syntheticLiteAccount(9, "renamed", "secret-a")})
	changed := doLiteList(t, renamed, etag)
	require.Equal(t, http.StatusOK, changed.Code)
	require.NotEqual(t, etag, changed.Header().Get("ETag"))
}
