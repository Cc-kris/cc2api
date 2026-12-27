package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newGatewayRoutesTestRouter() *gin.Engine {
	return newGatewayRoutesTestRouterForPlatform(service.PlatformOpenAI)
}

func newGatewayRoutesTestRouterForPlatform(platform string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()

	RegisterGatewayRoutes(
		router,
		&handler.Handlers{
			Gateway:       &handler.GatewayHandler{},
			OpenAIGateway: &handler.OpenAIGatewayHandler{},
			AsyncImage:    handler.NewAsyncImageHandler(nil, nil),
		},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			groupID := int64(1)
			c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{
				GroupID: &groupID,
				Group:   &service.Group{Platform: platform},
			})
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1})
			c.Next()
		}),
		nil,
		nil,
		nil,
		nil,
		&config.Config{Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize}},
	)

	return router
}

func TestGatewayRoutesSeedaceUsesVideoOnly(t *testing.T) {
	router := newGatewayRoutesTestRouterForPlatform(service.PlatformSeedace)
	for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		// The generic gateway validates the request body. The empty OpenAI handler
		// would instead return Service Unavailable for missing dependencies.
		require.Equal(t, http.StatusBadRequest, w.Code, path)
		require.Contains(t, w.Body.String(), "Request body is empty", path)
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/video/generations", nil))
	// No video service is configured here, but the Seedace handler is reached.
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "Seedace video service is unavailable")
}

func TestGatewayRoutesGrokStandaloneSearch(t *testing.T) {
	for _, platform := range []string{service.PlatformGrok, service.PlatformOpenAI, service.PlatformSeedace} {
		router := newGatewayRoutesTestRouterForPlatform(platform)
		for _, path := range []string{"/v1/x_search", "/v1/web_search", "/x_search"} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(w, req)
			if platform == service.PlatformGrok {
				require.Equal(t, http.StatusBadRequest, w.Code, path)
				require.Contains(t, w.Body.String(), "query is required")
			} else {
				require.Equal(t, http.StatusNotFound, w.Code, path)
			}
		}
	}
}

func TestAdminLegacyXSearchPriceRoutesAreRemoved(t *testing.T) {
	router := gin.New()
	registerSettingsRoutes(router.Group("/api/v1/admin"), &handler.Handlers{
		Admin: &handler.AdminHandlers{Setting: &admin.SettingHandler{}},
	}, nil)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/admin/settings/x-search-price", nil))
		require.Equal(t, http.StatusNotFound, w.Code)
	}
}

func TestGatewayRoutesOpenAICountTokensUsesMessagesDispatchGuard(t *testing.T) {
	router := newGatewayRoutesTestRouterForPlatform(service.PlatformOpenAI)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil))
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), "This group does not allow /v1/messages dispatch")
}

func TestGatewayRoutesGrokCountTokensEstimatesLocally(t *testing.T) {
	router := newGatewayRoutesTestRouterForPlatform(service.PlatformGrok)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"grok-4","messages":[{"role":"user","content":"hello world"}]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"input_tokens":`)
}

// V07-AC145: the OpenAI Messages count_tokens path must reach the OpenAI
// bridge handler (the Messages-dispatch guard is unique to it), not 404.
func TestGatewayRoutesOpenAICountTokensPathIsRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouterForPlatform(service.PlatformOpenAI)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	require.NotEqual(t, http.StatusNotFound, w.Code)
	require.Contains(t, w.Body.String(), "This group does not allow /v1/messages dispatch")
}

// V07-AC145: only OpenAI groups use the Anthropic→Responses input_tokens
// bridge. Other platforms keep their pre-existing routing and never reach the
// OpenAI handler (no Messages-dispatch guard response).
func TestGatewayRoutesMessagesCountTokensOnlyOpenAIUsesBridge(t *testing.T) {
	for _, platform := range []string{service.PlatformAnthropic, service.PlatformSeedace, service.PlatformKimi} {
		router := newGatewayRoutesTestRouterForPlatform(platform)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil))
		require.Equal(t, http.StatusBadRequest, w.Code, "platform=%s body=%s", platform, w.Body.String())
		require.Contains(t, w.Body.String(), "Request body is empty", "platform=%s", platform)
		require.NotContains(t, w.Body.String(), "does not allow /v1/messages dispatch", "platform=%s", platform)
	}
}

func TestGatewayRoutesResponsesInputTokensDispatchIsPlatformGuarded(t *testing.T) {
	// OpenAI-compatible platforms reach the dedicated handler, which reports the
	// missing dependencies in this test router (no services wired).
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformGrok, service.PlatformKimi} {
		router := newGatewayRoutesTestRouterForPlatform(platform)
		for _, path := range []string{
			"/v1/responses/input_tokens",
			"/responses/input_tokens",
			"/backend-api/codex/responses/input_tokens",
		} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gpt-5","input":"hello"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusServiceUnavailable, w.Code, "platform=%s path=%s body=%s", platform, path, w.Body.String())
		}
	}

	// Non-OpenAI platforms must not reach the OpenAI official input_tokens
	// handler; they fall through to their own Responses handler.
	for _, platform := range []string{service.PlatformAnthropic, service.PlatformSeedace} {
		router := newGatewayRoutesTestRouterForPlatform(platform)
		for _, path := range []string{
			"/v1/responses/input_tokens",
			"/responses/input_tokens",
			"/backend-api/codex/responses/input_tokens",
		} {
			req := httptest.NewRequest(http.MethodPost, path, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusBadRequest, w.Code, "platform=%s path=%s body=%s", platform, path, w.Body.String())
			require.Contains(t, w.Body.String(), "Request body is empty", "platform=%s path=%s", platform, path)
		}
	}
}

func TestGatewayRoutesOpenAIResponsesCompactPathIsRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouter()

	for _, path := range []string{
		"/v1/responses/compact",
		"/responses/compact",
		"/backend-api/codex/responses",
		"/backend-api/codex/responses/compact",
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gpt-5"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)
		require.NotEqual(t, http.StatusNotFound, w.Code, "path=%s should hit OpenAI responses handler", path)
	}
}

// TestGatewayRoutesResponsesSubpathRejectsNonConformingSubpaths 端到端锁定不变式：
// /responses/*subpath 的子路径会被转发到上游同名端点之后，因此不合规的子路径必须
// 在入口就被拒绝，不得进入调度与转发流程。三个入口（/v1、裸 /responses、
// Codex 直连 /backend-api/codex）行为一致。
func TestGatewayRoutesResponsesSubpathRejectsNonConformingSubpaths(t *testing.T) {
	router := newGatewayRoutesTestRouter()

	longSegment := strings.Repeat("a", 129)
	deepSuffix := strings.Repeat("/a", 9)
	subpaths := []string{
		"/../../x/y",
		"/..%2f..%2fx/y",
		"/%2e%2e/%2e%2e/x",
		"/%2e%2e%2fx",
		`/..\..\x`,
		"/%3fa=b",
		"/x%23frag",
		"/compact%2f..",
		"/x%2f..%2fy",
		"/%00x",
		"//double",
		"/compact//detail",
		"/" + longSegment,
		deepSuffix,
		// 不合规片段放在后面那个 /responses 之前：只看最后一个 /responses 之后的后缀会漏掉这些。
		"/%2e%2e/responses/compact",
		"/x%0d%0a/responses/compact",
		"/%2e%2e/responses/resp_x/cancel",
		"//responses/compact",
	}
	for _, prefix := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses"} {
		for _, subpath := range subpaths {
			path := prefix + subpath
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gpt-5"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusNotFound, w.Code, "path=%s must be rejected at the edge", path)
			require.Contains(t, w.Body.String(), "not_found_error", "path=%s", path)
			require.Contains(t, w.Body.String(), "Unsupported responses subpath", "path=%s", path)
		}
	}
}

// TestGatewayRoutesResponsesSubpathAllowsConformingSubpaths 锁定正向行为：
// compact、compact/detail、{id}/cancel 不被守卫拦截。
func TestGatewayRoutesResponsesSubpathAllowsConformingSubpaths(t *testing.T) {
	router := newGatewayRoutesTestRouter()

	for _, prefix := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses"} {
		// 业务层看到的是解码后的 URL.Path，编码后的 `/` 解码成合规的多段路径时照常放行。
		for _, subpath := range []string{"/compact", "/compact/detail", "/compact%2fdetail", "/resp_abc123/cancel", "/" + strings.Repeat("a", 128), strings.Repeat("/a", 8)} {
			path := prefix + subpath
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gpt-5"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			router.ServeHTTP(w, req)
			require.NotContains(t, w.Body.String(), "Unsupported responses subpath", "path=%s must pass the guard", path)
		}
	}
}

func TestGatewayRoutesOpenAIImagesPathsAreRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouter()

	for _, path := range []string{
		"/v1/images/generations",
		"/v1/images/edits",
		"/images/generations",
		"/images/edits",
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gpt-image-2","prompt":"draw a cat"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)
		require.NotEqual(t, http.StatusNotFound, w.Code, "path=%s should hit OpenAI images handler", path)
	}
}

func TestGatewayRoutesAsyncImagesPathsAreRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouter()
	registered := make(map[string]bool)
	for _, route := range router.Routes() {
		registered[route.Method+" "+route.Path] = true
	}

	for _, route := range []string{
		"POST /v1/images/generations/async",
		"POST /v1/images/edits/async",
		"GET /v1/images/tasks/:task_id",
		"POST /images/generations/async",
		"POST /images/edits/async",
		"GET /images/tasks/:task_id",
	} {
		require.True(t, registered[route], "%s should be registered", route)
	}
}

func TestGatewayRoutesOpenAIVideoCreationPathsAreRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouterForPlatform(service.PlatformOpenAI)
	routes := router.Routes()
	registered := make(map[string]bool, len(routes))
	for _, route := range routes {
		registered[route.Method+" "+route.Path] = true
	}

	require.True(t, registered[http.MethodPost+" /v1/videos"])
	require.True(t, registered[http.MethodPost+" /videos"])

	// 别名必须落到 videoGenerationHandler，而不是 gin 默认 404：
	// 非 Grok 分组会得到平台不支持的业务错误体，据此区分路由是否命中。
	for _, path := range []string{"/v1/videos", "/videos"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"MiniMax-H3","prompt":"a cat"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusNotFound, w.Code, "path=%s", path)
		require.Contains(t, w.Body.String(), "Videos API is not supported for this platform", "path=%s should hit videoGenerationHandler", path)
	}
}

func TestGatewayRoutesGrokVideoLookupAliases(t *testing.T) {
	grok := newGatewayRoutesTestRouterForPlatform(service.PlatformGrok)
	openAI := newGatewayRoutesTestRouterForPlatform(service.PlatformOpenAI)
	for _, path := range []string{
		"/v1/videos/task-1",
		"/v1/videos/task-1/content",
		"/v1/videos/generations/task-1",
		"/v1/videos/edits/task-1/content",
	} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			openAI.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, http.StatusNotFound, w.Code)
			require.Contains(t, w.Body.String(), "Videos API is not supported for this platform")

			w = httptest.NewRecorder()
			grok.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			// The empty Grok handler reaches its dependency check without any upstream request.
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
		})
	}
}

func TestGatewayRoutesCodexModelsPathsAreRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouter()
	routes := router.Routes()
	registered := make(map[string]bool, len(routes))
	for _, route := range routes {
		registered[route.Method+" "+route.Path] = true
	}

	require.True(t, registered[http.MethodGet+" /v1/models"])
	require.True(t, registered[http.MethodGet+" /backend-api/codex/models"])
}

func TestGatewayRoutesRootModelRetrieveIsRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouter()
	registered := make(map[string]bool)
	for _, route := range router.Routes() {
		registered[route.Method+" "+route.Path] = true
	}

	require.True(t, registered[http.MethodGet+" /v1/models/:model"])
	require.True(t, registered[http.MethodGet+" /models/:model"])
}

func TestGatewayRoutesRootModelRetrieveRejectsUnauthenticatedLikeV1(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{
			Gateway:       &handler.GatewayHandler{},
			OpenAIGateway: &handler.OpenAIGatewayHandler{},
			AsyncImage:    handler.NewAsyncImageHandler(nil, nil),
		},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": gin.H{"type": "authentication_error"}})
		}),
		nil,
		nil,
		nil,
		nil,
		&config.Config{Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize}},
	)

	for _, path := range []string{"/v1/models/gpt-4o", "/models/gpt-4o"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusUnauthorized, w.Code, path)
		require.Empty(t, w.Header().Get("ETag"), path)
		require.Contains(t, w.Body.String(), "authentication_error", path)
	}
}

func TestGatewayRoutesGrokVoiceAndCustomVoiceCRUDPathsAreRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouterForPlatform(service.PlatformGrok)
	registered := make(map[string]bool)
	for _, route := range router.Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	for _, route := range []string{
		"POST /v1/tts",
		"POST /v1/stt",
		"POST /v1/custom-voices",
		"GET /v1/custom-voices",
		"GET /v1/custom-voices/:voice_id",
		"PUT /v1/custom-voices/:voice_id",
		"PATCH /v1/custom-voices/:voice_id",
		"DELETE /v1/custom-voices/:voice_id",
		"GET /v1/custom-voices/:voice_id/audio",
		"POST /v1/custom-voices/:voice_id/audio",
		"GET /v1/realtime",
		"POST /tts",
		"POST /stt",
		"POST /custom-voices",
		"GET /custom-voices",
		"GET /custom-voices/:voice_id",
		"PUT /custom-voices/:voice_id",
		"PATCH /custom-voices/:voice_id",
		"DELETE /custom-voices/:voice_id",
		"GET /custom-voices/:voice_id/audio",
		"POST /custom-voices/:voice_id/audio",
		"GET /realtime",
	} {
		require.True(t, registered[route], "%s should be registered", route)
	}
}

func TestGrokCustomVoiceEndpointUsesRouteTemplateNotRawPath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	var got string
	capture := func(c *gin.Context) {
		got = grokCustomVoiceEndpoint(c)
		c.Status(http.StatusOK)
	}
	router.GET("/v1/custom-voices/:voice_id/audio", capture)
	router.POST("/v1/custom-voices/:voice_id/audio", capture)
	router.GET("/v1/custom-voices/:voice_id", capture)

	for _, tc := range []struct {
		method string
		path   string
		want   string
	}{
		{method: http.MethodGet, path: "/v1/custom-voices/voice-123", want: "custom-voices/voice-123"},
		{method: http.MethodGet, path: "/v1/custom-voices/voice-123/audio", want: "custom-voices/voice-123/audio"},
		{method: http.MethodPost, path: "/v1/custom-voices/voice-123/audio", want: "custom-voices/voice-123/audio"},
		// A voice literally named "audio" matches /:voice_id, not /:voice_id/audio.
		{method: http.MethodGet, path: "/v1/custom-voices/audio", want: "custom-voices/audio"},
		{method: http.MethodGet, path: "/v1/custom-voices/audio/audio", want: "custom-voices/audio/audio"},
	} {
		got = ""
		req := httptest.NewRequest(tc.method, tc.path, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "path=%s", tc.path)
		require.Equal(t, tc.want, got, "path=%s", tc.path)
	}
}

func TestGatewayRoutesGrokVoiceRejectsNonGrokAndPreservesSeedance(t *testing.T) {
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformSeedace, service.PlatformAnthropic} {
		router := newGatewayRoutesTestRouterForPlatform(platform)
		for _, tc := range []struct {
			method string
			path   string
		}{
			{http.MethodPost, "/v1/tts"},
			{http.MethodPost, "/v1/stt"},
			{http.MethodGet, "/v1/custom-voices"},
			{http.MethodPost, "/v1/custom-voices"},
			{http.MethodGet, "/v1/custom-voices/audio"},
			{http.MethodGet, "/v1/custom-voices/v1/audio"},
			{http.MethodDelete, "/v1/custom-voices/v1"},
			{http.MethodGet, "/v1/realtime"},
			{http.MethodPost, "/tts"},
			{http.MethodPost, "/stt"},
			{http.MethodGet, "/custom-voices"},
			{http.MethodGet, "/realtime"},
		} {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			require.Equal(t, http.StatusNotFound, w.Code, "platform=%s %s %s body=%s", platform, tc.method, tc.path, w.Body.String())
			require.Contains(t, w.Body.String(), "not_found_error")
		}
	}

	// Regression: Seedance video routes remain unaffected.
	seedanceRouter := newGatewayRoutesTestRouterForPlatform(service.PlatformSeedace)
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/v1/video/generations"},
		{http.MethodGet, "/v1/video/generations/task-123"},
	} {
		w := httptest.NewRecorder()
		seedanceRouter.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, http.StatusServiceUnavailable, w.Code, "%s %s", tc.method, tc.path)
		require.Contains(t, w.Body.String(), "Seedace video service is unavailable")
	}
}
