package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSystemOneRouteAppliesTextBodyLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		RunMode: config.RunModeSimple,
		Gateway: config.GatewayConfig{
			MaxBodySize:     1 << 20, // 1 MiB generic limit
			TextMaxBodySize: 128,     // 128 B text limit
		},
	}
	settings := service.NewSettingService(&compositeSettingRepo{}, cfg)
	group := &service.Group{ID: compositeTestGroup, Platform: service.PlatformTypeSafe, Status: service.StatusActive, Hydrated: true, RateMultiplier: 1}
	auth := servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
		c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{
			ID: 1, UserID: 1, GroupID: &group.ID, Group: group,
			User: &service.User{ID: 1, Status: service.StatusActive, Balance: 10},
		})
		c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1, Concurrency: 1})
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
		c.Next()
	})

	router := gin.New()
	RegisterGatewayRoutes(router, &handler.Handlers{
		Gateway:       handler.ProvideGatewayHandler(&service.GatewayService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, cfg, settings, nil, nil),
		OpenAIGateway: &handler.OpenAIGatewayHandler{},
	}, auth, nil, nil, nil, settings, cfg)

	oversized := `{"model":"jev-latest","state":"` + strings.Repeat("a", 200) + `","questions":{"q":{"type":"noul"}}}`
	rec := compositeRouteRequest(router, http.MethodPost, "/v1/systemone", oversized)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
}

func TestSystemOneEndpointIsolationAndCompositeCatalogVsCodexManifest(t *testing.T) {
	t.Run("typesafe group rejects non-systemone endpoints including forced platforms and ws without touching upstream", func(t *testing.T) {
		accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
			compositeRouteAccount(1, compositeTestGroup, service.PlatformTypeSafe, service.AccountTypeAPIKey, "", ""),
		}}}
		router, upstream, _ := compositeRouteRouter(t, service.PlatformTypeSafe, nil, accounts)
		for _, tc := range []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodPost, "/v1/messages", `{"model":"jev-latest","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`},
			{http.MethodPost, "/v1/messages/count_tokens", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`},
			{http.MethodPost, "/v1/chat/completions", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`},
			{http.MethodPost, "/chat/completions", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`},
			{http.MethodPost, "/v1/responses", `{"model":"jev-latest","input":"hi"}`},
			{http.MethodPost, "/responses", `{"model":"jev-latest","input":"hi"}`},
			{http.MethodPost, "/v1/responses/input_tokens", `{"model":"jev-latest","input":"hi"}`},
			{http.MethodPost, "/backend-api/codex/responses", `{"model":"jev-latest","input":"hi"}`},
			{http.MethodPost, "/v1/embeddings", `{"model":"jev-latest","input":"hi"}`},
			{http.MethodPost, "/antigravity/v1/messages", `{"model":"claude-sonnet-4-6","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`},
			{http.MethodPost, "/antigravity/v1/messages/count_tokens", `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}]}`},
			{http.MethodGet, "/antigravity/models", ""},
			{http.MethodGet, "/antigravity/v1/models", ""},
		} {
			rec := compositeRouteRequest(router, tc.method, tc.path, tc.body)
			require.Equal(t, http.StatusNotFound, rec.Code, tc.path+": "+rec.Body.String())
			if tc.path != "/v1/embeddings" {
				require.Contains(t, rec.Body.String(), "/v1/systemone", tc.path)
			}
		}

		// WebSocket ingress must reject direct TypeSafe groups with HTTP 404 before upgrading.
		for _, wsPath := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses"} {
			client, finished := compositePipeClient(t, router)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			conn, resp, err := websocket.Dial(ctx, "ws://route-test.invalid"+wsPath, &websocket.DialOptions{HTTPClient: client})
			cancel()
			if conn != nil {
				_ = conn.CloseNow()
			}
			require.Error(t, err, wsPath)
			require.NotNil(t, resp, wsPath)
			require.Equal(t, http.StatusNotFound, resp.StatusCode, wsPath)
			<-finished
		}
		require.Zero(t, upstream.calls.Load())
	})

	t.Run("composite routed to typesafe rejects non-systemone endpoints including responses ws and input_tokens", func(t *testing.T) {
		routes := &compositeRouteFixture{routes: []service.CompositeModelRoute{
			compositeRouteRow(1, "jev-latest", service.CompositeRouteMatchExact, service.PlatformTypeSafe, "jev-latest"),
		}}
		accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
			compositeRouteAccount(2, compositeTestGroup, service.PlatformTypeSafe, service.AccountTypeAPIKey, "", ""),
		}}}
		router, upstream, _ := compositeRouteRouter(t, service.PlatformComposite, routes, accounts)
		for _, tc := range []struct {
			path string
			body string
		}{
			{"/v1/messages", `{"model":"jev-latest","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`},
			{"/v1/messages/count_tokens", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`},
			{"/v1/chat/completions", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`},
			{"/chat/completions", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`},
			{"/v1/responses", `{"model":"jev-latest","input":"hi"}`},
			{"/responses", `{"model":"jev-latest","input":"hi"}`},
			{"/v1/responses/input_tokens", `{"model":"jev-latest","input":"hi"}`},
			{"/backend-api/codex/responses", `{"model":"jev-latest","input":"hi"}`},
			{"/v1/embeddings", `{"model":"jev-latest","input":"hi"}`},
		} {
			rec := compositeRouteRequest(router, http.MethodPost, tc.path, tc.body)
			require.Equal(t, http.StatusNotFound, rec.Code, tc.path+": "+rec.Body.String())
			require.Contains(t, rec.Body.String(), "/v1/systemone", tc.path)
		}

		// Composite routed to TypeSafe over /v1/responses WebSocket must emit a 404 error frame and close.
		client, finished := compositePipeClient(t, router)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, "ws://route-test.invalid/v1/responses", &websocket.DialOptions{HTTPClient: client})
		require.NoError(t, err)
		defer func() { _ = conn.CloseNow() }()
		require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"jev-latest","input":"hi"}`)))
		_, frame, err := conn.Read(ctx)
		require.NoError(t, err)
		require.EqualValues(t, http.StatusNotFound, gjson.GetBytes(frame, "status").Int(), string(frame))
		require.Equal(t, "invalid_request_error", gjson.GetBytes(frame, "error.type").String(), string(frame))
		require.Contains(t, string(frame), "/v1/systemone")
		_, _, err = conn.Read(ctx)
		require.Equal(t, websocket.StatusPolicyViolation, websocket.CloseStatus(err))
		<-finished
		require.Zero(t, upstream.calls.Load())
	})

	t.Run("composite /v1/models lists jev-latest only with servable typesafe account while codex manifest excludes it", func(t *testing.T) {
		routes := &compositeRouteFixture{routes: []service.CompositeModelRoute{
			compositeRouteRow(1, "jev-latest", service.CompositeRouteMatchExact, service.PlatformTypeSafe, "jev-latest"),
			compositeRouteRow(2, "judge-alias", service.CompositeRouteMatchExact, service.PlatformTypeSafe, "jev-latest"),
			compositeRouteRow(3, "gpt-5.4", service.CompositeRouteMatchExact, service.PlatformOpenAI, "gpt-5.4"),
		}}

		// Without servable TypeSafe accounts, even explicit TypeSafe exact routes are excluded from /v1/models.
		noTSAccounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
			compositeRouteAccount(10, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
		}}}
		noTSRouter, _, _ := compositeRouteRouter(t, service.PlatformComposite, routes, noTSAccounts)
		noTSRec := httptest.NewRecorder()
		noTSRouter.ServeHTTP(noTSRec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
		require.Equal(t, http.StatusOK, noTSRec.Code, noTSRec.Body.String())
		var noTSResp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(noTSRec.Body.Bytes(), &noTSResp))
		noTSIDs := make([]string, 0, len(noTSResp.Data))
		for _, item := range noTSResp.Data {
			noTSIDs = append(noTSIDs, item.ID)
		}
		require.Contains(t, noTSIDs, "gpt-5.4")
		require.NotContains(t, noTSIDs, "jev-latest")
		require.NotContains(t, noTSIDs, "judge-alias")

		accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
			compositeRouteAccount(10, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
			compositeRouteAccount(11, compositeTestGroup, service.PlatformTypeSafe, service.AccountTypeAPIKey, "", ""),
		}}}
		router, _, _ := compositeRouteRouter(t, service.PlatformComposite, routes, accounts)

		// /v1/models includes jev-latest and TypeSafe alias when composite group can serve typesafe.
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var listResp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listResp))
		ids := make([]string, 0, len(listResp.Data))
		for _, item := range listResp.Data {
			ids = append(ids, item.ID)
		}
		require.Contains(t, ids, "jev-latest")
		require.Contains(t, ids, "judge-alias")
		require.Contains(t, ids, "gpt-5.4")

		// Codex manifest (/v1/models?client_version=... and /backend-api/codex/models) must exclude jev-latest.
		for _, path := range []string{"/v1/models?client_version=0.147.0", "/backend-api/codex/models?client_version=0.147.0"} {
			rec = httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, http.StatusOK, rec.Code, path+": "+rec.Body.String())
			var manifest struct {
				Models []struct {
					Slug string `json:"slug"`
				} `json:"models"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &manifest))
			slugs := make([]string, 0, len(manifest.Models))
			for _, m := range manifest.Models {
				slugs = append(slugs, m.Slug)
			}
			require.Contains(t, slugs, "gpt-5.4", path)
			require.NotContains(t, slugs, "jev-latest", path)
			require.NotContains(t, slugs, "judge-alias", path)
		}
	})
}
