package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminPaymentConfigAndSettingsQuickAmountsUnified(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &settingHandlerRepoStub{values: map[string]string{}}
	cfgSvc := service.NewPaymentConfigService(nil, repo, nil)
	settingSvc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})

	paymentHandler := NewPaymentHandler(nil, cfgSvc)
	settingHandler := NewSettingHandler(settingSvc, nil, nil, nil, cfgSvc, nil, nil)

	r := gin.New()
	r.GET("/api/v1/admin/payment/config", paymentHandler.GetConfig)
	r.PUT("/api/v1/admin/payment/config", paymentHandler.UpdateConfig)
	r.GET("/api/v1/admin/settings", settingHandler.GetSettings)
	r.PUT("/api/v1/admin/settings", settingHandler.UpdateSettings)

	// 1. Both GET endpoints return identical default values
	recCfg := httptest.NewRecorder()
	r.ServeHTTP(recCfg, httptest.NewRequest(http.MethodGet, "/api/v1/admin/payment/config", nil))
	require.Equal(t, http.StatusOK, recCfg.Code)
	var cfgResp struct {
		Code int                   `json:"code"`
		Data service.PaymentConfig `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recCfg.Body.Bytes(), &cfgResp))
	require.Equal(t, []float64{10, 50, 100, 500}, cfgResp.Data.QuickAmounts)
	require.False(t, cfgResp.Data.CustomAmountEnabled)

	recSet := httptest.NewRecorder()
	r.ServeHTTP(recSet, httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil))
	require.Equal(t, http.StatusOK, recSet.Code)
	var setResp struct {
		Code int                `json:"code"`
		Data dto.SystemSettings `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recSet.Body.Bytes(), &setResp))
	require.Equal(t, []float64{10, 50, 100, 500}, setResp.Data.PaymentQuickAmounts)
	require.False(t, setResp.Data.PaymentCustomAmountEnabled)

	// 2. PUT /admin/settings updates quick amounts (dedup + sort) and custom switch, reflected in /admin/payment/config
	updateBody := `{"payment_quick_amounts":[200,20,50,20],"payment_custom_amount_enabled":true}`
	recPutSet := httptest.NewRecorder()
	reqPutSet := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewBufferString(updateBody))
	reqPutSet.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(recPutSet, reqPutSet)
	require.Equal(t, http.StatusOK, recPutSet.Code)

	var updatedSetResp struct {
		Code int                `json:"code"`
		Data dto.SystemSettings `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recPutSet.Body.Bytes(), &updatedSetResp))
	require.Equal(t, []float64{20, 50, 200}, updatedSetResp.Data.PaymentQuickAmounts)
	require.True(t, updatedSetResp.Data.PaymentCustomAmountEnabled)

	recCfgAfter := httptest.NewRecorder()
	r.ServeHTTP(recCfgAfter, httptest.NewRequest(http.MethodGet, "/api/v1/admin/payment/config", nil))
	require.Equal(t, http.StatusOK, recCfgAfter.Code)
	require.NoError(t, json.Unmarshal(recCfgAfter.Body.Bytes(), &cfgResp))
	require.Equal(t, []float64{20, 50, 200}, cfgResp.Data.QuickAmounts)
	require.True(t, cfgResp.Data.CustomAmountEnabled)

	// 3. PUT /admin/settings rejecting invalid both-disabled returns 400 INVALID_QUICK_AMOUNTS
	invalidBody := `{"payment_quick_amounts":[],"payment_custom_amount_enabled":false}`
	recBadSet := httptest.NewRecorder()
	reqBadSet := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewBufferString(invalidBody))
	reqBadSet.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(recBadSet, reqBadSet)
	require.Equal(t, http.StatusBadRequest, recBadSet.Code)
	require.Contains(t, recBadSet.Body.String(), "INVALID_QUICK_AMOUNTS")

	// 4. PUT /admin/payment/config updates empty quick_amounts when custom enabled and rejects invalid when disabled
	recPutCfg := httptest.NewRecorder()
	reqPutCfg := httptest.NewRequest(http.MethodPut, "/api/v1/admin/payment/config", bytes.NewBufferString(`{"quick_amounts":[],"custom_amount_enabled":true}`))
	reqPutCfg.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(recPutCfg, reqPutCfg)
	require.Equal(t, http.StatusOK, recPutCfg.Code)

	recGetEmpty := httptest.NewRecorder()
	r.ServeHTTP(recGetEmpty, httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil))
	require.Equal(t, http.StatusOK, recGetEmpty.Code)
	require.Contains(t, recGetEmpty.Body.String(), `"payment_quick_amounts":[]`)
	require.Contains(t, recGetEmpty.Body.String(), `"payment_custom_amount_enabled":true`)

	// Turning off custom_amount_enabled alone while stored quick_amounts is [] must fail
	recDisableFail := httptest.NewRecorder()
	reqDisableFail := httptest.NewRequest(http.MethodPut, "/api/v1/admin/payment/config", bytes.NewBufferString(`{"custom_amount_enabled":false}`))
	reqDisableFail.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(recDisableFail, reqDisableFail)
	require.Equal(t, http.StatusBadRequest, recDisableFail.Code)
	require.Contains(t, recDisableFail.Body.String(), "INVALID_QUICK_AMOUNTS")

	// 5. Omitting payment_quick_amounts / payment_custom_amount_enabled in PUT /admin/settings preserves stored values
	recOmit := httptest.NewRecorder()
	reqOmit := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewBufferString(`{"site_name":"Sub2API"}`))
	reqOmit.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(recOmit, reqOmit)
	require.Equal(t, http.StatusOK, recOmit.Code)
	require.Contains(t, recOmit.Body.String(), `"payment_quick_amounts":[]`)
	require.Contains(t, recOmit.Body.String(), `"payment_custom_amount_enabled":true`)
}

func TestAdminSettings_InvalidPaymentConfigDoesNotPersistGeneralSettings(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("invalid quick_amounts + custom_amount_enabled=false leaves site_name untouched", func(t *testing.T) {
		repo := &settingHandlerRepoStub{values: map[string]string{
			service.SettingKeySiteName:         "InitialSite",
			service.SettingQuickAmounts:        "[10,50]",
			service.SettingCustomAmountEnabled: "false",
		}}
		cfgSvc := service.NewPaymentConfigService(nil, repo, nil)
		settingSvc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
		settingHandler := NewSettingHandler(settingSvc, nil, nil, nil, cfgSvc, nil, nil)

		r := gin.New()
		r.GET("/api/v1/admin/settings", settingHandler.GetSettings)
		r.PUT("/api/v1/admin/settings", settingHandler.UpdateSettings)

		body := `{"site_name":"MutatedSite","payment_quick_amounts":[],"payment_custom_amount_enabled":false}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "INVALID_QUICK_AMOUNTS")
		require.Equal(t, "InitialSite", repo.values[service.SettingKeySiteName])
		require.Equal(t, "[10,50]", repo.values[service.SettingQuickAmounts])
		require.Equal(t, "false", repo.values[service.SettingCustomAmountEnabled])

		recGet := httptest.NewRecorder()
		r.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil))
		require.Equal(t, http.StatusOK, recGet.Code)
		var resp struct {
			Code int                `json:"code"`
			Data dto.SystemSettings `json:"data"`
		}
		require.NoError(t, json.Unmarshal(recGet.Body.Bytes(), &resp))
		require.Equal(t, "InitialSite", resp.Data.SiteName)
		require.Equal(t, []float64{10, 50}, resp.Data.PaymentQuickAmounts)
		require.False(t, resp.Data.PaymentCustomAmountEnabled)
	})

	t.Run("disabling custom_amount_enabled against stored empty quick_amounts leaves general settings untouched", func(t *testing.T) {
		repo := &settingHandlerRepoStub{values: map[string]string{
			service.SettingKeySiteName:         "KeepMe",
			service.SettingQuickAmounts:        "[]",
			service.SettingCustomAmountEnabled: "true",
		}}
		cfgSvc := service.NewPaymentConfigService(nil, repo, nil)
		settingSvc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
		settingHandler := NewSettingHandler(settingSvc, nil, nil, nil, cfgSvc, nil, nil)

		r := gin.New()
		r.PUT("/api/v1/admin/settings", settingHandler.UpdateSettings)

		body := `{"site_name":"ShouldNotWrite","payment_custom_amount_enabled":false}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "INVALID_QUICK_AMOUNTS")
		require.Equal(t, "KeepMe", repo.values[service.SettingKeySiteName])
		require.Equal(t, "true", repo.values[service.SettingCustomAmountEnabled])
	})
}
