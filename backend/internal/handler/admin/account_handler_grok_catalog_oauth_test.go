package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// The model and token upstreams are both in-process fixtures. The actual
// refresh provider must rotate credentials before the handler reads the catalog.
func TestAccountHandlerGrokCatalogOAuthRefreshUsesDestinationScopedHeaders(t *testing.T) {
	const path = "/api/v1/admin/accounts/25"
	const oldAccess, oldRefresh = "fixture-old-catalog-access", "fixture-old-catalog-refresh"
	const newAccess, newRefresh = "fixture-new-catalog-access", "fixture-new-catalog-refresh"
	const sub, email, clientID = "fixture-catalog-subject", "fixture-catalog@example.invalid", "fixture-oauth-client"
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name, base, displayEndpoint string
		trustedCLI                  bool
	}{
		{"trusted_cli", "https://cli-chat-proxy.grok.com/v1", "https://cli-chat-proxy.grok.com/v1/models", true},
		{"custom_relay", "https://catalog-relay.invalid/openai/v1", "https://catalog-relay.invalid", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initial := &service.Account{
				ID: 25, Name: "fixture", Platform: service.PlatformGrok, Type: service.AccountTypeOAuth, Status: service.StatusActive,
				Credentials: map[string]any{
					"access_token": oldAccess, "refresh_token": oldRefresh, "client_id": clientID,
					"expires_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
					"base_url":   tc.base, "sub": sub, "email": email,
					"model_mapping": map[string]any{"friendly": "grok-4.7"},
				},
				Extra: map[string]any{"unrelated": "preserved"},
			}
			repo := &grokCatalogOAuthRefreshRepo{grokDiagCatalogRepo: &grokDiagCatalogRepo{account: cloneGrokDiagAccount(initial)}}
			refresh := &grokCatalogOAuthRefreshClient{refresh: func(refreshToken, proxyURL, gotClientID string) *xai.TokenResponse {
				require.Equal(t, oldRefresh, refreshToken)
				require.Empty(t, proxyURL)
				require.Equal(t, clientID, gotClientID)
				return &xai.TokenResponse{AccessToken: newAccess, RefreshToken: newRefresh, ExpiresIn: 21600}
			}}
			oauth := service.NewGrokOAuthService(nil, refresh)
			t.Cleanup(oauth.Stop)
			provider := service.NewGrokTokenProvider(repo, nil)
			provider.SetRefreshAPI(service.NewOAuthRefreshAPI(repo, nil), service.NewGrokTokenRefresher(oauth))
			modelUpstream := &grokDiagHandlerUpstream{responses: []*http.Response{{
				StatusCode: http.StatusOK,
				Body: io.NopCloser(strings.NewReader(`{"data":[{"model":"grok-4.7","id":"display-name"},` +
					`{"id":"` + oldAccess + `"},{"id":"mirror-` + newAccess + `"}]}`)),
			}}}
			h := &AccountHandler{
				adminService: &grokDiagRepoAdmin{stubAdminService: newStubAdminService(), repo: repo.grokDiagCatalogRepo},
				accountTestService: service.NewAccountTestService(repo, nil, nil, provider, nil, modelUpstream,
					&config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}}, nil),
			}
			router := gin.New()
			router.POST("/api/v1/admin/accounts/:id/models/sync-upstream", h.SyncUpstreamModels)
			router.GET("/api/v1/admin/accounts/:id", h.GetByID)
			request := func(method, target string) string {
				t.Helper()
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(method, target, nil).WithContext(t.Context()))
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				for _, token := range []string{oldAccess, oldRefresh, newAccess, newRefresh} {
					require.NotContains(t, rec.Body.String(), token)
				}
				return rec.Body.String()
			}

			body := request(http.MethodPost, path+"/models/sync-upstream")
			var synced struct {
				Data service.UpstreamModelCatalog `json:"data"`
			}
			require.NoError(t, json.Unmarshal([]byte(body), &synced))
			require.Equal(t, []string{"grok-4.7"}, synced.Data.Models)
			require.Equal(t, "upstream", synced.Data.DiscoverySource)
			diag := grokDiagResponseObject(t, body)
			require.Equal(t, "fresh", diag["state"])
			require.Equal(t, tc.displayEndpoint, diag["endpoint"], "custom paths are private even when used on the outgoing request")
			require.Equal(t, []any{"grok-4.7"}, diag["models"])
			require.Equal(t, "listed", grokDiagMappingsByRequested(t, diag["mappings"].([]any))["friendly"]["status"])
			require.Equal(t, diag, grokDiagResponseObject(t, request(http.MethodGet, path)))

			require.Equal(t, 1, refresh.calls, "the diagnostics reread must not refresh OAuth credentials")
			require.Equal(t, 1, repo.credentialWrites)
			require.Len(t, modelUpstream.requests, 1, "the diagnostics reread must not fetch the catalog")
			req := modelUpstream.requests[0]
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, tc.base+"/models", req.URL.String())
			require.Equal(t, "Bearer "+newAccess, req.Header.Get("Authorization"))
			require.True(t, service.HTTPUpstreamRedirectsDisabled(req.Context()))
			if tc.trustedCLI {
				require.Equal(t, xai.ResolveCLIVersion(), req.Header.Get("X-Grok-Client-Version"))
				require.Equal(t, xai.CLIClientIdentifier, req.Header.Get("X-Grok-Client-Identifier"))
				require.Equal(t, xai.CLIClientMode, req.Header.Get("X-Grok-Client-Mode"))
				require.Equal(t, sub, req.Header.Get("X-UserID"))
				require.Equal(t, email, req.Header.Get("X-Email"))
			} else {
				for _, header := range []string{"X-Grok-Client-Version", "X-Grok-Client-Identifier", "X-Grok-Client-Mode", "X-UserID", "X-Email"} {
					require.Empty(t, req.Header.Get(header), header)
				}
			}
			stored, err := repo.GetByID(t.Context(), initial.ID)
			require.NoError(t, err)
			require.Equal(t, newAccess, stored.GetCredential("access_token"))
			require.Equal(t, newRefresh, stored.GetCredential("refresh_token"))
			require.Equal(t, "preserved", stored.Extra["unrelated"])
		})
	}
}

type grokCatalogOAuthRefreshClient struct {
	service.GrokOAuthClient
	refresh func(refreshToken, proxyURL, clientID string) *xai.TokenResponse
	calls   int
}

func (c *grokCatalogOAuthRefreshClient) RefreshToken(_ context.Context, refreshToken, proxyURL, clientID string) (*xai.TokenResponse, error) {
	c.calls++
	return c.refresh(refreshToken, proxyURL, clientID), nil
}

type grokCatalogOAuthRefreshRepo struct {
	*grokDiagCatalogRepo
	credentialWrites int
}

func (r *grokCatalogOAuthRefreshRepo) UpdateGrokOAuthCredentialsIfUnchanged(_ context.Context, id int64, expected map[string]any, proxyID *int64, next map[string]any) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account.ID != id || !reflect.DeepEqual(r.account.ProxyID, proxyID) || !reflect.DeepEqual(r.account.Credentials, expected) {
		return false, nil
	}
	updated := cloneGrokDiagAccount(r.account)
	updated.Credentials = next
	r.account = cloneGrokDiagAccount(updated)
	r.credentialWrites++
	return true, nil
}
