//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const breakerSettingsKey = "openai_apikey_health_breaker_settings"

// newBreakerHTTPHandler wires a real SettingService over the in-memory repo stub
// shared with the other admin settings tests. Only the storage boundary is faked.
func newBreakerHTTPHandler(t *testing.T, stored *service.OpenAIAPIKeyHealthBreakerSettings) (*SettingHandler, *settingHandlerRepoStub) {
	t.Helper()
	repo := &settingHandlerRepoStub{values: map[string]string{}}
	if stored != nil {
		raw, err := json.Marshal(stored)
		require.NoError(t, err)
		repo.values[service.SettingKeyOpenAIAPIKeyHealthBreakerSettings] = string(raw)
	}
	svc := service.NewSettingService(breakerSetRepo{repo}, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
	return NewSettingHandler(svc, nil, nil, nil, nil, nil, nil), repo
}

// breakerSetRepo adds a recording Set to the shared stub, which panics on Set. The
// dedicated breaker write calls Set for the single breaker key.
type breakerSetRepo struct{ *settingHandlerRepoStub }

func (r breakerSetRepo) Set(ctx context.Context, key, value string) error {
	if r.values == nil {
		r.values = map[string]string{}
	}
	r.values[key] = value
	r.lastUpdates = map[string]string{key: value}
	return nil
}

// doBreakerRequest drives the dedicated breaker handler methods through gin.
func doBreakerRequest(t *testing.T, h *SettingHandler, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, "/api/v1/admin/settings/openai-apikey-health-breaker", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if method == http.MethodPut {
		h.UpdateOpenAIAPIKeyHealthBreakerSettings(c)
	} else {
		h.GetOpenAIAPIKeyHealthBreakerSettings(c)
	}
	return rec
}

// storedBreaker reads what the write path persisted, not a cached copy.
func storedBreaker(t *testing.T, repo *settingHandlerRepoStub) service.OpenAIAPIKeyHealthBreakerSettings {
	t.Helper()
	raw, ok := repo.values[service.SettingKeyOpenAIAPIKeyHealthBreakerSettings]
	if !ok {
		return *service.DefaultOpenAIAPIKeyHealthBreakerSettings()
	}
	var out service.OpenAIAPIKeyHealthBreakerSettings
	require.NoError(t, json.Unmarshal([]byte(raw), &out))
	return out
}

// envelopeData returns the standard envelope's data object and checks it has exactly
// the four canonical keys.
func envelopeData(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var top struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &top))
	require.NotNil(t, top.Data, "missing standard envelope data: %s", body)
	require.Len(t, top.Data, 4, "unexpected keys: %v", top.Data)
	for _, k := range []string{"enabled", "window_minutes", "failure_threshold", "cooldown_minutes"} {
		require.Contains(t, top.Data, k)
	}
	return top.Data
}

func TestBreakerRoutePartialDirectFieldsWritesOnlyBreakerKey(t *testing.T) {
	h, repo := newBreakerHTTPHandler(t, &service.OpenAIAPIKeyHealthBreakerSettings{
		Enabled: true, WindowMinutes: 5, FailureThreshold: 7, CooldownMinutes: 3,
	})

	rec := doBreakerRequest(t, h, http.MethodPut, `{"failure_threshold":9}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, service.OpenAIAPIKeyHealthBreakerSettings{
		Enabled: true, WindowMinutes: 5, FailureThreshold: 9, CooldownMinutes: 3,
	}, storedBreaker(t, repo))
	require.Equal(t, []string{breakerSettingsKey}, keysOf(repo.lastUpdates), "only the breaker key may be written")
	got := envelopeData(t, rec.Body.Bytes())
	require.EqualValues(t, 9, got["failure_threshold"])
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestBreakerRouteOmittedAndNullPreserveStoredValue(t *testing.T) {
	stored := service.OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 5, FailureThreshold: 7, CooldownMinutes: 3}
	cases := map[string]string{
		"empty_body":          `{}`,
		"all_fields_null":     `{"enabled":null,"window_minutes":null,"failure_threshold":null,"cooldown_minutes":null}`,
		"same_value_explicit": `{"enabled":true}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			h, repo := newBreakerHTTPHandler(t, &stored)
			rec := doBreakerRequest(t, h, http.MethodPut, body)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, stored, storedBreaker(t, repo))
			require.Nil(t, repo.lastUpdates, "a no-op PUT must not write")
		})
	}
}

func TestBreakerRouteInvalidInputWritesNothing(t *testing.T) {
	stored := service.OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 5, FailureThreshold: 7, CooldownMinutes: 3}
	cases := map[string]string{
		"window_zero":         `{"window_minutes":0}`,
		"threshold_too_large": `{"failure_threshold":10001}`,
		"cooldown_too_large":  `{"cooldown_minutes":61}`,
		"window_wrong_type":   `{"window_minutes":"5"}`,
		"enabled_wrong_type":  `{"enabled":"yes"}`,
		"malformed_json":      `{"window_minutes":`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			h, repo := newBreakerHTTPHandler(t, &stored)
			rec := doBreakerRequest(t, h, http.MethodPut, body)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Nil(t, repo.lastUpdates)
			require.Equal(t, stored, storedBreaker(t, repo))
		})
	}
}

func TestBreakerRouteCanonicalGetAndPutResponse(t *testing.T) {
	h, _ := newBreakerHTTPHandler(t, nil)
	got := envelopeData(t, doBreakerRequest(t, h, http.MethodGet, "").Body.Bytes())
	def := service.DefaultOpenAIAPIKeyHealthBreakerSettings()
	require.Equal(t, def.Enabled, got["enabled"])
	require.EqualValues(t, def.WindowMinutes, got["window_minutes"])
	require.EqualValues(t, def.FailureThreshold, got["failure_threshold"])
	require.EqualValues(t, def.CooldownMinutes, got["cooldown_minutes"])

	rec := doBreakerRequest(t, h, http.MethodPut, `{"enabled":true}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, true, envelopeData(t, rec.Body.Bytes())["enabled"])
}

func captureAuditLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func TestBreakerRouteAuditNamesFieldOnlyOnChange(t *testing.T) {
	stored := service.OpenAIAPIKeyHealthBreakerSettings{Enabled: false, WindowMinutes: 2, FailureThreshold: 10, CooldownMinutes: 5}

	t.Run("change_logs_field_name_only", func(t *testing.T) {
		buf := captureAuditLog(t)
		h, _ := newBreakerHTTPHandler(t, &stored)
		rec := doBreakerRequest(t, h, http.MethodPut, `{"enabled":true}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Contains(t, buf.String(), `"changed":["`+breakerSettingsKey+`"]`)
		require.NotContains(t, buf.String(), "failure_threshold")
	})

	t.Run("no_op_and_invalid_write_no_audit", func(t *testing.T) {
		for _, body := range []string{`{"enabled":false}`, `{"window_minutes":0}`} {
			buf := captureAuditLog(t)
			h, _ := newBreakerHTTPHandler(t, &stored)
			doBreakerRequest(t, h, http.MethodPut, body)
			require.NotContains(t, buf.String(), "settings updated", "body %s", body)
		}
	})
}

func TestBulkPutIgnoresBreakerAndBulkGetStillReturnsIt(t *testing.T) {
	h, repo := newBreakerHTTPHandler(t, &service.OpenAIAPIKeyHealthBreakerSettings{
		Enabled: true, WindowMinutes: 5, FailureThreshold: 7, CooldownMinutes: 3,
	})
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings",
		bytes.NewBufferString(`{"openai_apikey_health_breaker_settings":{"failure_threshold":9}}`))
	c.Request.Header.Set("Content-Type", "application/json")
	h.UpdateSettings(c)
	require.NotContains(t, repo.lastUpdates, breakerSettingsKey, "bulk PUT must not write the breaker")
	require.Equal(t, 7, storedBreaker(t, repo).FailureThreshold)

	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
	h.GetSettings(c)
	require.Contains(t, rec.Body.String(), `"openai_apikey_health_breaker_settings"`)
}
