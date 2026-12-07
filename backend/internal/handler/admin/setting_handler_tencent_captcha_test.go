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

func TestSettingHandlerTencentCaptchaGetDoesNotLeakSecrets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}}
	repo := &settingHandlerRepoStub{values: map[string]string{
		service.SettingKeyTencentCaptchaEnabled:        "true",
		service.SettingKeyTencentCaptchaAppID:          "1900000001",
		service.SettingKeyTencentCaptchaAppSecretKey:   "super-secret-app-key",
		service.SettingKeyTencentCaptchaCloudSecretID:  "super-secret-cloud-id",
		service.SettingKeyTencentCaptchaCloudSecretKey: "super-secret-cloud-key",
		service.SettingKeyTencentCaptchaRegion:         service.TencentCaptchaRegionINTL,
	}}
	svc := service.NewSettingService(repo, cfg)
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
	h.GetSettings(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body := rec.Body.String()
	require.Contains(t, body, `"tencent_captcha_enabled":true`)
	require.Contains(t, body, `"tencent_captcha_app_id":"1900000001"`)
	require.Contains(t, body, `"tencent_captcha_app_secret_key_configured":true`)
	require.Contains(t, body, `"tencent_captcha_cloud_secret_id_configured":true`)
	require.Contains(t, body, `"tencent_captcha_cloud_secret_key_configured":true`)
	require.Contains(t, body, `"tencent_captcha_region":"intl"`)
	require.NotContains(t, body, "super-secret-app-key")
	require.NotContains(t, body, "super-secret-cloud-id")
	require.NotContains(t, body, "super-secret-cloud-key")
}

func TestSettingHandlerTencentCaptchaUpdateValidationAndPartialPayload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}}
	repo := &settingHandlerRepoStub{values: map[string]string{
		service.SettingKeyTencentCaptchaEnabled:        "true",
		service.SettingKeyTencentCaptchaAppID:          "1900000001",
		service.SettingKeyTencentCaptchaAppSecretKey:   "app-secret",
		service.SettingKeyTencentCaptchaCloudSecretID:  "cloud-id",
		service.SettingKeyTencentCaptchaCloudSecretKey: "cloud-key",
		service.SettingKeyTencentCaptchaRegion:         service.TencentCaptchaRegionINTL,
	}}
	svc := service.NewSettingService(repo, cfg)
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

	doPut := func(payload map[string]any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewReader(raw))
		c.Request.Header.Set("Content-Type", "application/json")
		h.UpdateSettings(c)
		return rec
	}

	t.Run("partial payload preserves existing tencent captcha settings", func(t *testing.T) {
		rec := doPut(map[string]any{"registration_enabled": true})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "true", repo.values[service.SettingKeyTencentCaptchaEnabled])
		require.Equal(t, "1900000001", repo.values[service.SettingKeyTencentCaptchaAppID])
		require.Equal(t, service.TencentCaptchaRegionINTL, repo.values[service.SettingKeyTencentCaptchaRegion])
		require.Equal(t, "app-secret", repo.values[service.SettingKeyTencentCaptchaAppSecretKey])
		require.NotContains(t, rec.Body.String(), "app-secret")
		require.NotContains(t, rec.Body.String(), "cloud-id")
		require.NotContains(t, rec.Body.String(), "cloud-key")
	})

	t.Run("rejects enabling both turnstile and tencent captcha", func(t *testing.T) {
		rec := doPut(map[string]any{
			"turnstile_enabled":       true,
			"tencent_captcha_enabled": true,
		})
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "cannot be enabled at the same time")
	})

	t.Run("normalizes invalid region to cn", func(t *testing.T) {
		rec := doPut(map[string]any{
			"tencent_captcha_enabled": true,
			"tencent_captcha_region":  "invalid-region",
		})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, service.TencentCaptchaRegionCN, repo.values[service.SettingKeyTencentCaptchaRegion])
	})
}
