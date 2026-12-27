package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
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
		Gateway:       handler.ProvideGatewayHandler(&service.GatewayService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, cfg, settings, nil),
		OpenAIGateway: &handler.OpenAIGatewayHandler{},
	}, auth, nil, nil, nil, settings, cfg)

	oversized := `{"model":"jev-latest","state":"` + strings.Repeat("a", 200) + `","questions":{"q":{"type":"noul"}}}`
	rec := compositeRouteRequest(router, http.MethodPost, "/v1/systemone", oversized)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
}

func TestSystemOneEndpointIsolationAndCompositeCatalogVsCodexManifest(t *testing.T) {
	t.Run("typesafe group rejects non-systemone endpoints without touching upstream", func(t *testing.T) {
		accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
			compositeRouteAccount(1, compositeTestGroup, service.PlatformTypeSafe, service.AccountTypeAPIKey, "", ""),
		}}}
		router, upstream, _ := compositeRouteRouter(t, service.PlatformTypeSafe, nil, accounts)
		for _, tc := range []struct {
			path string
			body string
		}{
			{"/v1/messages", `{"model":"jev-latest","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`},
			{"/v1/messages/count_tokens", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`},
			{"/v1/chat/completions", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`},
			{"/v1/responses", `{"model":"jev-latest","input":"hi"}`},
		} {
			rec := compositeRouteRequest(router, http.MethodPost, tc.path, tc.body)
			require.Equal(t, http.StatusNotFound, rec.Code, tc.path+": "+rec.Body.String())
			require.Contains(t, rec.Body.String(), "/v1/systemone")
		}
		require.Zero(t, upstream.calls)
	})

	t.Run("composite routed to typesafe rejects non-systemone endpoints", func(t *testing.T) {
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
			{"/v1/responses", `{"model":"jev-latest","input":"hi"}`},
		} {
			rec := compositeRouteRequest(router, http.MethodPost, tc.path, tc.body)
			require.Equal(t, http.StatusNotFound, rec.Code, tc.path+": "+rec.Body.String())
			require.Contains(t, rec.Body.String(), "/v1/systemone")
		}
		require.Zero(t, upstream.calls)
	})

	t.Run("composite /v1/models lists jev-latest dynamically while codex manifest excludes it", func(t *testing.T) {
		routes := &compositeRouteFixture{routes: []service.CompositeModelRoute{
			compositeRouteRow(1, "jev-latest", service.CompositeRouteMatchExact, service.PlatformTypeSafe, "jev-latest"),
			compositeRouteRow(2, "gpt-5.4", service.CompositeRouteMatchExact, service.PlatformOpenAI, "gpt-5.4"),
		}}
		accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
			compositeRouteAccount(10, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
			compositeRouteAccount(11, compositeTestGroup, service.PlatformTypeSafe, service.AccountTypeAPIKey, "", ""),
		}}}
		router, _, _ := compositeRouteRouter(t, service.PlatformComposite, routes, accounts)

		// /v1/models includes jev-latest when composite group can serve typesafe.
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
		}
	})
}
