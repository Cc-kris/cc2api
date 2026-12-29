//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsHandler_AdvancedSettingsQuotaAutoPauseRoundTripAndValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newTestSettingRepo()
	cfg := &config.Config{}
	cfg.Ops.Enabled = true
	opsSvc := service.NewOpsService(nil, repo, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	settingSvc := service.NewSettingService(repo, cfg)
	opsSvc.SetOpenAIQuotaAutoPauseSettingsSink(settingSvc.SetOpenAIQuotaAutoPauseSettings)
	handler := NewOpsHandler(opsSvc)

	// GET defaults to 0 / 0.
	getRec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(getRec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/advanced-settings", nil)
	handler.GetAdvancedSettings(c)
	require.Equal(t, http.StatusOK, getRec.Code, getRec.Body.String())

	var getBody struct {
		Data service.OpsAdvancedSettings `json:"data"`
	}
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &getBody))
	require.Equal(t, 0.0, getBody.Data.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.0, getBody.Data.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	// PUT valid thresholds updates storage and propagates via sink.
	payload := getBody.Data
	payload.OpenAIAccountQuotaAutoPause = service.OpsOpenAIAccountQuotaAutoPauseSettings{
		DefaultThreshold5h: 0.95,
		DefaultThreshold7d: 0.88,
	}
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	putRec := httptest.NewRecorder()
	putCtx, _ := gin.CreateTestContext(putRec)
	putCtx.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/ops/advanced-settings", bytes.NewReader(raw))
	putCtx.Request.Header.Set("Content-Type", "application/json")
	handler.UpdateAdvancedSettings(putCtx)
	require.Equal(t, http.StatusOK, putRec.Code, putRec.Body.String())

	var putBody struct {
		Data service.OpsAdvancedSettings `json:"data"`
	}
	require.NoError(t, json.Unmarshal(putRec.Body.Bytes(), &putBody))
	require.Equal(t, 0.95, putBody.Data.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.88, putBody.Data.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)
	require.Equal(t, putBody.Data.OpenAIAccountQuotaAutoPause, settingSvc.GetOpenAIQuotaAutoPauseSettings(putCtx.Request.Context()))

	// PUT out-of-range thresholds is rejected with 400 and preserves previous value.
	for _, bad := range []service.OpsOpenAIAccountQuotaAutoPauseSettings{
		{DefaultThreshold5h: -0.1, DefaultThreshold7d: 0.5},
		{DefaultThreshold5h: 1.01, DefaultThreshold7d: 0.5},
		{DefaultThreshold5h: 0.5, DefaultThreshold7d: -1},
		{DefaultThreshold5h: 0.5, DefaultThreshold7d: 101},
	} {
		invalidPayload := payload
		invalidPayload.OpenAIAccountQuotaAutoPause = bad
		badRaw, err := json.Marshal(invalidPayload)
		require.NoError(t, err)
		badRec := httptest.NewRecorder()
		badCtx, _ := gin.CreateTestContext(badRec)
		badCtx.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/ops/advanced-settings", bytes.NewReader(badRaw))
		badCtx.Request.Header.Set("Content-Type", "application/json")
		handler.UpdateAdvancedSettings(badCtx)
		require.Equal(t, http.StatusBadRequest, badRec.Code, badRec.Body.String())
	}
	require.Equal(t, 0.95, settingSvc.GetOpenAIQuotaAutoPauseSettings(putCtx.Request.Context()).DefaultThreshold5h)
}

type opsAdvancedSettingsTestRepo struct {
	*testSettingRepo
	getErr   error
	setCalls int
}

func (r *opsAdvancedSettingsTestRepo) GetValue(ctx context.Context, key string) (string, error) {
	if r.getErr != nil {
		return "", r.getErr
	}
	return r.testSettingRepo.GetValue(ctx, key)
}

func (r *opsAdvancedSettingsTestRepo) Set(ctx context.Context, key, value string) error {
	r.setCalls++
	return r.testSettingRepo.Set(ctx, key, value)
}

func TestOpsHandler_AdvancedSettingsQuotaAutoPause_T03_T04_T05_PresenceSemanticsAndReadFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &opsAdvancedSettingsTestRepo{testSettingRepo: newTestSettingRepo()}
	cfg := &config.Config{}
	cfg.Ops.Enabled = true
	opsSvc := service.NewOpsService(nil, repo, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	settingSvc := service.NewSettingService(repo, cfg)
	opsSvc.SetOpenAIQuotaAutoPauseSettingsSink(settingSvc.SetOpenAIQuotaAutoPauseSettings)
	handler := NewOpsHandler(opsSvc)

	putRaw := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/ops/advanced-settings", bytes.NewBufferString(body))
		c.Request.Header.Set("Content-Type", "application/json")
		handler.UpdateAdvancedSettings(c)
		return rec
	}

	getSettings := func() service.OpsAdvancedSettings {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/advanced-settings", nil)
		handler.GetAdvancedSettings(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var body struct {
			Data service.OpsAdvancedSettings `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		return body.Data
	}

	// Seed 5h=0.92, 7d=0.86 via full PUT.
	seedRec := putRaw(`{
		"data_retention":{"cleanup_enabled":true,"cleanup_schedule":"0 2 * * *","error_log_retention_days":30,"minute_metrics_retention_days":30,"hourly_metrics_retention_days":30},
		"aggregation":{"aggregation_enabled":false},
		"openai_account_quota_auto_pause":{"default_threshold_5h":0.92,"default_threshold_7d":0.86},
		"ignore_count_tokens_errors":true,
		"ignore_context_canceled":true,
		"auto_refresh_interval_seconds":30
	}`)
	require.Equal(t, http.StatusOK, seedRec.Code, seedRec.Body.String())
	require.Equal(t, 0.92, settingSvc.GetOpenAIQuotaAutoPauseSettings(context.Background()).DefaultThreshold5h)
	require.Equal(t, 0.86, settingSvc.GetOpenAIQuotaAutoPauseSettings(context.Background()).DefaultThreshold7d)

	// T03: Legacy PUT omitting openai_account_quota_auto_pause preserves both persisted thresholds.
	t03Rec := putRaw(`{
		"data_retention":{"cleanup_enabled":true,"cleanup_schedule":"0 2 * * *","error_log_retention_days":30,"minute_metrics_retention_days":30,"hourly_metrics_retention_days":30},
		"aggregation":{"aggregation_enabled":true},
		"ignore_count_tokens_errors":true,
		"ignore_context_canceled":true,
		"display_openai_token_stats":true,
		"auto_refresh_interval_seconds":45
	}`)
	require.Equal(t, http.StatusOK, t03Rec.Code, t03Rec.Body.String())
	got := getSettings()
	require.True(t, got.DisplayOpenAITokenStats)
	require.Equal(t, 0.92, got.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.86, got.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)
	require.Equal(t, got.OpenAIAccountQuotaAutoPause, settingSvc.GetOpenAIQuotaAutoPauseSettings(context.Background()))

	// T04: Updating only default_threshold_5h preserves default_threshold_7d (and vice versa).
	t04aRec := putRaw(`{
		"data_retention":{"cleanup_enabled":true,"cleanup_schedule":"0 2 * * *","error_log_retention_days":30,"minute_metrics_retention_days":30,"hourly_metrics_retention_days":30},
		"aggregation":{"aggregation_enabled":true},
		"openai_account_quota_auto_pause":{"default_threshold_5h":0.78},
		"auto_refresh_interval_seconds":30
	}`)
	require.Equal(t, http.StatusOK, t04aRec.Code, t04aRec.Body.String())
	got = getSettings()
	require.Equal(t, 0.78, got.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.86, got.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	t04bRec := putRaw(`{
		"data_retention":{"cleanup_enabled":true,"cleanup_schedule":"0 2 * * *","error_log_retention_days":30,"minute_metrics_retention_days":30,"hourly_metrics_retention_days":30},
		"aggregation":{"aggregation_enabled":true},
		"openai_account_quota_auto_pause":{"default_threshold_7d":0.66},
		"auto_refresh_interval_seconds":30
	}`)
	require.Equal(t, http.StatusOK, t04bRec.Code, t04bRec.Body.String())
	got = getSettings()
	require.Equal(t, 0.78, got.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.66, got.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	// T05: Explicit 0 disables only the specified window; passing both 0 disables both.
	t05aRec := putRaw(`{
		"data_retention":{"cleanup_enabled":true,"cleanup_schedule":"0 2 * * *","error_log_retention_days":30,"minute_metrics_retention_days":30,"hourly_metrics_retention_days":30},
		"aggregation":{"aggregation_enabled":true},
		"openai_account_quota_auto_pause":{"default_threshold_5h":0},
		"auto_refresh_interval_seconds":30
	}`)
	require.Equal(t, http.StatusOK, t05aRec.Code, t05aRec.Body.String())
	got = getSettings()
	require.Equal(t, 0.0, got.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.66, got.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	t05bRec := putRaw(`{
		"data_retention":{"cleanup_enabled":true,"cleanup_schedule":"0 2 * * *","error_log_retention_days":30,"minute_metrics_retention_days":30,"hourly_metrics_retention_days":30},
		"aggregation":{"aggregation_enabled":true},
		"openai_account_quota_auto_pause":{"default_threshold_7d":0},
		"auto_refresh_interval_seconds":30
	}`)
	require.Equal(t, http.StatusOK, t05bRec.Code, t05bRec.Body.String())
	got = getSettings()
	require.Equal(t, 0.0, got.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.0, got.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	// Re-seed non-zero values and verify DB read failure rejects legacy PUT with 500 without overwriting DB.
	require.Equal(t, http.StatusOK, putRaw(`{
		"data_retention":{"cleanup_enabled":true,"cleanup_schedule":"0 2 * * *","error_log_retention_days":30,"minute_metrics_retention_days":30,"hourly_metrics_retention_days":30},
		"aggregation":{"aggregation_enabled":false},
		"openai_account_quota_auto_pause":{"default_threshold_5h":0.9,"default_threshold_7d":0.8},
		"auto_refresh_interval_seconds":30
	}`).Code)
	setsBefore := repo.setCalls
	repo.getErr = errors.New("storage unavailable")
	errRec := putRaw(`{
		"data_retention":{"cleanup_enabled":true,"cleanup_schedule":"0 2 * * *","error_log_retention_days":30,"minute_metrics_retention_days":30,"hourly_metrics_retention_days":30},
		"aggregation":{"aggregation_enabled":false},
		"auto_refresh_interval_seconds":30
	}`)
	require.Equal(t, http.StatusInternalServerError, errRec.Code, errRec.Body.String())
	require.Equal(t, setsBefore, repo.setCalls, "storage read failure must not overwrite persisted config")

	repo.getErr = nil
	got = getSettings()
	require.Equal(t, 0.9, got.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.8, got.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)
}
