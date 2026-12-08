package admin

import (
	"bytes"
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

func doForwardedIPUpdateSettings(t *testing.T, h *SettingHandler, payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h.UpdateSettings(c)
	return rec
}

func TestSettingHandlerUpdateSettingsForwardedClientIPHeadersOmittedPreservesAndEmptyClears(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}}
	repo := &settingHandlerRepoStub{values: map[string]string{
		service.SettingKeyForwardedClientIPHeaders: `["X-Cdn-Ip","True-Client-Ip"]`,
	}}
	svc := service.NewSettingService(repo, cfg)
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

	preserved := doForwardedIPUpdateSettings(t, h, map[string]any{"registration_enabled": true})
	require.Equal(t, http.StatusOK, preserved.Code, preserved.Body.String())
	require.JSONEq(t, `["X-Cdn-Ip","True-Client-Ip"]`, repo.values[service.SettingKeyForwardedClientIPHeaders])
	require.Contains(t, preserved.Body.String(), `"forwarded_client_ip_headers":["X-Cdn-Ip","True-Client-Ip"]`)

	cleared := doForwardedIPUpdateSettings(t, h, map[string]any{"forwarded_client_ip_headers": []string{}})
	require.Equal(t, http.StatusOK, cleared.Code, cleared.Body.String())
	require.JSONEq(t, `[]`, repo.values[service.SettingKeyForwardedClientIPHeaders])
	require.Contains(t, cleared.Body.String(), `"forwarded_client_ip_headers":[]`)
}

func TestSettingHandlerUpdateSettingsMalformedForwardedClientIPHeadersRemainFailClosedWhenOmitted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}}
	repo := &settingHandlerRepoStub{values: map[string]string{
		service.SettingKeyAPIKeyACLTrustForwardedIP: "true",
		service.SettingKeyForwardedClientIPHeaders:  `{"not":"an array"}`,
	}}
	svc := service.NewSettingService(repo, cfg)
	require.ErrorContains(t, svc.LoadForwardedClientIPSettings(context.Background()), "load forwarded client ip headers")
	require.False(t, cfg.ForwardedClientIPSettings().TrustForwardedIP)
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

	rec := doForwardedIPUpdateSettings(t, h, map[string]any{"registration_enabled": true})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "false", repo.values[service.SettingKeyAPIKeyACLTrustForwardedIP])
	require.JSONEq(t, `[]`, repo.values[service.SettingKeyForwardedClientIPHeaders])
	runtimeSettings := cfg.ForwardedClientIPSettings()
	require.False(t, runtimeSettings.TrustForwardedIP)
	require.Empty(t, runtimeSettings.Headers)
	require.Contains(t, rec.Body.String(), `"api_key_acl_trust_forwarded_ip":false`)
	require.Contains(t, rec.Body.String(), `"forwarded_client_ip_headers":[]`)
}

func TestSettingHandlerUpdateSettingsRejectsInvalidAndForbiddenForwardedClientIPHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, badHeader := range []string{"Host", "Authorization", "Cookie", "X Bad"} {
		t.Run(badHeader, func(t *testing.T) {
			cfg := &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}}
			repo := &settingHandlerRepoStub{values: map[string]string{
				service.SettingKeyForwardedClientIPHeaders: `["X-Existing-IP"]`,
			}}
			svc := service.NewSettingService(repo, cfg)
			h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

			rec := doForwardedIPUpdateSettings(t, h, map[string]any{
				"forwarded_client_ip_headers": []string{badHeader},
			})
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.JSONEq(t, `["X-Existing-IP"]`, repo.values[service.SettingKeyForwardedClientIPHeaders])
		})
	}
}

func TestSettingHandlerGetSettingsIncludesForwardedClientIPHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}}
	repo := &settingHandlerRepoStub{values: map[string]string{
		service.SettingKeyAPIKeyACLTrustForwardedIP: "true",
		service.SettingKeyForwardedClientIPHeaders:  `["CF-Connecting-IP","X-Cdn-Ip"]`,
	}}
	svc := service.NewSettingService(repo, cfg)
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
	h.GetSettings(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"api_key_acl_trust_forwarded_ip":true`)
	require.Contains(t, rec.Body.String(), `"forwarded_client_ip_headers":["Cf-Connecting-Ip","X-Cdn-Ip"]`)
}
