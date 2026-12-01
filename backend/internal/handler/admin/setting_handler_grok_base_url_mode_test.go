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
	"github.com/tidwall/gjson"
)

func updateSettingsForGrokBaseURLMode(t *testing.T, values map[string]string, payload map[string]any) (*settingHandlerRepoStub, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	repo := &settingHandlerRepoStub{values: values}
	handler := NewSettingHandler(service.NewSettingService(repo, &config.Config{}), nil, nil, nil, nil, nil, nil)
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	handler.UpdateSettings(c)
	return repo, rec
}

func TestSettingHandlerUpdateSettingsGrokDefaultBaseURLModeWritable(t *testing.T) {
	repo, rec := updateSettingsForGrokBaseURLMode(t, map[string]string{
		service.SettingKeyRegistrationEnabled:   "true",
		service.SettingKeyGrokDefaultBaseURLMode: service.GrokDefaultBaseURLModeCLI,
	}, map[string]any{
		"grok_default_base_url_mode": "  eu-west-1  ",
	})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, service.GrokDefaultBaseURLModeEUWest1, gjson.Get(rec.Body.String(), "data.grok_default_base_url_mode").String())
	require.Equal(t, service.GrokDefaultBaseURLModeEUWest1, repo.lastUpdates[service.SettingKeyGrokDefaultBaseURLMode])
	require.Equal(t, service.GrokDefaultBaseURLModeEUWest1, repo.values[service.SettingKeyGrokDefaultBaseURLMode])
}

func TestSettingHandlerUpdateSettingsGrokDefaultBaseURLModeOmittedPreservesStoredValue(t *testing.T) {
	repo, rec := updateSettingsForGrokBaseURLMode(t, map[string]string{
		service.SettingKeyRegistrationEnabled:   "true",
		service.SettingKeyGrokDefaultBaseURLMode: service.GrokDefaultBaseURLModeUSWest2,
	}, map[string]any{
		"registration_enabled": true,
	})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, service.GrokDefaultBaseURLModeUSWest2, repo.lastUpdates[service.SettingKeyGrokDefaultBaseURLMode])
}

func TestSettingHandlerUpdateSettingsGrokDefaultBaseURLModeNormalizesInvalidValue(t *testing.T) {
	repo, rec := updateSettingsForGrokBaseURLMode(t, map[string]string{
		service.SettingKeyRegistrationEnabled:   "true",
		service.SettingKeyGrokDefaultBaseURLMode: service.GrokDefaultBaseURLModeUSWest2,
	}, map[string]any{
		"grok_default_base_url_mode": "https://attacker.invalid/v1",
	})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, service.GrokDefaultBaseURLModeCLI, repo.lastUpdates[service.SettingKeyGrokDefaultBaseURLMode])
}
