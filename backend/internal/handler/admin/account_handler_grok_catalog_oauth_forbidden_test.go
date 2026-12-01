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
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Scenario: an expired OAuth catalog sync refreshes its token, then a later
// expired-token sync receives a synthetic 403. The 403 must use the second
// fresh token, touch only the selected account, and keep the prior success.
func TestAccountHandlerGrokCatalogRefreshedTokenThenForbiddenStaysOnSelectedAccount(t *testing.T) {
	const path = "/api/v1/admin/accounts/25"
	const oldAccess, oldRefresh = "fixture-ac69-oauth-old-access", "fixture-ac69-oauth-old-refresh"
	const access1, refresh1 = "fixture-ac69-oauth-access-1", "fixture-ac69-oauth-refresh-1"
	const access2, refresh2 = "fixture-ac69-oauth-access-2", "fixture-ac69-oauth-refresh-2"
	const private = "fixture-ac69-oauth-upstream-body"
	const sub, email, clientID = "fixture-ac69-subject", "fixture-ac69@example.invalid", "fixture-ac69-client"
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name, base string
		trustedCLI bool
	}{
		{"trusted_cli", "https://cli-chat-proxy.grok.com/v1", true},
		{"custom_relay", "https://catalog-relay.invalid/openai/v1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initial := &service.Account{
				ID: 25, Name: "fixture", Platform: service.PlatformGrok, Type: service.AccountTypeOAuth, Status: service.StatusActive,
				Credentials: map[string]any{
					"access_token": oldAccess, "refresh_token": oldRefresh, "client_id": clientID,
					"expires_at": past, "base_url": tc.base, "sub": sub, "email": email,
					"model_mapping": map[string]any{"friendly": "grok-4.7"},
				},
				Extra: map[string]any{"unrelated": "preserved"},
			}
			repo := &grokCatalogOAuthRefreshRepo{grokDiagCatalogRepo: &grokDiagCatalogRepo{account: cloneGrokDiagAccount(initial)}}
			refreshedAccess := []string{}
			refresh := &grokCatalogOAuthRefreshClient{refresh: func(refreshToken, proxyURL, gotClientID string) *xai.TokenResponse {
				require.Empty(t, proxyURL)
				require.Equal(t, clientID, gotClientID)
				if len(refreshedAccess) == 0 {
					require.Equal(t, oldRefresh, refreshToken)
					refreshedAccess = append(refreshedAccess, access1)
					return &xai.TokenResponse{AccessToken: access1, RefreshToken: refresh1, ExpiresIn: 21600}
				}
				require.Equal(t, refresh1, refreshToken, "the second refresh must use the rotated refresh token")
				refreshedAccess = append(refreshedAccess, access2)
				return &xai.TokenResponse{AccessToken: access2, RefreshToken: refresh2, ExpiresIn: 21600}
			}}
			oauth := service.NewGrokOAuthService(nil, refresh)
			t.Cleanup(oauth.Stop)
			provider := service.NewGrokTokenProvider(repo, nil)
			provider.SetRefreshAPI(service.NewOAuthRefreshAPI(repo, nil), service.NewGrokTokenRefresher(oauth))
			modelUpstream := &grokDiagHandlerUpstream{responses: []*http.Response{
				{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"grok-4.7"}]}`))},
				{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"subscription required ` + private + `"}}`))},
			}}
			h := &AccountHandler{
				adminService: &grokDiagRepoAdmin{stubAdminService: newStubAdminService(), repo: repo.grokDiagCatalogRepo},
				accountTestService: service.NewAccountTestService(repo, nil, nil, provider, nil, modelUpstream,
					&config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}}, nil),
			}
			router := gin.New()
			router.POST("/api/v1/admin/accounts/:id/models/sync-upstream", h.SyncUpstreamModels)
			router.GET("/api/v1/admin/accounts/:id", h.GetByID)
			request := func(method, target string, status int) string {
				t.Helper()
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(method, target, nil).WithContext(t.Context()))
				require.Equal(t, status, rec.Code, rec.Body.String())
				for _, secret := range []string{private, oldAccess, oldRefresh, access1, refresh1, access2, refresh2} {
					require.NotContains(t, rec.Body.String(), secret)
				}
				return rec.Body.String()
			}

			// Control: the first expired-token sync refreshes once and stores the success.
			var synced struct {
				Data service.UpstreamModelCatalog `json:"data"`
			}
			require.NoError(t, json.Unmarshal([]byte(request(http.MethodPost, path+"/models/sync-upstream", http.StatusOK)), &synced))
			require.Equal(t, []string{"grok-4.7"}, synced.Data.Models)
			before := grokDiagResponseObject(t, request(http.MethodGet, path, http.StatusOK))
			require.Equal(t, "fresh", before["state"])

			// Second expired token: the synthetic 403 must not refresh again or switch accounts.
			repo.mu.Lock()
			repo.account.Credentials["expires_at"] = past
			repo.mu.Unlock()
			var failure struct {
				Message string `json:"message"`
			}
			body := request(http.MethodPost, path+"/models/sync-upstream", http.StatusBadGateway)
			require.NoError(t, json.Unmarshal([]byte(body), &failure))
			require.Equal(t, "Upstream model list request failed with HTTP 403", failure.Message)

			after := grokDiagResponseObject(t, request(http.MethodGet, path, http.StatusOK))
			require.Equal(t, before["state"], after["state"])
			require.Equal(t, before["models"], after["models"])
			require.Equal(t, before["fetched_at"], after["fetched_at"])
			attempt, ok := after["last_attempt"].(map[string]any)
			require.True(t, ok)
			require.Equal(t, "failed", attempt["status"])
			require.Equal(t, "http_error", attempt["error_code"])

			require.Equal(t, []string{access1, access2}, refreshedAccess)
			require.Equal(t, 2, refresh.calls, "one refresh per expired sync, none on the 403 or the detail reads")
			require.Equal(t, 2, repo.credentialWrites)
			require.Len(t, modelUpstream.requests, 2, "one catalog request per sync, none from detail reads")
			require.Equal(t, "Bearer "+access1, modelUpstream.requests[0].Header.Get("Authorization"))
			got := modelUpstream.requests[1]
			require.Equal(t, http.MethodGet, got.Method)
			require.Equal(t, tc.base+"/models", got.URL.String())
			require.Equal(t, "Bearer "+access2, got.Header.Get("Authorization"), "the 403 request must carry the fresh token")
			require.True(t, service.HTTPUpstreamRedirectsDisabled(got.Context()))
			if tc.trustedCLI {
				require.Equal(t, xai.ResolveCLIVersion(), got.Header.Get("X-Grok-Client-Version"))
				require.Equal(t, xai.CLIClientIdentifier, got.Header.Get("X-Grok-Client-Identifier"))
				require.Equal(t, xai.CLIClientMode, got.Header.Get("X-Grok-Client-Mode"))
				require.Equal(t, sub, got.Header.Get("X-UserID"))
				require.Equal(t, email, got.Header.Get("X-Email"))
			} else {
				for _, header := range []string{"X-Grok-Client-Version", "X-Grok-Client-Identifier", "X-Grok-Client-Mode", "X-UserID", "X-Email"} {
					require.Empty(t, got.Header.Get(header), header)
				}
			}

			stored, err := repo.GetByID(t.Context(), initial.ID)
			require.NoError(t, err)
			require.Equal(t, access2, stored.GetCredential("access_token"))
			require.Equal(t, refresh2, stored.GetCredential("refresh_token"))
			require.Equal(t, "preserved", stored.Extra["unrelated"])
			snapshot, ok := stored.Extra["grok_observed_models"].(map[string]any)
			require.True(t, ok)
			require.Equal(t, []any{"grok-4.7"}, snapshot["models"], "the prior success must survive the 403")
			require.Equal(t, before["fetched_at"], snapshot["fetched_at"])
		})
	}
}
