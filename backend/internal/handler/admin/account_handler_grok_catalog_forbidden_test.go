package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Catalog sync addresses one saved account. The inference scheduler's 403
// failover and temporary-unschedule rules must not run on this admin route.
func TestAccountHandlerGrokCatalogForbiddenStaysOnSelectedAccount(t *testing.T) {
	const accountPath = "/api/v1/admin/accounts/25"
	const access = "fixture-ac69-catalog-access"
	const refresh = "fixture-ac69-catalog-refresh"
	const private = "fixture-ac69-upstream-body"
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ name, body string }{
		{"content_policy", `{"error":{"code":"content_policy_violation","message":"` + private + `"}}`},
		{"entitlement", `{"error":{"message":"subscription required ` + private + `"}}`},
		{"explicit_rule_match", `{"error":{"message":"custom cooldown marker ` + private + `"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initial := grokDiagDetailAccount(t)
			initial.Schedulable = true
			initial.Credentials["access_token"] = access
			initial.Credentials["refresh_token"] = refresh
			initial.Credentials["expires_at"] = time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
			initial.Credentials["temp_unschedulable_enabled"] = true
			initial.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
				"error_code": float64(http.StatusForbidden), "keywords": []any{"custom cooldown marker"}, "duration_minutes": float64(7),
			}}
			initial.Extra["unrelated"] = "preserved"
			repo := &grokDiagCatalogRepo{account: cloneGrokDiagAccount(&initial)}
			provider := service.NewGrokTokenProvider(repo, nil)
			upstream := &grokDiagHandlerUpstream{responses: []*http.Response{{
				StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(tc.body)),
			}}}
			h := &AccountHandler{
				adminService:       &grokDiagRepoAdmin{stubAdminService: newStubAdminService(), repo: repo},
				accountTestService: service.NewAccountTestService(repo, nil, nil, provider, nil, upstream, &config.Config{}, nil),
			}
			router := gin.New()
			router.POST("/api/v1/admin/accounts/:id/models/sync-upstream", h.SyncUpstreamModels)
			router.GET("/api/v1/admin/accounts/:id", h.GetByID)
			request := func(method, path string, status int) string {
				t.Helper()
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil))
				require.Equal(t, status, rec.Code, rec.Body.String())
				for _, secret := range []string{private, access, refresh} {
					require.NotContains(t, rec.Body.String(), secret)
				}
				return rec.Body.String()
			}
			before := grokDiagResponseObject(t, request(http.MethodGet, accountPath, http.StatusOK))
			require.Equal(t, "fresh", before["state"])
			var failure struct {
				Message string `json:"message"`
			}
			body := request(http.MethodPost, accountPath+"/models/sync-upstream", http.StatusBadGateway)
			require.NoError(t, json.Unmarshal([]byte(body), &failure))
			require.Equal(t, "Upstream model list request failed with HTTP 403", failure.Message)

			after := grokDiagResponseObject(t, request(http.MethodGet, accountPath, http.StatusOK))
			require.Equal(t, before["state"], after["state"])
			require.Equal(t, before["models"], after["models"])
			require.Equal(t, before["fetched_at"], after["fetched_at"])
			attempt, ok := after["last_attempt"].(map[string]any)
			require.True(t, ok)
			require.Equal(t, "failed", attempt["status"])
			require.Equal(t, "http_error", attempt["error_code"])

			stored, err := repo.GetByID(t.Context(), initial.ID)
			require.NoError(t, err)
			stored.Extra[service.GrokObservedModelsExtraKey] = initial.Extra[service.GrokObservedModelsExtraKey]
			require.Equal(t, cloneGrokDiagAccount(&initial), stored, "only the catalog attempt may change")
			require.Len(t, upstream.requests, 1, "one request to the selected account, and no upstream work on detail reads")
			got := upstream.requests[0]
			require.Equal(t, http.MethodGet, got.Method)
			require.Equal(t, "https://cli-chat-proxy.grok.com/v1/models", got.URL.String())
			require.Equal(t, "Bearer "+access, got.Header.Get("Authorization"))
			require.True(t, service.HTTPUpstreamRedirectsDisabled(got.Context()))
		})
	}
}
