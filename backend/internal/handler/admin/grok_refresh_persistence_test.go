//go:build unit

package admin

// AC79 (V06 T33) refresh-persistence regression at the real handler boundary.
//
// The page evidence in .v06-ac79 fed the browser a pre-baked upgraded account,
// so it could not prove the admin Refresh route writes the rotated tier back
// into credentials.subscription_tier (the field the list badge reads).
// These tests drive the actual handlers with the real GrokOAuthService and an
// in-process fake OAuth client (no network, no provider), capture exactly what
// UpdateAccount is asked to persist, and assert that the persisted tier, the
// usage API derivation, and the free-gate evidence agree.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func ac79AdminJWT(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

type ac79AdminOAuthClient struct {
	resp  *xai.TokenResponse
	calls int
}

func (c *ac79AdminOAuthClient) ExchangeCode(context.Context, string, string, string, string, string) (*xai.TokenResponse, error) {
	return nil, nil
}

func (c *ac79AdminOAuthClient) RefreshToken(context.Context, string, string, string) (*xai.TokenResponse, error) {
	c.calls++
	return c.resp, nil
}

func (c *ac79AdminOAuthClient) ConvertSSOToBuild(context.Context, string, string) (*xai.TokenResponse, error) {
	return nil, nil
}

type ac79RefreshAdminStub struct {
	*stubAdminService
	account *service.Account
	updates int
	updated map[string]any
}

func (s *ac79RefreshAdminStub) GetAccount(context.Context, int64) (*service.Account, error) {
	return s.account, nil
}

func (s *ac79RefreshAdminStub) UpdateAccount(_ context.Context, _ int64, input *service.UpdateAccountInput) (*service.Account, error) {
	s.updates++
	s.updated = input.Credentials
	updated := *s.account
	updated.Credentials = input.Credentials
	return &updated, nil
}

func ac79StoredGrokAccount() *service.Account {
	return &service.Account{
		ID:       991,
		Name:     "grok-ac79",
		Platform: service.PlatformGrok,
		Type:     service.AccountTypeOAuth,
		Status:   service.StatusActive,
		Credentials: map[string]any{
			"access_token":       ac79AdminJWT(map[string]any{"tier": float64(5)}),
			"refresh_token":      "fixture-refresh",
			"subscription_tier":  "supergrok_heavy",
			"entitlement_status": "active",
			"base_url":           "https://example.invalid/v1",
		},
	}
}

func persistedAccountFromUpdate(account *service.Account, credentials map[string]any) *service.Account {
	out := *account
	out.Credentials = credentials
	return &out
}

// This is the dedicated Grok admin handler, separate from the Accounts page's
// generic refresh endpoint.
func TestGrokOAuthHandlerRefreshPersistsRotatedTier(t *testing.T) {
	t.Parallel()

	client := &ac79AdminOAuthClient{resp: &xai.TokenResponse{
		AccessToken:  ac79AdminJWT(map[string]any{"tier": float64(0), "sub": "user-991"}),
		RefreshToken: "rotated-refresh",
		ExpiresIn:    3600,
	}}
	svc := service.NewGrokOAuthService(nil, client)
	adminSvc := &ac79RefreshAdminStub{stubAdminService: newStubAdminService(), account: ac79StoredGrokAccount()}
	handler := NewGrokOAuthHandler(svc, adminSvc, nil, nil)

	router := gin.New()
	router.POST("/accounts/:id/refresh", handler.RefreshAccountToken)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/accounts/991/refresh", nil)
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.calls)
	require.Equal(t, 1, adminSvc.updates)
	require.Equal(t, "free", adminSvc.updated["subscription_tier"],
		"the persisted credential must follow the rotated access token")
	require.Equal(t, "active", adminSvc.updated["entitlement_status"],
		"an absent rotated entitlement falls back to the stored value")
	require.Equal(t, "https://example.invalid/v1", adminSvc.updated["base_url"])

	// The response the page receives carries the persisted tier (the badge
	// source); token values stay redacted.
	var body struct {
		Data dto.Account `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Equal(t, "free", body.Data.Credentials["subscription_tier"])
	require.NotContains(t, body.Data.Credentials, "access_token")

	// The usage API that reads the live access token must agree with the
	// stored badge evidence after the single refresh write.
	persisted := persistedAccountFromUpdate(adminSvc.account, adminSvc.updated)
	require.Equal(t, "free", service.NewGrokQuotaFetcher().BuildUsageInfo(persisted).SubscriptionTier)
}

// The Accounts page posts to the generic refresh endpoint. The batch endpoint
// shares its credential update logic through refreshSingleAccount.
func TestAccountHandlerRefreshPersistsRotatedGrokTier(t *testing.T) {
	t.Parallel()

	client := &ac79AdminOAuthClient{resp: &xai.TokenResponse{
		AccessToken:  ac79AdminJWT(map[string]any{"tier": float64(5)}),
		RefreshToken: "rotated-refresh",
		ExpiresIn:    3600,
	}}
	svc := service.NewGrokOAuthService(nil, client)
	account := ac79StoredGrokAccount()
	account.Credentials["access_token"] = ac79AdminJWT(map[string]any{"tier": float64(0)})
	account.Credentials["subscription_tier"] = "free"
	adminSvc := &ac79RefreshAdminStub{stubAdminService: newStubAdminService(), account: account}

	handler := NewAccountHandler(
		adminSvc,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
	)
	handler.SetGrokServices(svc, nil)

	router := gin.New()
	router.POST("/api/v1/admin/accounts/:id/refresh", handler.Refresh)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/991/refresh", nil))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.calls)
	require.Equal(t, 1, adminSvc.updates)
	require.Equal(t, "supergrok_heavy", adminSvc.updated["subscription_tier"],
		"an upgrade must persist the rotated tier instead of copying the stored free value")

	var body struct {
		Data dto.Account `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Equal(t, account.ID, body.Data.ID)
	require.Equal(t, "supergrok_heavy", body.Data.Credentials["subscription_tier"])
	require.NotContains(t, body.Data.Credentials, "access_token")
	require.NotContains(t, body.Data.Credentials, "refresh_token")
	persisted := persistedAccountFromUpdate(account, adminSvc.updated)
	require.Equal(t, "supergrok_heavy", service.NewGrokQuotaFetcher().BuildUsageInfo(persisted).SubscriptionTier)
	// The browser replay consumes this synthetic handler response verbatim.
	t.Logf("AC79_BROWSER_REFRESH_RESPONSE %s", recorder.Body.String())
}

// A rotated token without a tier claim keeps the stored entitlement through
// the handler write path; it must not resurrect the previous token's claim.
func TestGrokOAuthHandlerRefreshWithoutClaimKeepsStoredTier(t *testing.T) {
	t.Parallel()

	client := &ac79AdminOAuthClient{resp: &xai.TokenResponse{
		AccessToken:  ac79AdminJWT(map[string]any{"sub": "user-991"}),
		IDToken:      ac79AdminJWT(map[string]any{"tier": float64(0)}),
		RefreshToken: "rotated-refresh",
		ExpiresIn:    3600,
	}}
	svc := service.NewGrokOAuthService(nil, client)
	adminSvc := &ac79RefreshAdminStub{stubAdminService: newStubAdminService(), account: ac79StoredGrokAccount()}
	handler := NewGrokOAuthHandler(svc, adminSvc, nil, nil)

	router := gin.New()
	router.POST("/accounts/:id/refresh", handler.RefreshAccountToken)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/accounts/991/refresh", nil))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "supergrok_heavy", adminSvc.updated["subscription_tier"])
	persisted := persistedAccountFromUpdate(adminSvc.account, adminSvc.updated)
	require.Equal(t, "supergrok_heavy", service.NewGrokQuotaFetcher().BuildUsageInfo(persisted).SubscriptionTier)
}
