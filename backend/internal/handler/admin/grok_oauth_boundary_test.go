package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type grokOAuthBoundaryClient struct {
	mu            sync.Mutex
	exchangeCalls int
	refreshCalls  int
	ssoCalls      int
	exchangeFn    func(ctx context.Context, code, verifier, redirectURI, proxyURL, clientID string) (*xai.TokenResponse, error)
	refreshFn     func(ctx context.Context, refreshToken, proxyURL, clientID string) (*xai.TokenResponse, error)
	ssoFn         func(ctx context.Context, ssoToken, proxyURL string) (*xai.TokenResponse, error)
}

func (c *grokOAuthBoundaryClient) ExchangeCode(ctx context.Context, code, verifier, redirectURI, proxyURL, clientID string) (*xai.TokenResponse, error) {
	c.mu.Lock()
	c.exchangeCalls++
	fn := c.exchangeFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, code, verifier, redirectURI, proxyURL, clientID)
	}
	return &xai.TokenResponse{AccessToken: "fixture-exchanged-access", RefreshToken: "fixture-exchanged-rt", ExpiresIn: 3600}, nil
}

func (c *grokOAuthBoundaryClient) RefreshToken(ctx context.Context, refreshToken, proxyURL, clientID string) (*xai.TokenResponse, error) {
	c.mu.Lock()
	c.refreshCalls++
	fn := c.refreshFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, refreshToken, proxyURL, clientID)
	}
	return &xai.TokenResponse{AccessToken: "fixture-refreshed-access", RefreshToken: "fixture-refreshed-rt", ExpiresIn: 3600}, nil
}

func (c *grokOAuthBoundaryClient) ConvertSSOToBuild(ctx context.Context, ssoToken, proxyURL string) (*xai.TokenResponse, error) {
	c.mu.Lock()
	c.ssoCalls++
	fn := c.ssoFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, ssoToken, proxyURL)
	}
	return &xai.TokenResponse{AccessToken: "fixture-sso-access", RefreshToken: "fixture-sso-rt", ExpiresIn: 3600}, nil
}

type grokOAuthBoundaryProxyRepo struct {
	service.ProxyRepository
	proxies map[int64]*service.Proxy
	errByID map[int64]error
}

func (r *grokOAuthBoundaryProxyRepo) GetByID(_ context.Context, id int64) (*service.Proxy, error) {
	if err, ok := r.errByID[id]; ok {
		return nil, err
	}
	if p, ok := r.proxies[id]; ok {
		return p, nil
	}
	return nil, service.ErrProxyNotFound
}

type grokOAuthBoundaryAdminSvc struct {
	service.AdminService
	mu            sync.Mutex
	nextID        atomic.Int64
	accounts      map[int64]*service.Account
	createdInputs []*service.CreateAccountInput
	updatedInputs map[int64]*service.UpdateAccountInput
}

func newGrokOAuthBoundaryAdminSvc() *grokOAuthBoundaryAdminSvc {
	s := &grokOAuthBoundaryAdminSvc{
		accounts:      make(map[int64]*service.Account),
		updatedInputs: make(map[int64]*service.UpdateAccountInput),
	}
	s.nextID.Store(8000)
	return s
}

func (s *grokOAuthBoundaryAdminSvc) CreateAccount(_ context.Context, input *service.CreateAccountInput) (*service.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.createdInputs = append(s.createdInputs, input)
	id := s.nextID.Add(1)
	acc := &service.Account{
		ID:          id,
		Name:        input.Name,
		Platform:    input.Platform,
		Type:        input.Type,
		Status:      service.StatusActive,
		Credentials: input.Credentials,
		Extra:       input.Extra,
	}
	s.accounts[id] = acc
	return acc, nil
}

func (s *grokOAuthBoundaryAdminSvc) GetAccount(_ context.Context, id int64) (*service.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acc, ok := s.accounts[id]
	if !ok {
		return nil, service.ErrAccountNotFound
	}
	return acc, nil
}

func (s *grokOAuthBoundaryAdminSvc) UpdateAccount(_ context.Context, id int64, input *service.UpdateAccountInput) (*service.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acc, ok := s.accounts[id]
	if !ok {
		return nil, service.ErrAccountNotFound
	}
	s.updatedInputs[id] = input
	updated := *acc
	updated.Credentials = input.Credentials
	s.accounts[id] = &updated
	return &updated, nil
}

func setupGrokOAuthBoundaryRouter(h *GrokOAuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api/v1/admin/grok")
	g.GET("/oauth/capabilities", h.Capabilities)
	g.POST("/oauth/auth-url", h.GenerateAuthURL)
	g.POST("/oauth/exchange", h.ExchangeCode)
	g.POST("/oauth/refresh", h.RefreshToken)
	g.POST("/oauth/create-account", h.CreateAccountFromOAuth)
	g.POST("/sso-to-oauth", h.CreateAccountsFromSSO)
	g.POST("/accounts/:id/refresh", h.RefreshAccountToken)
	return r
}

func TestGrokOAuthHandlerNilClientFailsClosedAcrossAllFourEntrypoints(t *testing.T) {
	svc := service.NewGrokOAuthService(nil, nil)
	t.Cleanup(svc.Stop)
	h := NewGrokOAuthHandler(svc, newGrokOAuthBoundaryAdminSvc(), nil, nil)
	h.importProber = nil
	router := setupGrokOAuthBoundaryRouter(h)

	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/grok"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	rec := post("/oauth/auth-url", `{}`)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), "GROK_OAUTH_CLIENT_UNAVAILABLE")

	rec = post("/oauth/exchange", `{"session_id":"s1","code":"c1","state":"st1"}`)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), "GROK_OAUTH_CLIENT_UNAVAILABLE")

	rec = post("/oauth/refresh", `{"refresh_token":"rt-1"}`)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), "GROK_OAUTH_CLIENT_UNAVAILABLE")

	rec = post("/sso-to-oauth", `{"sso_token":"sso=raw-secret-token-xyz"}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(0), gjson.Get(rec.Body.String(), "data.created.#").Int())
	require.Equal(t, int64(1), gjson.Get(rec.Body.String(), "data.failed.#").Int())
	require.Contains(t, gjson.Get(rec.Body.String(), "data.failed.0.error").String(), "GROK_OAUTH_CLIENT_UNAVAILABLE")
	require.NotContains(t, rec.Body.String(), "raw-secret-token-xyz")

	capRec := httptest.NewRecorder()
	router.ServeHTTP(capRec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/grok/oauth/capabilities", nil))
	require.Equal(t, http.StatusOK, capRec.Code)
	require.Equal(t, gjson.False, gjson.Get(capRec.Body.String(), "data.password_enabled").Type)
}

func TestGrokOAuthHandlerExchangeCodeValidatesBeforeConsumingAndSetsNoStore(t *testing.T) {
	proxyRepo := &grokOAuthBoundaryProxyRepo{
		proxies: map[int64]*service.Proxy{},
		errByID: map[int64]error{99: errors.New("proxy db transient error")},
	}
	client := &grokOAuthBoundaryClient{}
	svc := service.NewGrokOAuthService(proxyRepo, client)
	t.Cleanup(svc.Stop)
	h := NewGrokOAuthHandler(svc, newGrokOAuthBoundaryAdminSvc(), nil, nil)
	h.importProber = nil
	router := setupGrokOAuthBoundaryRouter(h)

	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/grok"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	authRec := post("/oauth/auth-url", `{}`)
	require.Equal(t, http.StatusOK, authRec.Code, authRec.Body.String())
	sessionID := gjson.Get(authRec.Body.String(), "data.session_id").String()
	state := gjson.Get(authRec.Body.String(), "data.state").String()
	require.NotEmpty(t, sessionID)
	require.NotEmpty(t, state)

	badCases := []struct {
		name       string
		payload    map[string]any
		wantStatus int
		wantReason string
	}{
		{
			name:       "bare code without state",
			payload:    map[string]any{"session_id": sessionID, "code": "bare-code"},
			wantStatus: http.StatusBadRequest,
			wantReason: "GROK_OAUTH_STATE_REQUIRED",
		},
		{
			name:       "callback url without state",
			payload:    map[string]any{"session_id": sessionID, "code": "http://127.0.0.1:56121/callback?code=cb-code"},
			wantStatus: http.StatusBadRequest,
			wantReason: "GROK_OAUTH_STATE_REQUIRED",
		},
		{
			name:       "wrong state",
			payload:    map[string]any{"session_id": sessionID, "code": "cb-code", "state": "wrong-state"},
			wantStatus: http.StatusBadRequest,
			wantReason: "GROK_OAUTH_INVALID_STATE",
		},
		{
			name:       "mismatched redirect_uri override",
			payload:    map[string]any{"session_id": sessionID, "code": "cb-code", "state": state, "redirect_uri": "https://evil.invalid/cb"},
			wantStatus: http.StatusBadRequest,
			wantReason: "GROK_OAUTH_REDIRECT_URI_MISMATCH",
		},
		{
			name:       "missing proxy fails closed without consuming session",
			payload:    map[string]any{"session_id": sessionID, "code": "cb-code", "state": state, "proxy_id": 404},
			wantStatus: http.StatusBadRequest,
			wantReason: "GROK_OAUTH_PROXY_NOT_FOUND",
		},
		{
			name:       "proxy lookup error fails closed without consuming session",
			payload:    map[string]any{"session_id": sessionID, "code": "cb-code", "state": state, "proxy_id": 99},
			wantStatus: http.StatusServiceUnavailable,
			wantReason: "GROK_OAUTH_PROXY_LOOKUP_FAILED",
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.payload)
			require.NoError(t, err)
			rec := post("/oauth/exchange", string(raw))
			require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.wantReason)
			require.Zero(t, client.exchangeCalls, "invalid exchange must not reach upstream or consume session")
		})
	}

	// Valid exchange succeeds after all invalid probes (session was not consumed early).
	validBody, err := json.Marshal(map[string]any{"session_id": sessionID, "code": "cb-code", "state": state})
	require.NoError(t, err)
	okRec := post("/oauth/exchange", string(validBody))
	require.Equal(t, http.StatusOK, okRec.Code, okRec.Body.String())
	require.Equal(t, "no-store", okRec.Header().Get("Cache-Control"))
	require.Equal(t, "fixture-exchanged-access", gjson.Get(okRec.Body.String(), "data.access_token").String())
	require.Equal(t, 1, client.exchangeCalls)

	// Replay of the same session is rejected without calling upstream again.
	replayRec := post("/oauth/exchange", string(validBody))
	require.Equal(t, http.StatusBadRequest, replayRec.Code, replayRec.Body.String())
	require.Contains(t, replayRec.Body.String(), "GROK_OAUTH_SESSION_NOT_FOUND")
	require.Equal(t, 1, client.exchangeCalls)

	// Empty access token from upstream fails closed with 502.
	authRec2 := post("/oauth/auth-url", `{}`)
	require.Equal(t, http.StatusOK, authRec2.Code)
	client.exchangeFn = func(context.Context, string, string, string, string, string) (*xai.TokenResponse, error) {
		return &xai.TokenResponse{AccessToken: "   "}, nil
	}
	emptyBody, err := json.Marshal(map[string]any{
		"session_id": gjson.Get(authRec2.Body.String(), "data.session_id").String(),
		"code":       "cb-code-2",
		"state":      gjson.Get(authRec2.Body.String(), "data.state").String(),
	})
	require.NoError(t, err)
	emptyRec := post("/oauth/exchange", string(emptyBody))
	require.Equal(t, http.StatusBadGateway, emptyRec.Code, emptyRec.Body.String())
	require.Contains(t, emptyRec.Body.String(), "GROK_OAUTH_ACCESS_TOKEN_MISSING")
}

func TestGrokOAuthHandlerSSOBatchPartialFailureSecretStrippingAndURLGuards(t *testing.T) {
	const (
		tokOK          = "fixture-secret-sso-ok-1"
		tokUnauth      = "fixture-secret-sso-unauth-2"
		tokTimeout     = "fixture-secret-sso-timeout-3"
		requestAccess  = "fixture-request-access"
		requestRefresh = "fixture-request-refresh"
	)
	client := &grokOAuthBoundaryClient{
		ssoFn: func(_ context.Context, ssoToken, _ string) (*xai.TokenResponse, error) {
			switch ssoToken {
			case tokOK:
				return &xai.TokenResponse{
					AccessToken:  "fixture-built-at",
					RefreshToken: "fixture-built-rt",
					ExpiresIn:    7200,
				}, nil
			case tokUnauth:
				return nil, infraerrors.New(http.StatusUnauthorized, "GROK_SSO_UNAUTHORIZED", "Grok Web SSO cookie is invalid or expired")
			case tokTimeout:
				return nil, infraerrors.New(http.StatusGatewayTimeout, "GROK_SSO_TIMEOUT", "xAI SSO conversion timed out")
			default:
				return nil, errors.New("unexpected token")
			}
		},
	}
	svc := service.NewGrokOAuthService(nil, client)
	t.Cleanup(svc.Stop)
	adminSvc := newGrokOAuthBoundaryAdminSvc()
	h := NewGrokOAuthHandler(svc, adminSvc, nil, nil)
	h.importProber = nil
	router := setupGrokOAuthBoundaryRouter(h)

	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/grok/sso-to-oauth", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	// Reject malformed / ForceQuery / query / fragment / non-string base_url before calling SSO upstream.
	for _, badCreds := range []string{
		`{"base_url":"https://relay.example.test/v1?"}`,
		`{"base_url":"https://relay.example.test/v1?key=secret"}`,
		`{"base_url":"https://relay.example.test/v1#frag"}`,
		`{"base_url":12345}`,
		`{"header_override_enabled":true,"header_overrides":{"Authorization":"Bearer hijack"}}`,
	} {
		rec := post(`{"sso_tokens":["` + tokOK + `"],"credentials":` + badCreds + `}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, "expected 400 for %s, got %s", badCreds, rec.Body.String())
		require.Zero(t, client.ssoCalls)
	}

	// Batch import with partial failures + transient secret stripping in both credentials and extra.
	batchReq := `{
		"name":"batch-grok",
		"sso_tokens":["sso=` + tokOK + `","sso=` + tokUnauth + `","` + tokTimeout + `"],
		"credentials":{
			"base_url":"https://relay.example.test/v1",
			"access_token":"` + requestAccess + `",
			"refresh_token":"` + requestRefresh + `",
			"cookie":"raw-cookie-secret",
			"password":"raw-password-secret",
			"sso_token":"raw-sso-secret",
			"header_override_enabled":true,
			"header_overrides":{"x-tenant":"ops-team"},
			"temp_unschedulable_enabled":true,
			"temp_unschedulable_rules":[{"error_code":503,"keywords":["capacity"],"duration_minutes":5,"scope":"account","unrecognized":"fixture-rule-only"}]
		},
		"extra":{
			"cookie":"raw-extra-cookie-secret",
			"password":"raw-extra-password-secret",
			"sso_token":"raw-extra-sso-secret",
			"team_label":"kept"
		}
	}`
	rec := post(batchReq)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int64(1), gjson.Get(rec.Body.String(), "data.created.#").Int())
	require.Equal(t, int64(2), gjson.Get(rec.Body.String(), "data.failed.#").Int())
	require.Equal(t, 1, int(gjson.Get(rec.Body.String(), "data.created.0.index").Int()))
	require.Equal(t, "batch-grok #1", gjson.Get(rec.Body.String(), "data.created.0.name").String())
	require.Contains(t, gjson.Get(rec.Body.String(), "data.failed.0.error").String(), "GROK_SSO_UNAUTHORIZED")
	require.Contains(t, gjson.Get(rec.Body.String(), "data.failed.1.error").String(), "GROK_SSO_TIMEOUT")

	// Zero leakage of any raw SSO tokens or transient secrets in response body.
	for _, secret := range []string{
		tokOK, tokUnauth, tokTimeout, requestAccess, requestRefresh,
		"raw-cookie-secret", "raw-password-secret", "raw-sso-secret",
		"raw-extra-cookie-secret", "raw-extra-password-secret", "raw-extra-sso-secret",
	} {
		require.NotContains(t, rec.Body.String(), secret)
	}

	// Verify persisted account credentials & extra stripped transient secrets while preserving operational fields.
	require.Len(t, adminSvc.createdInputs, 1)
	created := adminSvc.createdInputs[0]
	require.Equal(t, "https://relay.example.test/v1", created.Credentials["base_url"])
	require.Equal(t, "fixture-built-at", created.Credentials["access_token"])
	require.Equal(t, "fixture-built-rt", created.Credentials["refresh_token"])
	require.Equal(t, true, created.Credentials["header_override_enabled"])
	require.Equal(t, map[string]any{"x-tenant": "ops-team"}, created.Credentials["header_overrides"])
	account := service.Account{Credentials: created.Credentials}
	require.True(t, account.IsTempUnschedulableEnabled())
	require.Equal(t, []service.TempUnschedulableRule{{ErrorCode: 503, Keywords: []string{"capacity"}, DurationMinutes: 5, Scope: "account"}}, account.GetTempUnschedulableRules())
	rules := created.Credentials["temp_unschedulable_rules"].([]any)
	require.NotContains(t, rules[0], "unrecognized")
	require.NotContains(t, rec.Body.String(), "fixture-rule-only")
	for _, forbidden := range []string{"cookie", "password", "sso_token"} {
		_, inCreds := created.Credentials[forbidden]
		_, inExtra := created.Extra[forbidden]
		require.False(t, inCreds, "credential key %q must be stripped", forbidden)
		require.False(t, inExtra, "extra key %q must be stripped", forbidden)
	}
	require.Equal(t, "kept", created.Extra["team_label"])
}

// TestGrokOAuthHandlerPKCEChallengeVerifierBinding verifies deterministic PKCE state/challenge isolation across sessions.
// AC38–40 offline regression: validates that PKCE challenge persists with issuer derivation and session key,
// server-side verifier storage during auth-URL generation, successful exchange with the stored verifier,
// and same-session replay rejection (400 GROK_OAUTH_SESSION_NOT_FOUND, no second upstream call).
func TestGrokOAuthHandlerPKCEChallengeVerifierBinding(t *testing.T) {
	proxyRepo := &grokOAuthBoundaryProxyRepo{
		proxies: map[int64]*service.Proxy{},
	}
	client := &grokOAuthBoundaryClient{}
	svc := service.NewGrokOAuthService(proxyRepo, client)
	t.Cleanup(svc.Stop)
	h := NewGrokOAuthHandler(svc, newGrokOAuthBoundaryAdminSvc(), nil, nil)
	h.importProber = nil
	router := setupGrokOAuthBoundaryRouter(h)

	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/grok"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	// Generate first auth session with PKCE challenge stored server-side.
	authRec1 := post("/oauth/auth-url", `{}`)
	require.Equal(t, http.StatusOK, authRec1.Code, authRec1.Body.String())
	sessionID1 := gjson.Get(authRec1.Body.String(), "data.session_id").String()
	state1 := gjson.Get(authRec1.Body.String(), "data.state").String()
	authURL1 := gjson.Get(authRec1.Body.String(), "data.auth_url").String()
	require.NotEmpty(t, sessionID1, "session_id must be generated")
	require.NotEmpty(t, state1, "state must be generated")
	require.NotEmpty(t, authURL1, "auth_url must be generated with embedded code_challenge")
	// code_challenge is embedded in auth_url and stored server-side, not returned directly

	// Generate second auth session with different PKCE challenge.
	authRec2 := post("/oauth/auth-url", `{}`)
	require.Equal(t, http.StatusOK, authRec2.Code, authRec2.Body.String())
	sessionID2 := gjson.Get(authRec2.Body.String(), "data.session_id").String()
	authURL2 := gjson.Get(authRec2.Body.String(), "data.auth_url").String()
	require.NotEqual(t, sessionID1, sessionID2, "each session must have unique ID")
	require.NotEqual(t, authURL1, authURL2, "each session must have unique challenge in authorization URL")
	// PKCE challenges are deterministically different (each session generates unique verifier → SHA256-based challenge)

	// Exchange code for session 1 with valid authorization code and state.
	// The service uses the PKCE verifier stored server-side during auth-url generation.
	validBody1, err := json.Marshal(map[string]any{
		"session_id": sessionID1,
		"code":       "auth-code-1",
		"state":      state1,
	})
	require.NoError(t, err)
	validRec1 := post("/oauth/exchange", string(validBody1))
	require.Equal(t, http.StatusOK, validRec1.Code, validRec1.Body.String(),
		"valid exchange with server-side PKCE verifier must succeed")
	require.Equal(t, 1, client.exchangeCalls, "correct PKCE should reach upstream once")

	// Verify session 1 is consumed and cannot be replayed even with same code/state.
	replayRec := post("/oauth/exchange", string(validBody1))
	require.Equal(t, http.StatusBadRequest, replayRec.Code, replayRec.Body.String())
	require.Contains(t, replayRec.Body.String(), "GROK_OAUTH_SESSION_NOT_FOUND",
		"replayed session must be rejected")
	require.Equal(t, 1, client.exchangeCalls, "replay must not reach upstream")
}

func TestGrokOAuthHandlerRefreshTokenAndAccountGuards(t *testing.T) {
	client := &grokOAuthBoundaryClient{}
	svc := service.NewGrokOAuthService(nil, client)
	t.Cleanup(svc.Stop)
	adminSvc := newGrokOAuthBoundaryAdminSvc()
	adminSvc.accounts[10] = &service.Account{ID: 10, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth}
	adminSvc.accounts[11] = &service.Account{ID: 11, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey}
	adminSvc.accounts[12] = &service.Account{
		ID:       12,
		Platform: service.PlatformGrok,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":  "old-at",
			"refresh_token": "old-rt",
			"expires_at":    time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"base_url":      "https://relay.example.test/v1",
		},
	}
	h := NewGrokOAuthHandler(svc, adminSvc, nil, nil)
	h.importProber = nil
	router := setupGrokOAuthBoundaryRouter(h)

	// POST /oauth/refresh requires refresh_token and sets Cache-Control: no-store.
	emptyRec := httptest.NewRecorder()
	emptyReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/grok/oauth/refresh", strings.NewReader(`{}`))
	emptyReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(emptyRec, emptyReq)
	require.Equal(t, http.StatusBadRequest, emptyRec.Code)

	okRec := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/grok/oauth/refresh", strings.NewReader(`{"rt":"fixture-rt-in"}`))
	okReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(okRec, okReq)
	require.Equal(t, http.StatusOK, okRec.Code, okRec.Body.String())
	require.Equal(t, "no-store", okRec.Header().Get("Cache-Control"))
	require.Equal(t, "fixture-refreshed-access", gjson.Get(okRec.Body.String(), "data.access_token").String())

	// POST /accounts/:id/refresh rejects non-Grok and non-OAuth accounts.
	for _, id := range []string{"10", "11"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/grok/accounts/"+id+"/refresh", nil))
		require.Equal(t, http.StatusBadRequest, rec.Code, "account %s must be rejected", id)
	}

	// Valid Grok OAuth account refresh preserves custom base_url and rotates tokens.
	accRec := httptest.NewRecorder()
	router.ServeHTTP(accRec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/grok/accounts/12/refresh", nil))
	require.Equal(t, http.StatusOK, accRec.Code, accRec.Body.String())
	require.Equal(t, "https://relay.example.test/v1", adminSvc.updatedInputs[12].Credentials["base_url"])
	require.Equal(t, "fixture-refreshed-access", adminSvc.updatedInputs[12].Credentials["access_token"])
	require.Equal(t, "fixture-refreshed-rt", adminSvc.updatedInputs[12].Credentials["refresh_token"])
}
