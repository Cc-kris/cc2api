package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountHandlerGetAvailableModels_OpenAIUsesDiscoveryProjection(t *testing.T) {
	adminSvc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       71,
			Name:     "openai-apikey",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":       "sk-upstream",
				"base_url":      "https://models.example/v1",
				"model_mapping": map[string]any{"public-alias": "upstream-target"},
			},
			Concurrency: 1,
		},
	}
	upstream := &syncUpstreamHTTPUpstream{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"upstream-target","owned_by":"provider"}]}`)),
	}}
	accountTestSvc := service.NewAccountTestService(
		nil, nil, nil, nil, nil,
		upstream,
		&config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		nil,
	)
	accountTestSvc.SetOpenAIGatewayService(&service.OpenAIGatewayService{})
	router := setupAvailableModelsRouter(adminSvc, func(h *AccountHandler) {
		h.accountTestService = accountTestSvc
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/71/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	require.Equal(t, "public-alias", resp.Data[0].ID)
	require.Equal(t, "public-alias", resp.Data[0].DisplayName)
}

func TestAccountHandlerGetAvailableModels_OpenAIDiscoveryFailureKeepsStaticFallback(t *testing.T) {
	adminSvc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       72,
			Name:     "openai-apikey-failing-upstream",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":       "sk-upstream",
				"base_url":      "https://models.example/v1",
				"model_mapping": map[string]any{"public-alias": "upstream-target"},
			},
			Concurrency: 1,
		},
	}
	upstream := &syncUpstreamHTTPUpstream{err: io.ErrUnexpectedEOF}
	accountTestSvc := service.NewAccountTestService(
		nil, nil, nil, nil, nil,
		upstream,
		&config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		nil,
	)
	accountTestSvc.SetOpenAIGatewayService(&service.OpenAIGatewayService{})
	router := setupAvailableModelsRouter(adminSvc, func(h *AccountHandler) {
		h.accountTestService = accountTestSvc
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/72/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "discovery errors must not turn the picker into a 500")
	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	require.Equal(t, "public-alias", resp.Data[0].ID)
}