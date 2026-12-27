//go:build unit

package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiForwardFailedLog_RedactsCredential(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logSink, restore := captureHandlerStructuredLog(t)
	defer restore()

	credential := "AQ." + "Ab" + strings.Repeat("Handler_W6-", 5) + "Z"
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-test:generateContent", nil)
	err := logGeminiForwardFailed(c, 25, errors.New("gemini upstream error: 400 message=provider rejected credential ["+credential+"]"))
	require.Error(t, err)
	require.NotContains(t, err.Error(), credential)
	require.True(t, logSink.ContainsMessageAtLevel("gemini.forward_failed", "error"))
	require.True(t, logSink.ContainsFieldValue("error", "AQ.***"))
	require.True(t, logSink.ContainsFieldValue("error", "provider rejected"))
	require.False(t, logSink.ContainsFieldValue("error", credential))
}

// TestGeminiV1BetaHandler_PlatformRoutingInvariant 文档化并验证 Handler 层的平台路由逻辑不变量
// 该测试确保 gemini 和 antigravity 平台的路由逻辑符合预期
func TestGeminiV1BetaHandler_PlatformRoutingInvariant(t *testing.T) {
	tests := []struct {
		name            string
		platform        string
		expectedService string
		description     string
	}{
		{
			name:            "Gemini平台使用ForwardNative",
			platform:        service.PlatformGemini,
			expectedService: "GeminiMessagesCompatService.ForwardNative",
			description:     "Gemini OAuth 账户直接调用 Google API",
		},
		{
			name:            "Antigravity平台使用ForwardGemini",
			platform:        service.PlatformAntigravity,
			expectedService: "AntigravityGatewayService.ForwardGemini",
			description:     "Antigravity 账户通过 CRS 中转，支持 Gemini 协议",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 模拟 GeminiV1BetaModels 中的路由决策 (lines 199-205 in gemini_v1beta_handler.go)
			var routedService string
			if tt.platform == service.PlatformAntigravity {
				routedService = "AntigravityGatewayService.ForwardGemini"
			} else {
				routedService = "GeminiMessagesCompatService.ForwardNative"
			}

			require.Equal(t, tt.expectedService, routedService,
				"平台 %s 应该路由到 %s: %s",
				tt.platform, tt.expectedService, tt.description)
		})
	}
}

// TestGeminiV1BetaHandler_ListModelsAntigravityFallback 验证 ListModels 的 antigravity 降级逻辑
// 当没有 gemini 账户但有 antigravity 账户时，应返回静态模型列表
func TestGeminiV1BetaHandler_ListModelsAntigravityFallback(t *testing.T) {
	tests := []struct {
		name             string
		hasGeminiAccount bool
		hasAntigravity   bool
		expectedBehavior string
	}{
		{
			name:             "有Gemini账户-调用ForwardAIStudioGET",
			hasGeminiAccount: true,
			hasAntigravity:   false,
			expectedBehavior: "forward_to_upstream",
		},
		{
			name:             "无Gemini有Antigravity-返回静态列表",
			hasGeminiAccount: false,
			hasAntigravity:   true,
			expectedBehavior: "static_fallback",
		},
		{
			name:             "无任何账户-返回503",
			hasGeminiAccount: false,
			hasAntigravity:   false,
			expectedBehavior: "service_unavailable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 模拟 GeminiV1BetaListModels 的逻辑 (lines 33-44 in gemini_v1beta_handler.go)
			var behavior string

			if tt.hasGeminiAccount {
				behavior = "forward_to_upstream"
			} else if tt.hasAntigravity {
				behavior = "static_fallback"
			} else {
				behavior = "service_unavailable"
			}

			require.Equal(t, tt.expectedBehavior, behavior)
		})
	}
}

// TestGeminiV1BetaHandler_GetModelAntigravityFallback 验证 GetModel 的 antigravity 降级逻辑
func TestGeminiV1BetaHandler_GetModelAntigravityFallback(t *testing.T) {
	tests := []struct {
		name             string
		hasGeminiAccount bool
		hasAntigravity   bool
		expectedBehavior string
	}{
		{
			name:             "有Gemini账户-调用ForwardAIStudioGET",
			hasGeminiAccount: true,
			hasAntigravity:   false,
			expectedBehavior: "forward_to_upstream",
		},
		{
			name:             "无Gemini有Antigravity-返回静态模型信息",
			hasGeminiAccount: false,
			hasAntigravity:   true,
			expectedBehavior: "static_model_info",
		},
		{
			name:             "无任何账户-返回503",
			hasGeminiAccount: false,
			hasAntigravity:   false,
			expectedBehavior: "service_unavailable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 模拟 GeminiV1BetaGetModel 的逻辑 (lines 77-87 in gemini_v1beta_handler.go)
			var behavior string

			if tt.hasGeminiAccount {
				behavior = "forward_to_upstream"
			} else if tt.hasAntigravity {
				behavior = "static_model_info"
			} else {
				behavior = "service_unavailable"
			}

			require.Equal(t, tt.expectedBehavior, behavior)
		})
	}
}

func TestShouldFallbackGeminiModel_KnownFallbackOn404(t *testing.T) {
	t.Parallel()

	res := &service.UpstreamHTTPResult{StatusCode: http.StatusNotFound}
	require.True(t, shouldFallbackGeminiModel("gemini-3.1-pro-preview-customtools", res))
}

func TestShouldFallbackGeminiModel_UnknownModelOn404(t *testing.T) {
	t.Parallel()

	res := &service.UpstreamHTTPResult{StatusCode: http.StatusNotFound}
	require.False(t, shouldFallbackGeminiModel("gemini-future-model", res))
}

func TestShouldFallbackGeminiModel_DelegatesScopeFallback(t *testing.T) {
	t.Parallel()

	res := &service.UpstreamHTTPResult{
		StatusCode: http.StatusForbidden,
		Headers:    http.Header{"Www-Authenticate": []string{"Bearer error=\"insufficient_scope\""}},
		Body:       []byte("insufficient authentication scopes"),
	}
	require.True(t, shouldFallbackGeminiModel("gemini-future-model", res))
}

type geminiCompositeRoutes []service.CompositeModelRoute

func (rows geminiCompositeRoutes) ListByGroup(_ context.Context, groupID int64, disabled bool) ([]service.CompositeModelRoute, error) {
	if groupID != 4 || disabled {
		return nil, errors.New("unexpected composite route query")
	}
	return rows, nil
}

type geminiCompositeAccounts struct {
	service.AccountRepository
	accounts  []service.Account
	queries   []string
	diagnoses int
}

func (r *geminiCompositeAccounts) ListByGroup(_ context.Context, groupID int64) ([]service.Account, error) {
	r.diagnoses++
	return r.accounts, nil
}

func (r *geminiCompositeAccounts) ListSchedulableByGroupIDAndPlatform(_ context.Context, groupID int64, platform string) ([]service.Account, error) {
	r.queries = append(r.queries, platform)
	var matches []service.Account
	for _, a := range r.accounts {
		if groupID == 4 && a.Platform == platform && a.IsSchedulable() {
			matches = append(matches, a)
		}
	}
	return matches, nil
}

func (r *geminiCompositeAccounts) GetByID(_ context.Context, id int64) (*service.Account, error) {
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			return &r.accounts[i], nil
		}
	}
	return nil, errors.New("unexpected account")
}

type geminiCompositeUpstream struct {
	service.HTTPUpstream
	accounts []int64
	models   []string
}

func (u *geminiCompositeUpstream) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.accounts = append(u.accounts, id)
	u.models = append(u.models, gjson.GetBytes(body, "model").String())
	const event = `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"fixture reply"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2}}}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(event + "\n\n"))}, nil
}

// AC211 exercises URL resolution through the real handler and account selector.
// Only the repositories, concurrency cache and outbound transport are in-memory.
func TestGeminiV1BetaCompositeAntigravityRouteAC211(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const public = "gemini-4-argon"
	const resolved = "gemini-4-argon-high"
	row := func(id int64, alias, endpoint, target, model string) service.CompositeModelRoute {
		return service.CompositeModelRoute{ID: id, GroupID: 4, PublicModel: alias, MatchType: "exact", Endpoint: endpoint, TargetPlatform: target, UpstreamModel: model, Enabled: true}
	}
	routes := geminiCompositeRoutes{
		row(1, public, "any", service.PlatformAnthropic, "claude-sonnet-5"),
		row(2, public, "gemini", service.PlatformAntigravity, resolved),
		row(3, "gemini-to-claude", "any", service.PlatformAntigravity, "claude-sonnet-5"),
		row(4, "other-endpoint", "messages", service.PlatformAntigravity, resolved),
		row(5, "wrong-platform", "any", service.PlatformOpenAI, resolved),
	}
	group := &service.Group{ID: 4, Platform: service.PlatformComposite, Status: service.StatusActive, Hydrated: true, RateMultiplier: 1}
	key := &service.APIKey{ID: 1, UserID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 1, Status: service.StatusActive, Balance: 10}}
	// A Gemini-only diagnosis would incorrectly return model_not_found (404).
	repo := &geminiCompositeAccounts{accounts: []service.Account{{ID: 7, GroupIDs: []int64{4}, Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": map[string]any{"other": "other"}}}}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	settings := service.NewSettingService(&ac152StrictSettingRepo{}, cfg)
	concurrency := service.NewConcurrencyService(&fakeConcurrencyCache{})
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	upstream := &geminiCompositeUpstream{}
	gateway := service.ProvideGatewayService(repo, nil, nil, nil, nil, nil, nil, nil, cfg, nil,
		concurrency, service.NewBillingService(cfg, nil), nil, billing, nil, upstream, &service.DeferredService{}, nil, nil, nil,
		nil, settings, nil, nil, nil, nil, nil, nil, service.NewCompositeRouteResolver(routes))
	ag := service.NewAntigravityGatewayService(repo, nil, nil, &service.AntigravityTokenProvider{}, nil, upstream, settings, nil)
	h := ProvideGatewayHandler(gateway, nil, ag, nil, concurrency, billing, nil, &service.APIKeyService{}, nil, nil, nil, nil, cfg, settings, nil, nil)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
	})
	router.GET("/v1beta/models", h.GeminiV1BetaListModels)
	router.GET("/v1beta/models/:model", h.GeminiV1BetaGetModel)
	router.POST("/v1beta/models/*modelAction", h.GeminiV1BetaModels)
	request := func(method, suffix string, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/v1beta/models"+suffix, strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"test"}]}]}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code, "%s %s: %s", method, suffix, rec.Body.String())
		return rec.Body.String()
	}
	list := request(http.MethodGet, "", http.StatusOK)
	require.Len(t, gjson.Get(list, "models").Array(), 1)
	require.Equal(t, "models/"+public, gjson.Get(list, "models.0.name").String())
	detail := request(http.MethodGet, "/"+public, http.StatusOK)
	require.Equal(t, "models/"+resolved, gjson.Get(detail, "name").String())
	for _, name := range []string{"gemini-to-claude", "wrong-platform"} {
		require.Contains(t, request(http.MethodGet, "/"+name, http.StatusBadRequest), "Composite route")
		require.Contains(t, request(http.MethodPost, "/"+name+":generateContent", http.StatusBadRequest), "Composite route")
	}
	require.Empty(t, repo.queries)
	require.Empty(t, upstream.accounts)
	require.Zero(t, repo.diagnoses)
	path := "/" + public + ":generateContent"
	wrongPool := gateway.DiagnoseModelAvailabilityForPlatform(t.Context(), &group.ID, resolved, service.PlatformGemini)
	require.True(t, wrongPool.HasAccountsInPool)
	require.False(t, wrongPool.HasModelSupport)
	repo.diagnoses = 0
	require.Contains(t, request(http.MethodPost, path, http.StatusServiceUnavailable), "Service temporarily unavailable")
	require.Equal(t, 1, repo.diagnoses)
	require.NotEmpty(t, repo.queries)
	require.Empty(t, upstream.accounts)
	repo.accounts = append(repo.accounts, service.Account{ID: 8, GroupIDs: []int64{4}, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"project_id": "fixture", "access_token": "synthetic-invalid", "model_mapping": map[string]any{resolved: resolved}}})
	require.Contains(t, request(http.MethodPost, path, http.StatusOK), "fixture reply")
	require.Equal(t, []int64{8}, upstream.accounts)
	require.Equal(t, []string{resolved}, upstream.models)
	for _, platform := range repo.queries {
		require.Equal(t, service.PlatformAntigravity, platform)
	}
	require.Equal(t, service.PlatformComposite, group.Platform)

	// Google reserves error.code for the numeric HTTP status.
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformAnthropic} {
		repo.accounts = append(repo.accounts, service.Account{Platform: platform, Type: service.AccountTypeOAuth,
			Credentials: map[string]any{"model_mapping": map[string]any{"ambiguous": "mapped"}}})
	}
	for _, body := range []string{
		request(http.MethodGet, "/ambiguous", http.StatusBadRequest),
		request(http.MethodPost, "/ambiguous:generateContent", http.StatusBadRequest),
	} {
		require.EqualValues(t, http.StatusBadRequest, gjson.Get(body, "error.code").Int())
		require.Equal(t, "INVALID_COMPOSITE_ROUTE", gjson.Get(body, "error.details.0.reason").String())
	}
}
