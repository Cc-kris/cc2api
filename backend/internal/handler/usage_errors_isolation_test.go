package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type usageErrorsOpsRepoStub struct {
	service.OpsRepository
	capturedFilter  *service.OpsErrorLogFilter
	listResult      *service.OpsErrorLogList
	listErr         error
	detailByID      map[int64]*service.OpsErrorLogDetail
	countTokenIDs   map[int64]bool
	detailErr       error
	lastDetailReqID int64
	lastDetailUID   int64
}

func (r *usageErrorsOpsRepoStub) ListErrorLogs(_ context.Context, filter *service.OpsErrorLogFilter) (*service.OpsErrorLogList, error) {
	if filter != nil {
		cp := *filter
		r.capturedFilter = &cp
	}
	if r.listErr != nil {
		return nil, r.listErr
	}
	if r.listResult != nil {
		return r.listResult, nil
	}
	return &service.OpsErrorLogList{Errors: []*service.OpsErrorLog{}, Total: 0, Page: filter.Page, PageSize: filter.PageSize}, nil
}

func (r *usageErrorsOpsRepoStub) GetErrorLogByID(_ context.Context, _ int64) (*service.OpsErrorLogDetail, error) {
	return nil, errors.New("admin GetErrorLogByID must not be called for user error detail")
}

func (r *usageErrorsOpsRepoStub) GetUserErrorLogByID(_ context.Context, userID, id int64) (*service.OpsErrorLogDetail, error) {
	r.lastDetailUID = userID
	r.lastDetailReqID = id
	if r.detailErr != nil {
		return nil, r.detailErr
	}
	if r.countTokenIDs[id] {
		return nil, sql.ErrNoRows
	}
	if r.detailByID != nil {
		if d, ok := r.detailByID[id]; ok {
			if d.UserID == nil || *d.UserID != userID || d.ClientStatusCode < 400 {
				return nil, sql.ErrNoRows
			}
			return d, nil
		}
	}
	return nil, sql.ErrNoRows
}

type usageErrorsSettingRepoStub struct {
	values map[string]string
	err    error
}

func (s *usageErrorsSettingRepoStub) Get(_ context.Context, key string) (*service.Setting, error) {
	if s.err != nil {
		return nil, s.err
	}
	v, ok := s.values[key]
	if !ok {
		return nil, service.ErrSettingNotFound
	}
	return &service.Setting{Key: key, Value: v}, nil
}

func (s *usageErrorsSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	v, ok := s.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (s *usageErrorsSettingRepoStub) Set(_ context.Context, key, value string) error {
	if s.values == nil {
		s.values = map[string]string{}
	}
	s.values[key] = value
	return nil
}

func (s *usageErrorsSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	if s.err != nil {
		return nil, s.err
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := s.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (s *usageErrorsSettingRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	for k, v := range settings {
		if err := s.Set(context.Background(), k, v); err != nil {
			return err
		}
	}
	return nil
}

func (s *usageErrorsSettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	return s.values, s.err
}

func (s *usageErrorsSettingRepoStub) Delete(_ context.Context, key string) error {
	delete(s.values, key)
	return nil
}

func newUsageErrorsTestRouter(userID int64, opsRepo *usageErrorsOpsRepoStub, settingRepo *usageErrorsSettingRepoStub, nilSettings bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	opsSvc := service.NewOpsService(opsRepo, settingRepo, &config.Config{}, nil, nil, nil, nil, nil, nil, nil, nil)
	var settingSvc *service.SettingService
	if !nilSettings {
		settingSvc = service.NewSettingService(settingRepo, &config.Config{})
	}
	h := NewUsageHandler(nil, nil, opsSvc, settingSvc)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID})
		c.Next()
	})
	router.GET("/api/v1/usage/errors", h.ListErrors)
	router.GET("/api/v1/usage/errors/:id", h.GetErrorDetail)
	return router
}

func TestUsageErrors_VisibilitySwitchFailClosed403(t *testing.T) {
	t.Run("default false returns 403", func(t *testing.T) {
		opsRepo := &usageErrorsOpsRepoStub{}
		settingRepo := &usageErrorsSettingRepoStub{values: map[string]string{}}
		router := newUsageErrorsTestRouter(100, opsRepo, settingRepo, false)

		for _, path := range []string{"/api/v1/usage/errors", "/api/v1/usage/errors/1"} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, http.StatusForbidden, rec.Code, path)
		}
	})

	t.Run("repo error fails closed 403", func(t *testing.T) {
		opsRepo := &usageErrorsOpsRepoStub{}
		settingRepo := &usageErrorsSettingRepoStub{err: errors.New("db down")}
		router := newUsageErrorsTestRouter(100, opsRepo, settingRepo, false)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors", nil))
		require.Equal(t, http.StatusForbidden, rec.Code)
	})

	t.Run("nil settingService fails closed 403", func(t *testing.T) {
		opsRepo := &usageErrorsOpsRepoStub{}
		settingRepo := &usageErrorsSettingRepoStub{values: map[string]string{service.SettingKeyAllowUserViewErrorRequests: "true"}}
		router := newUsageErrorsTestRouter(100, opsRepo, settingRepo, true)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors", nil))
		require.Equal(t, http.StatusForbidden, rec.Code)
	})
}

func TestUsageErrors_CrossUserIsolationAndSanitizedDTO(t *testing.T) {
	now := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	ownUserID := int64(100)
	otherUserID := int64(200)
	keyID := int64(55)
	accountID := int64(999)
	groupID := int64(7)
	duration := int64(245)
	longSecretMsg := `rate limited Bearer sk-secret-token-1234567890 {"api_key":"json-secret-99","account_id":999} channel_id=77 ` + strings.Repeat("x", 400)

	opsRepo := &usageErrorsOpsRepoStub{
		listResult: &service.OpsErrorLogList{
			Errors: []*service.OpsErrorLog{
				{
					ID:               11,
					CreatedAt:        now,
					Phase:            "request",
					Type:             "rate_limit_error",
					ErrorCategory:    "account_pool", // admin category MUST be ignored by user DTO mapper
					StatusCode:       503,
					ClientStatusCode: 429,
					Model:            "claude-sonnet-4",
					UserID:           &ownUserID,
					APIKeyID:         &keyID,
					APIKeyName:       "prod-key",
					AccountID:        &accountID,
					AccountName:      "internal-pool-acct-1",
					GroupID:          &groupID,
					GroupName:        "vip",
					DurationMs:       &duration,
					Message:          longSecretMsg,
				},
				{
					ID:               15,
					CreatedAt:        now,
					Phase:            "upstream",
					Type:             "upstream_error",
					ErrorCategory:    "upstream_error",
					StatusCode:       502,
					ClientStatusCode: 502,
					Model:            "claude-sonnet-4",
					UserID:           &ownUserID,
					Message:          "raw internal diagnostic: account=999 host=10.0.0.5",
				},
			},
			Total:    2,
			Page:     1,
			PageSize: 20,
		},
		detailByID: map[int64]*service.OpsErrorLogDetail{
			11: {
				OpsErrorLog: service.OpsErrorLog{
					ID:               11,
					CreatedAt:        now,
					Phase:            "request",
					Type:             "rate_limit_error",
					ErrorCategory:    "account_pool",
					StatusCode:       503,
					ClientStatusCode: 429,
					Model:            "claude-sonnet-4",
					UserID:           &ownUserID,
					APIKeyID:         &keyID,
					APIKeyName:       "prod-key",
					AccountID:        &accountID,
					AccountName:      "internal-pool-acct-1",
					GroupName:        "vip",
					DurationMs:       &duration,
					Message:          longSecretMsg,
				},
				ErrorBody:            `{"raw":"secret-body"}`,
				UpstreamStatusCode:   func() *int { v := 503; return &v }(),
				UpstreamErrorMessage: "internal upstream secret",
				UpstreamErrorDetail:  `{"authorization":"Bearer secret"}`,
			},
			12: {
				OpsErrorLog: service.OpsErrorLog{
					ID:               12,
					CreatedAt:        now,
					StatusCode:       500,
					ClientStatusCode: 500,
					UserID:           &otherUserID,
					Message:          "other user's error",
				},
			},
			13: {
				OpsErrorLog: service.OpsErrorLog{
					ID:               13,
					CreatedAt:        now,
					StatusCode:       502, // upstream status only; client_status_code == 0 -> must return 404
					ClientStatusCode: 0,
					UserID:           &ownUserID,
					Message:          "recovered upstream error",
				},
			},
			14: {
				OpsErrorLog: service.OpsErrorLog{
					ID:               14,
					CreatedAt:        now,
					StatusCode:       400,
					ClientStatusCode: 400,
					UserID:           &ownUserID,
					Message:          "count_tokens probe error",
				},
			},
		},
		countTokenIDs: map[int64]bool{14: true},
	}
	settingRepo := &usageErrorsSettingRepoStub{
		values: map[string]string{
			service.SettingKeyAllowUserViewErrorRequests: "true",
			service.SettingKeyOpsMonitoringEnabled:       "false", // user errors work even when ops dashboard monitoring is off
		},
	}
	router := newUsageErrorsTestRouter(ownUserID, opsRepo, settingRepo, false)

	// AC02: Attempt cross-user / internal parameter injection on list endpoint.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(
		http.MethodGet,
		"/api/v1/usage/errors?user_id=200&account_id=999&group_id=7&query=secret&page_size=500&category=rate_limit",
		nil,
	))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// Filter MUST force subject.UserID, clamp page_size to 100, and ignore user_id/account_id/group_id/query.
	require.NotNil(t, opsRepo.capturedFilter)
	require.NotNil(t, opsRepo.capturedFilter.UserID)
	require.Equal(t, ownUserID, *opsRepo.capturedFilter.UserID)
	require.True(t, opsRepo.capturedFilter.UserScoped)
	require.Nil(t, opsRepo.capturedFilter.AccountID)
	require.Nil(t, opsRepo.capturedFilter.GroupID)
	require.Empty(t, opsRepo.capturedFilter.Query)
	require.Equal(t, 100, opsRepo.capturedFilter.PageSize)

	rawBody := rec.Body.String()
	// Verify NO forbidden internal/upstream fields or admin categories leaked.
	for _, forbidden := range []string{
		`"account_id"`, `"account_name"`, `"upstream_status_code"`, `"upstream_error_message"`,
		`"error_body"`, `"upstream_headers"`, `sk-secret-token-1234567890`, `json-secret-99`,
		`internal-pool-acct-1`, `account_pool`, `10.0.0.5`, `channel_id=77`,
	} {
		require.NotContains(t, rawBody, forbidden, "list response leaked %s", forbidden)
	}

	var listResp struct {
		Code int `json:"code"`
		Data struct {
			Items []struct {
				ID            int64  `json:"id"`
				Model         string `json:"model"`
				APIKeyName    string `json:"api_key_name"`
				GroupName     string `json:"group_name"`
				StatusCode    int    `json:"status_code"`
				ErrorCategory string `json:"error_category"`
				DurationMs    *int   `json:"duration_ms"`
				Message       string `json:"message"`
			} `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listResp))
	require.Len(t, listResp.Data.Items, 2)
	item := listResp.Data.Items[0]
	require.Equal(t, int64(11), item.ID)
	require.Equal(t, "claude-sonnet-4", item.Model)
	require.Equal(t, "prod-key", item.APIKeyName)
	require.Equal(t, "vip", item.GroupName)
	require.Equal(t, 429, item.StatusCode)
	require.Equal(t, "rate_limit", item.ErrorCategory)
	require.NotNil(t, item.DurationMs)
	require.Equal(t, 245, *item.DurationMs)
	require.LessOrEqual(t, utf8.RuneCountInString(item.Message), 300)
	require.Contains(t, item.Message, "[REDACTED]")
	// Upstream error must return safe generic user-facing message, not raw diagnostic text.
	require.Equal(t, "upstream", listResp.Data.Items[1].ErrorCategory)
	require.Equal(t, "Upstream service error, please try again later", listResp.Data.Items[1].Message)

	// AC02: Own detail returns sanitized DTO via GetUserErrorLogByID with no body/headers/account fields.
	detailOwn := httptest.NewRecorder()
	router.ServeHTTP(detailOwn, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors/11", nil))
	require.Equal(t, http.StatusOK, detailOwn.Code, detailOwn.Body.String())
	require.Equal(t, ownUserID, opsRepo.lastDetailUID)
	require.Equal(t, int64(11), opsRepo.lastDetailReqID)
	for _, forbidden := range []string{`"account_id"`, `"error_body"`, `"upstream_error_detail"`, `"upstream_status_code"`, `secret-body`, `internal upstream secret`, `sk-secret-token-1234567890`, `account_pool`} {
		require.NotContains(t, detailOwn.Body.String(), forbidden)
	}

	// P1-1: Other user's detail (12), client_status_code=0 (13), and count_tokens (14) all return 404.
	for _, hiddenID := range []string{"12", "13", "14"} {
		recHidden := httptest.NewRecorder()
		router.ServeHTTP(recHidden, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors/"+hiddenID, nil))
		require.Equal(t, http.StatusNotFound, recHidden.Code, "id=%s must return 404", hiddenID)
	}

	// P1-2: Admin/unknown category filter is rejected with 400; "other" maps to UserCategoryOther.
	badCat := httptest.NewRecorder()
	router.ServeHTTP(badCat, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors?category=account_pool", nil))
	require.Equal(t, http.StatusBadRequest, badCat.Code)

	otherCat := httptest.NewRecorder()
	router.ServeHTTP(otherCat, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors?category=other", nil))
	require.Equal(t, http.StatusOK, otherCat.Code)
	require.True(t, opsRepo.capturedFilter.UserCategoryOther)
}

func TestUsageErrors_DateRangeValidation400(t *testing.T) {
	opsRepo := &usageErrorsOpsRepoStub{}
	settingRepo := &usageErrorsSettingRepoStub{
		values: map[string]string{service.SettingKeyAllowUserViewErrorRequests: "true"},
	}
	router := newUsageErrorsTestRouter(100, opsRepo, settingRepo, false)

	// AC04: > 30 days returns 400.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors?start_date=2026-08-01&end_date=2026-09-05", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Inverted date range returns 400.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors?start_date=2026-09-10&end_date=2026-09-01", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Exactly 30 days is allowed.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors?start_date=2026-09-01&end_date=2026-09-30", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	// P2-1: Single-sided start_date older than 30 days (with omitted end_date) must return 400.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors?start_date=2020-01-01", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// P2-1: Omitted start_date and end_date must still fill bounded <=30d range.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, opsRepo.capturedFilter.StartTime)
	require.NotNil(t, opsRepo.capturedFilter.EndTime)
	require.False(t, opsRepo.capturedFilter.EndTime.After(opsRepo.capturedFilter.StartTime.AddDate(0, 0, maxUserErrorRequestRangeDays)))

	// P2-1: Single-sided end_date fills bounded start_date within 30 days.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage/errors?end_date=2026-09-15&timezone=UTC", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, opsRepo.capturedFilter.StartTime)
	require.NotNil(t, opsRepo.capturedFilter.EndTime)
	require.Equal(t, "2026-09-16", opsRepo.capturedFilter.EndTime.UTC().Format("2006-01-02"))
	require.Equal(t, "2026-08-17", opsRepo.capturedFilter.StartTime.UTC().Format("2006-01-02"))
}
