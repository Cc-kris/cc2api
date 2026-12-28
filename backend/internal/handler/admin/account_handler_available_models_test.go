package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type availableModelsAdminService struct {
	*stubAdminService
	account service.Account
}

func (s *availableModelsAdminService) GetAccount(_ context.Context, id int64) (*service.Account, error) {
	if s.account.ID == id {
		acc := s.account
		return &acc, nil
	}
	return s.stubAdminService.GetAccount(context.Background(), id)
}

func setupAvailableModelsRouter(adminSvc service.AdminService, opts ...func(*AccountHandler)) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(adminSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	for _, opt := range opts {
		opt(handler)
	}
	router.GET("/api/v1/admin/accounts/:id/models", handler.GetAvailableModels)
	return router
}

type syncUpstreamHTTPUpstream struct {
	resp *http.Response
	err  error
}

func (u *syncUpstreamHTTPUpstream) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	if u.err != nil {
		return nil, u.err
	}
	return u.resp, nil
}

func (u *syncUpstreamHTTPUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func setupSyncUpstreamModelsRouter(adminSvc service.AdminService, upstream service.HTTPUpstream) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	accountTestSvc := service.NewAccountTestService(
		nil,
		nil,
		nil,
		nil,
		nil,
		upstream,
		&config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		nil,
	)
	handler := NewAccountHandler(adminSvc, nil, nil, nil, nil, nil, nil, accountTestSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/models/sync-upstream", handler.SyncUpstreamModels)
	return router
}

func TestAccountHandlerGetAvailableModels_GrokUsesXAIModels(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       44,
			Name:     "grok-oauth",
			Platform: service.PlatformGrok,
			Type:     service.AccountTypeOAuth,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"model_mapping": map[string]any{
					"z-fixture-alias": "grok-4.3",
					"grok-4.3":        "grok-4.3",
					"a-fixture-alias": "grok-4.3",
				},
			},
		},
	}
	router := setupAvailableModelsRouter(svc)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/44/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 3)
	require.Equal(t, "a-fixture-alias", resp.Data[0].ID)
	require.Equal(t, "grok-4.3", resp.Data[1].ID)
	require.Equal(t, "z-fixture-alias", resp.Data[2].ID)
}

func TestAccountHandlerGetAvailableModels_GrokDefaultsToXAIModelsWithoutMapping(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       45,
			Name:     "grok-oauth-defaults",
			Platform: service.PlatformGrok,
			Type:     service.AccountTypeOAuth,
			Status:   service.StatusActive,
		},
	}
	router := setupAvailableModelsRouter(svc)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/45/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Data)

	ids := make([]string, 0, len(resp.Data))
	for _, model := range resp.Data {
		ids = append(ids, model.ID)
		require.NotContains(t, strings.ToLower(model.ID), "claude")
	}
	require.Contains(t, ids, "grok-4.5")
	require.Contains(t, ids, "grok-build-0.1")
}

func TestAccountHandlerGetAvailableModels_OpenAIOAuthUsesExplicitModelMapping(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       42,
			Name:     "openai-oauth",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeOAuth,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"model_mapping": map[string]any{
					"gpt-5": "gpt-5.1",
				},
			},
		},
	}
	router := setupAvailableModelsRouter(svc)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/42/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	require.Equal(t, "gpt-5", resp.Data[0].ID)
}

func TestAccountHandlerGetAvailableModels_OpenAIOAuthPassthroughFallsBackToDefaults(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       43,
			Name:     "openai-oauth-passthrough",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeOAuth,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"model_mapping": map[string]any{
					"gpt-5": "gpt-5.1",
				},
			},
			Extra: map[string]any{
				"openai_passthrough": true,
			},
		},
	}
	router := setupAvailableModelsRouter(svc)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/43/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Data)
	require.NotEqual(t, "gpt-5", resp.Data[0].ID)
}

func TestAccountHandlerGetAvailableModels_AntigravityMappedModelsHaveDisplayNames(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID: 53, Name: "antigravity-mapped", Platform: service.PlatformAntigravity,
			Type: service.AccountTypeOAuth, Status: service.StatusActive,
			Credentials: map[string]any{"model_mapping": map[string]any{
				"claude-opus-4-8": "claude-opus-4-8", "claude-sonnet-4-6": "claude-sonnet-4-6",
			}},
		},
	}
	router := setupAvailableModelsRouter(svc)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/53/models", nil))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, []string{"claude-opus-4-8", "claude-sonnet-4-6"}, []string{resp.Data[0].ID, resp.Data[1].ID})
	require.Equal(t, []string{"Claude Opus 4.8", "Claude Sonnet 4.6"}, []string{resp.Data[0].DisplayName, resp.Data[1].DisplayName})
}

func TestAccountHandlerGetAvailableModels_AntigravityOAuthUsesDynamicDisplayNames(t *testing.T) {
	type observedRequest struct {
		method        string
		path          string
		authorization string
		body          string
	}
	requests := make(chan observedRequest, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- observedRequest{
			method: r.Method, path: r.URL.Path,
			authorization: r.Header.Get("Authorization"), body: string(body),
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"models":{
			"models/claude-dynamic": {"displayName":"Claude Dynamic Name"},
			"models/gemini-dynamic": {"displayName":"Gemini Dynamic Name"}
		}}`)
	}))
	defer upstream.Close()
	originalBaseURLs, originalBaseURL := antigravity.BaseURLs, antigravity.BaseURL
	antigravity.BaseURLs = []string{upstream.URL}
	antigravity.BaseURL = upstream.URL
	t.Cleanup(func() {
		antigravity.BaseURLs = originalBaseURLs
		antigravity.BaseURL = originalBaseURL
	})

	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID: 54, Name: "antigravity-dynamic", Platform: service.PlatformAntigravity,
			Type: service.AccountTypeOAuth, Status: service.StatusActive,
			Credentials: map[string]any{
				"access_token": "antigravity-access",
				"project_id":   "project-fixture",
				"expires_at":   time.Now().Add(time.Hour).Format(time.RFC3339),
			},
		},
	}
	tokenProvider := service.NewAntigravityTokenProvider(nil, nil, nil)
	gateway := service.NewAntigravityGatewayService(nil, nil, nil, tokenProvider, nil, nil, nil, nil)
	router := setupAvailableModelsRouter(svc, func(handler *AccountHandler) {
		handler.antigravityGateway = gateway
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/54/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var observed observedRequest
	select {
	case observed = <-requests:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for fake Antigravity upstream request")
	}
	require.Equal(t, http.MethodPost, observed.method)
	require.Equal(t, "/v1internal:fetchAvailableModels", observed.path)
	require.Equal(t, "Bearer antigravity-access", observed.authorization)
	require.JSONEq(t, `{"project":"project-fixture"}`, observed.body)
	var resp struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 2)
	require.Equal(t, []string{"claude-dynamic", "gemini-dynamic"}, []string{resp.Data[0].ID, resp.Data[1].ID})
	require.Equal(t, []string{"Claude Dynamic Name", "Gemini Dynamic Name"}, []string{resp.Data[0].DisplayName, resp.Data[1].DisplayName})
}

func TestAccountHandlerGetAvailableModels_AntigravityAPIKeyUsesUpstreamList(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       52,
			Name:     "antigravity-key",
			Platform: service.PlatformAntigravity,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":  "ag-test",
				"base_url": "https://antigravity.example",
			},
		},
	}
	upstream := &upstreamModelsHTTPStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"models":[
			{"name":"models/gemini-3.5-flash-low"},
			{"name":"models/gemini-3.1-pro-low"},
			{"name":"models/gemini-3.5-flash-low"}
		]}`)),
	}}
	router := setupAvailableModelsRouter(svc, func(handler *AccountHandler) {
		handler.httpUpstream = upstream
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/52/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://antigravity.example/antigravity/v1beta/models", upstream.requests[0].URL.String())
	require.Equal(t, "ag-test", upstream.requests[0].Header.Get("x-goog-api-key"))

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, []string{"gemini-3.1-pro-low", "gemini-3.5-flash-low"}, []string{resp.Data[0].ID, resp.Data[1].ID})
}

type upstreamModelsHTTPStub struct {
	requests []*http.Request
	response *http.Response
	err      error
}

func (s *upstreamModelsHTTPStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	s.requests = append(s.requests, req)
	if s.err != nil {
		return nil, s.err
	}
	if s.response == nil {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":[]}`))}, nil
	}
	return s.response, nil
}

func (s *upstreamModelsHTTPStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestAccountHandlerFetchUpstreamModels_OpenAIAPIKeyUsesUpstreamList(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       44,
			Name:     "openai-key",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":  "sk-test",
				"base_url": "https://upstream.example/v1",
			},
		},
	}
	upstream := &upstreamModelsHTTPStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"z-model"},{"id":"a-model"},{"id":"z-model"}]}`)),
	}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/upstream-models", handler.FetchUpstreamModels)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/44/upstream-models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://upstream.example/v1/models", upstream.requests[0].URL.String())
	require.Equal(t, "Bearer sk-test", upstream.requests[0].Header.Get("Authorization"))

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, []string{"a-model", "z-model"}, []string{resp.Data[0].ID, resp.Data[1].ID})
}

func TestAccountHandlerFetchUpstreamModels_GrokAPIKeyUsesGrokModelList(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       45,
			Name:     "grok-key",
			Platform: service.PlatformGrok,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":  "xai-test",
				"base_url": "https://api.x.ai/v1",
			},
		},
	}
	upstream := &upstreamModelsHTTPStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"grok-4.5"},{"id":"grok-code-fast-1"},{"id":"grok-4.5"}]}`)),
	}}
	accountTestSvc := service.NewAccountTestService(
		nil,
		nil,
		nil,
		nil,
		nil,
		upstream,
		&config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		nil,
	)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, accountTestSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/upstream-models", handler.FetchUpstreamModels)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/45/upstream-models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://api.x.ai/v1/models", upstream.requests[0].URL.String())
	require.Equal(t, "Bearer xai-test", upstream.requests[0].Header.Get("Authorization"))

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, []string{"grok-4.5", "grok-code-fast-1"}, []string{resp.Data[0].ID, resp.Data[1].ID})
}

func TestAccountHandlerFetchUpstreamModels_OpenAIFiltersCrossPlatformModels(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       48,
			Name:     "openai-key",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":  "sk-test",
				"base_url": "https://upstream.example",
			},
		},
	}
	upstream := &upstreamModelsHTTPStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"data":[
			{"id":"gpt-5.4"},
			{"id":"claude-sonnet-4-6"},
			{"id":"models/gemini-2.5-pro"},
			{"id":"custom-openai-compatible"}
		]}`)),
	}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/upstream-models", handler.FetchUpstreamModels)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/48/upstream-models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	var ids []string
	for _, model := range resp.Data {
		ids = append(ids, model.ID)
	}
	require.Equal(t, []string{"custom-openai-compatible", "gpt-5.4"}, ids)
}

func TestAccountHandlerFetchUpstreamModels_AnthropicFiltersCrossPlatformModels(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       49,
			Name:     "anthropic-key",
			Platform: service.PlatformAnthropic,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":  "sk-ant-test",
				"base_url": "https://anthropic.example",
			},
		},
	}
	upstream := &upstreamModelsHTTPStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"data":[
			{"id":"claude-sonnet-4-6"},
			{"id":"gpt-5.4"},
			{"id":"gemini-2.5-pro"}
		]}`)),
	}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/upstream-models", handler.FetchUpstreamModels)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/49/upstream-models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	require.Equal(t, "claude-sonnet-4-6", resp.Data[0].ID)
}

func TestAccountHandlerFetchUpstreamModels_GeminiFiltersCrossPlatformModels(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       50,
			Name:     "gemini-key",
			Platform: service.PlatformGemini,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":  "gemini-test",
				"base_url": "https://gemini.example",
			},
		},
	}
	upstream := &upstreamModelsHTTPStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"models":[
			{"name":"models/gemini-2.5-pro"},
			{"name":"claude-sonnet-4-6"},
			{"name":"gpt-5.4"}
		]}`)),
	}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/upstream-models", handler.FetchUpstreamModels)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/50/upstream-models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	require.Equal(t, "gemini-2.5-pro", resp.Data[0].ID)
}

func TestAccountHandlerFetchUpstreamModels_AntigravityAllowsMixedModels(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       51,
			Name:     "antigravity-upstream",
			Platform: service.PlatformAntigravity,
			Type:     service.AccountTypeUpstream,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":  "ag-test",
				"base_url": "https://antigravity.example",
			},
		},
	}
	upstream := &upstreamModelsHTTPStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"data":[
			{"id":"claude-sonnet-4-6"},
			{"id":"models/gemini-2.5-pro"},
			{"id":"gpt-oss-120b-medium"}
		]}`)),
	}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/upstream-models", handler.FetchUpstreamModels)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/51/upstream-models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	var ids []string
	for _, model := range resp.Data {
		ids = append(ids, model.ID)
	}
	require.Equal(t, []string{"claude-sonnet-4-6", "gemini-2.5-pro", "gpt-oss-120b-medium"}, ids)
}

func TestAccountHandlerFetchUpstreamModels_OpenAISetupTokenUsesAccessToken(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       47,
			Name:     "openai-setup-token",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeSetupToken,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"access_token": "oa-token",
			},
		},
	}
	upstream := &upstreamModelsHTTPStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"gpt-setup"}]}`)),
	}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/upstream-models", handler.FetchUpstreamModels)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/47/upstream-models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://api.openai.com/v1/models", upstream.requests[0].URL.String())
	require.Equal(t, "Bearer oa-token", upstream.requests[0].Header.Get("Authorization"))
}

func TestAccountHandlerFetchUpstreamModels_OpenAIPassthroughRejected(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       45,
			Name:     "openai-key-passthrough",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key": "sk-test",
			},
			Extra: map[string]any{"openai_passthrough": true},
		},
	}
	upstream := &upstreamModelsHTTPStub{}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/upstream-models", handler.FetchUpstreamModels)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/45/upstream-models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Empty(t, upstream.requests)
}

type upstreamModelsTokenCacheStub struct{}

func (s *upstreamModelsTokenCacheStub) GetAccessToken(context.Context, string) (string, error) {
	return "", errors.New("cache miss")
}

func (s *upstreamModelsTokenCacheStub) SetAccessToken(context.Context, string, string, time.Duration) error {
	return nil
}

func (s *upstreamModelsTokenCacheStub) DeleteAccessToken(context.Context, string) error { return nil }

func (s *upstreamModelsTokenCacheStub) AcquireRefreshLock(context.Context, string, time.Duration) (bool, error) {
	return false, nil
}

func (s *upstreamModelsTokenCacheStub) ReleaseRefreshLock(context.Context, string) error { return nil }

func TestAccountHandlerFetchUpstreamModels_GeminiCodeAssistUsesFetchAvailableModels(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       46,
			Name:     "gemini-code-assist",
			Platform: service.PlatformGemini,
			Type:     service.AccountTypeOAuth,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"access_token": "ya29.test",
				"project_id":   "cloud-project-123",
				"oauth_type":   "code_assist",
			},
		},
	}
	upstream := &upstreamModelsHTTPStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"models":{"models/gemini-codeassist-b":{},"gemini-codeassist-a":{}}}`)),
	}}
	provider := service.NewGeminiTokenProvider(nil, &upstreamModelsTokenCacheStub{}, nil)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, provider, nil, nil, upstream, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/accounts/:id/upstream-models", handler.FetchUpstreamModels)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/46/upstream-models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, upstream.requests, 1)
	upstreamReq := upstream.requests[0]
	require.Equal(t, http.MethodPost, upstreamReq.Method)
	require.Equal(t, "https://cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels", upstreamReq.URL.String())
	require.Equal(t, "Bearer ya29.test", upstreamReq.Header.Get("Authorization"))
	require.Equal(t, "application/json", upstreamReq.Header.Get("Content-Type"))
	body, err := io.ReadAll(upstreamReq.Body)
	require.NoError(t, err)
	require.JSONEq(t, `{"project":"cloud-project-123"}`, string(body))

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, []string{"gemini-codeassist-a", "gemini-codeassist-b"}, []string{resp.Data[0].ID, resp.Data[1].ID})
}

func TestAccountHandlerSyncUpstreamModels_ConfigErrorReturnsBadRequest(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       44,
			Name:     "openai-apikey-missing-key",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"base_url": "https://openai.example.com/v1",
			},
		},
	}
	router := setupSyncUpstreamModelsRouter(svc, &syncUpstreamHTTPUpstream{})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/44/models/sync-upstream", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "No OpenAI API key is available")
}

func TestAccountHandlerSyncUpstreamModels_UpstreamErrorDoesNotExposeBody(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       45,
			Name:     "openai-apikey-upstream-error",
			Platform: service.PlatformOpenAI,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key":  "openai-key",
				"base_url": "https://openai.example.com/v1",
			},
		},
	}
	upstream := &syncUpstreamHTTPUpstream{resp: &http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":"SECRET_TOKEN should not be exposed"}`)),
	}}
	router := setupSyncUpstreamModelsRouter(svc, upstream)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/45/models/sync-upstream", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Contains(t, rec.Body.String(), "Upstream model list request failed with HTTP 502")
	require.NotContains(t, rec.Body.String(), "SECRET_TOKEN")
}

func TestAccountHandlerGetAvailableModels_TypeSafeOnlyReturnsJev(t *testing.T) {
	for _, credentials := range []map[string]any{
		{"api_key": "ts-secret"},
		{"api_key": "ts-secret", "model_mapping": map[string]any{"jev-latest": "jev-latest"}},
	} {
		svc := &availableModelsAdminService{
			stubAdminService: newStubAdminService(),
			account: service.Account{
				ID:          46,
				Name:        "typesafe",
				Platform:    service.PlatformTypeSafe,
				Type:        service.AccountTypeAPIKey,
				Status:      service.StatusActive,
				Credentials: credentials,
			},
		}
		router := setupAvailableModelsRouter(svc)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/46/models", nil))
		require.Equal(t, http.StatusOK, rec.Code)

		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Len(t, resp.Data, 1)
		require.Equal(t, "jev-latest", resp.Data[0].ID)
	}
}
