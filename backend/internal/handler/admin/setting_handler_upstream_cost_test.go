package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newUpstreamCostSettingHandler(repo *settingHandlerRepoStub) *SettingHandler {
	svc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
	return NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)
}

func putUpstreamCostSettings(t *testing.T, handler *SettingHandler, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewReader(raw))
	c.Request.Header.Set("Content-Type", "application/json")
	handler.UpdateSettings(c)
	return rec
}

func TestSettingHandler_UpdateSettings_PersistsUpstreamCostSchedulingFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &settingHandlerRepoStub{values: map[string]string{service.SettingKeyPromoCodeEnabled: "true"}}
	handler := newUpstreamCostSettingHandler(repo)

	rec := putUpstreamCostSettings(t, handler, map[string]any{
		"openai_low_upstream_rate_priority_enabled":      true,
		"openai_oauth_scheduling_rate_multiplier":        0.05,
		"openai_advanced_scheduler_weight_upstream_cost": "0.2",
	})
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "true", repo.values["openai_low_upstream_rate_priority_enabled"])
	require.Equal(t, "0.05", repo.values["openai_oauth_scheduling_rate_multiplier"])
	require.Equal(t, "0.2", repo.values["openai_advanced_scheduler_weight_upstream_cost"])

	var resp response.Response
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	data, ok := resp.Data.(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, data["openai_low_upstream_rate_priority_enabled"])
	require.Equal(t, 0.05, data["openai_oauth_scheduling_rate_multiplier"])
	require.Equal(t, "0.2", data["openai_advanced_scheduler_weight_upstream_cost"])
	require.Equal(t, "0.2", data["openai_advanced_scheduler_effective_weight_upstream_cost"])
}

func TestSettingHandler_UpdateSettings_ExplicitZeroOAuthAndPartialSaveKeepsOmittedFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &settingHandlerRepoStub{values: map[string]string{
		service.SettingKeyPromoCodeEnabled:          "true",
		"openai_oauth_scheduling_rate_multiplier":   "0.5",
		"openai_low_upstream_rate_priority_enabled": "true",
	}}
	handler := newUpstreamCostSettingHandler(repo)

	rec := putUpstreamCostSettings(t, handler, map[string]any{"openai_oauth_scheduling_rate_multiplier": 0})
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "0", repo.values["openai_oauth_scheduling_rate_multiplier"])
	require.Equal(t, "true", repo.values["openai_low_upstream_rate_priority_enabled"])
}

func TestSettingHandler_UpdateSettings_RejectsNegativeOAuthRateMultiplier(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &settingHandlerRepoStub{values: map[string]string{
		service.SettingKeyPromoCodeEnabled:        "true",
		"openai_oauth_scheduling_rate_multiplier": "0.5",
	}}
	handler := newUpstreamCostSettingHandler(repo)

	rec := putUpstreamCostSettings(t, handler, map[string]any{"openai_oauth_scheduling_rate_multiplier": -1})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Nil(t, repo.lastUpdates)
	require.Equal(t, "0.5", repo.values["openai_oauth_scheduling_rate_multiplier"])
}

func TestSettingHandler_GetSettings_ExposesUpstreamCostDefaults(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &settingHandlerRepoStub{values: map[string]string{}}
	handler := newUpstreamCostSettingHandler(repo)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
	handler.GetSettings(c)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp response.Response
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	data, ok := resp.Data.(map[string]any)
	require.True(t, ok)
	require.Equal(t, 1.0, data["openai_oauth_scheduling_rate_multiplier"])
	require.Equal(t, false, data["openai_low_upstream_rate_priority_enabled"])
	require.Equal(t, "", data["openai_advanced_scheduler_weight_upstream_cost"])
	require.Equal(t, "0", data["openai_advanced_scheduler_effective_weight_upstream_cost"])
}
