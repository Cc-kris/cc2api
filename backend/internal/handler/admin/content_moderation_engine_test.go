package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type contentModerationAdminTestSettingRepo struct {
	values map[string]string
}

func (r *contentModerationAdminTestSettingRepo) Get(_ context.Context, key string) (*service.Setting, error) {
	if v, ok := r.values[key]; ok {
		return &service.Setting{Key: key, Value: v}, nil
	}
	return nil, service.ErrSettingNotFound
}

func (r *contentModerationAdminTestSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := r.values[key]; ok {
		return v, nil
	}
	return "", service.ErrSettingNotFound
}

func (r *contentModerationAdminTestSettingRepo) Set(_ context.Context, key, value string) error {
	if r.values == nil {
		r.values = map[string]string{}
	}
	r.values[key] = value
	return nil
}

func (r *contentModerationAdminTestSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *contentModerationAdminTestSettingRepo) SetMultiple(_ context.Context, settings map[string]string) error {
	if r.values == nil {
		r.values = map[string]string{}
	}
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *contentModerationAdminTestSettingRepo) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *contentModerationAdminTestSettingRepo) Delete(_ context.Context, key string) error {
	delete(r.values, key)
	return nil
}

func TestContentModerationEngineHandlerRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	settingRepo := &contentModerationAdminTestSettingRepo{values: map[string]string{
		service.SettingKeyContentModerationConfig: `{"enabled":true,"mode":"pre_block","base_url":"http://moderation.invalid","model":"omni-moderation-latest","api_key":"sk-legacy-1234","model_filter":{"type":"exclude","models":["gpt-4o-mini"]}}`,
	}}
	svc := service.NewContentModerationService(settingRepo, nil, nil, nil, nil, nil, nil, nil)
	h := NewContentModerationHandler(svc)

	r := gin.New()
	r.GET("/config", h.GetConfig)
	r.PUT("/config", h.UpdateConfig)
	r.POST("/test-api-keys", h.TestAPIKeys)

	// 1. PUT valid openai engine_configs update
	updateBody := `{"engine":"openai","engine_configs":{"openai":{"model":"omni-moderation-2024-09-26","api_key":"sk-new-5678"}}}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/config", bytes.NewBufferString(updateBody))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotContains(t, rec.Body.String(), "sk-legacy-1234")
	require.NotContains(t, rec.Body.String(), "sk-new-5678")

	var putResp struct {
		Code int                                 `json:"code"`
		Data service.ContentModerationConfigView `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &putResp))
	require.Equal(t, service.ContentModerationEngineOpenAI, putResp.Data.Engine)
	require.Equal(t, "omni-moderation-2024-09-26", putResp.Data.Model)
	require.Equal(t, 2, putResp.Data.APIKeyCount)
	require.Equal(t, service.ContentModerationModelFilterExclude, putResp.Data.ModelFilter.Type)
	require.Equal(t, []string{"gpt-4o-mini"}, putResp.Data.ModelFilter.Models)
	require.Contains(t, putResp.Data.EngineConfigs, service.ContentModerationEngineOpenAI)
	require.Contains(t, putResp.Data.EngineConfigs, service.ContentModerationEngineTypeSafe)

	// 2. PUT valid typesafe engine_configs update
	tsBody := `{"engine":"typesafe","engine_configs":{"typesafe":{"base_url":"https://api.typesafe.ai","model":"jev-latest","api_keys":["ts-new-secret"],"thresholds":{"sexual":0.91}}}}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/config", bytes.NewBufferString(tsBody))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"engine":"typesafe"`)
	require.Contains(t, rec.Body.String(), `"sexual":0.91`)
	require.NotContains(t, rec.Body.String(), "ts-new-secret")
	require.NotContains(t, rec.Body.String(), "sk-legacy-1234")
	require.NotContains(t, rec.Body.String(), "sk-new-5678")

	// 3. GET returns the same engine config view with both profiles
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/config", nil)
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"model":"jev-latest"`)
	require.NotContains(t, rec.Body.String(), "ts-new-secret")
	require.NotContains(t, rec.Body.String(), "sk-legacy-1234")
	require.NotContains(t, rec.Body.String(), "sk-new-5678")

	// 4. PUT rejects unknown engine with 400
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/config", bytes.NewBufferString(`{"engine":"unknown_engine"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// 5. POST /test-api-keys rejects unknown engine with 400
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/test-api-keys", bytes.NewBufferString(`{"engine":"unknown_engine","prompt":"hello"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}
