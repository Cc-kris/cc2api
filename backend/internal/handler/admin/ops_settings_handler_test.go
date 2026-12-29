//go:build unit

package admin

import (
	"bytes"
	"encoding/json"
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
