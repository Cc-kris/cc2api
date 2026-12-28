package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

const testMCPOAuthAuthorizeRedirect = "/oauth/mcp/authorize?client_id=abc&redirect_uri=https%3A%2F%2Fclient.example%2Fcb%3Fa%3D1%26b%3D2&state=s%2B1"

// parseBrowserHashFromRawLocation simulates browser window.location.hash.slice(1) +
// new URLSearchParams(...) single-layer decoding directly from the raw HTTP Location
// header without going through Go's url.Parse (which auto-decodes Fragment once).
func parseBrowserHashFromRawLocation(t *testing.T, rawLocation string) (string, url.Values) {
	t.Helper()
	_, rawHash, ok := strings.Cut(rawLocation, "#")
	require.True(t, ok, "expected fragment in Location header: %q", rawLocation)
	values, err := url.ParseQuery(rawHash)
	require.NoError(t, err)
	return rawHash, values
}

func buildLongMCPOAuthRedirect(totalLen int) string {
	prefix := "/oauth/mcp/authorize?client_id=mcp_client_"
	suffix := "&redirect_uri=https%3A%2F%2Fclient.example%2Fcb%3Fa%3D1%26b%3D2&resource=https://api.example/api/v1/mcp&state=s%2B1"
	padLen := totalLen - len(prefix) - len(suffix)
	if padLen < 1 {
		padLen = 1
	}
	return prefix + strings.Repeat("x", padLen) + suffix
}

func TestSanitizeFrontendRedirectPath_MCPOAuthAndSecurity(t *testing.T) {
	mcpWithUnencodedScheme := "/oauth/mcp/authorize?client_id=abc&redirect_uri=https://client.example/cb?a=1&b=2&resource=https://api.example/api/v1/mcp&state=s+1"
	exactMax := buildLongMCPOAuthRedirect(oauthMaxRedirectLen)
	require.Len(t, exactMax, oauthMaxRedirectLen)
	overMax := buildLongMCPOAuthRedirect(oauthMaxRedirectLen + 1)
	require.Len(t, overMax, oauthMaxRedirectLen+1)

	validCases := []struct {
		name  string
		input string
		want  string
	}{
		{"simple_dashboard", "/dashboard", "/dashboard"},
		{"trimmed_spaces", " /dashboard ", "/dashboard"},
		{"mcp_encoded_query", testMCPOAuthAuthorizeRedirect, testMCPOAuthAuthorizeRedirect},
		{"mcp_unencoded_scheme_in_query", mcpWithUnencodedScheme, mcpWithUnencodedScheme},
		{"root_with_scheme_in_query", "/?redirect_uri=https://client.example/cb", "/?redirect_uri=https://client.example/cb"},
		{"root_with_encoded_scheme_in_query", "/?redirect_uri=https%3A%2F%2Fclient.example", "/?redirect_uri=https%3A%2F%2Fclient.example"},
		{"long_mcp_3600_bytes", buildLongMCPOAuthRedirect(3600), buildLongMCPOAuthRedirect(3600)},
		{"exact_max_8192_bytes", exactMax, exactMax},
	}
	for _, tc := range validCases {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, sanitizeFrontendRedirectPath(tc.input))
		})
	}

	invalidCases := []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"spaces_only", "   "},
		{"missing_leading_slash", "dashboard"},
		{"absolute_https", "https://evil.example/oauth/mcp/authorize"},
		{"absolute_http", "http://evil.example"},
		{"javascript_scheme", "javascript:alert(1)"},
		{"protocol_relative", "//evil.example"},
		{"protocol_relative_with_query", "//evil.example/oauth/mcp/authorize?a=1"},
		{"triple_slash", "///evil.example"},
		{"backslash_open_redirect", `/\evil.example`},
		{"backslash_before_query", `/\evil.example?redirect_uri=https://ok.example`},
		{"backslash_in_path", `/foo\bar?a=1`},
		{"encoded_backslash_in_path", `/%5cevil.example`},
		{"encoded_double_slash_in_path", `/%2f/evil.example`},
		{"internal_double_slash_in_path", `/foo//bar`},
		{"encoded_internal_double_slash_in_path", `/foo%2F%2Fbar`},
		{"encoded_lf_in_path", `/foo%0Abar`},
		{"encoded_cr_in_path", `/foo%0Dbar`},
		{"encoded_nul_in_path", `/foo%00bar`},
		{"encoded_tab_in_path", `/foo%09bar`},
		{"encoded_del_in_path", `/foo%7Fbar`},
		{"scheme_in_path", `/https://evil.example`},
		{"scheme_in_path_before_query", `/foo://bar?a=1`},
		{"encoded_scheme_in_path", `/https%3A%2F%2Fevil.example`},
		{"newline_in_path", "/\nfoo"},
		{"tab_in_path", "/\t/evil.example"},
		{"leading_tab", "\t/dashboard"},
		{"crlf_in_query", "/oauth/mcp/authorize?a=1\r\nSet-Cookie: x=1"},
		{"nul_byte", "/oauth/mcp/authorize?a=\x001"},
		{"del_byte", "/oauth/mcp/authorize?a=\x7f1"},
		{"exceeds_max_8192_bytes", overMax},
	}
	for _, tc := range invalidCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			require.Equal(t, "", sanitizeFrontendRedirectPath(tc.input))
		})
	}
}

func TestRedirectWithFragment_SingleLayerBrowserHashDecoding(t *testing.T) {
	callbacks := []string{
		"/auth/oauth/callback",
		"/auth/linuxdo/callback",
		"https://app.example.com/auth/oauth/callback",
	}
	redirects := []string{
		testMCPOAuthAuthorizeRedirect,
		"/oauth/mcp/authorize?client_id=abc&redirect_uri=https://client.example/cb?a=1&resource=https://api.example/api/v1/mcp&state=s+1",
		buildLongMCPOAuthRedirect(3600),
	}

	for _, cb := range callbacks {
		for _, wantRedirect := range redirects {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/callback", nil)

			fragment := url.Values{}
			fragment.Set("access_token", "acc-tok")
			fragment.Set("refresh_token", "ref-tok")
			fragment.Set("expires_in", "3600")
			fragment.Set("token_type", "Bearer")
			fragment.Set("redirect", wantRedirect)

			redirectWithFragment(c, cb, fragment)

			require.Equal(t, http.StatusFound, rec.Code)
			rawLocation := rec.Header().Get("Location")
			rawHash, values := parseBrowserHashFromRawLocation(t, rawLocation)
			require.Contains(t, rawHash, "redirect=%2Foauth%2Fmcp%2Fauthorize%3F")
			require.NotContains(t, rawHash, "redirect=%252F")
			require.Equal(t, wantRedirect, values.Get("redirect"))
			require.Equal(t, "acc-tok", values.Get("access_token"))
			require.Equal(t, "ref-tok", values.Get("refresh_token"))
		}
	}
}

func TestRedirectOAuthTokenPair_PreservesEncodedAndLongMCPRedirect(t *testing.T) {
	for _, wantRedirect := range []string{
		testMCPOAuthAuthorizeRedirect,
		buildLongMCPOAuthRedirect(3600),
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/linuxdo/callback", nil)

		redirectOAuthTokenPair(c, "/auth/linuxdo/callback", &service.TokenPair{
			AccessToken:  "linuxdo-access-token",
			RefreshToken: "linuxdo-refresh-token",
			ExpiresIn:    3600,
		}, wantRedirect)

		require.Equal(t, http.StatusFound, rec.Code)
		rawLocation := rec.Header().Get("Location")
		rawHash, values := parseBrowserHashFromRawLocation(t, rawLocation)
		require.NotContains(t, rawHash, "redirect=%252F")
		gotRedirect := values.Get("redirect")
		require.Equal(t, wantRedirect, gotRedirect)

		// Confirm inner query parameters were never corrupted by extra QueryUnescape or 512B truncation.
		parsedRedirect, err := url.Parse(gotRedirect)
		require.NoError(t, err)
		require.Equal(t, "/oauth/mcp/authorize", parsedRedirect.Path)
		require.Equal(t, "https://client.example/cb?a=1&b=2", parsedRedirect.Query().Get("redirect_uri"))
		require.Equal(t, "s+1", parsedRedirect.Query().Get("state"))
	}
}

func installGoogleOAuthFixture(t *testing.T, h *AuthHandler, code string, email string) {
	t.Helper()
	const base = "https://google-oauth-fixture.invalid"
	cfg := config.EmailOAuthProviderConfig{
		Enabled:             true,
		ClientID:            "google-fixture-client",
		ClientSecret:        "google-fixture-secret",
		AuthorizeURL:        base + "/o/oauth2/v2/auth",
		TokenURL:            base + "/token",
		UserInfoURL:         base + "/oauth2/v3/userinfo",
		RedirectURL:         "https://app-fixture.invalid/api/v1/auth/oauth/google/callback",
		FrontendRedirectURL: "/auth/oauth/callback",
	}
	settingValues := map[string]string{
		service.SettingKeyRegistrationEnabled:   "true",
		service.SettingKeyInvitationCodeEnabled: "false",
	}
	h.settingSvc = service.NewSettingService(&oauthPendingFlowSettingRepoStub{values: settingValues}, &config.Config{GoogleOAuth: cfg})
	steps := []struct {
		method string
		url    string
		body   string
	}{
		{http.MethodPost, cfg.TokenURL, `{"access_token":"google-access","token_type":"Bearer"}`},
		{http.MethodGet, cfg.UserInfoURL, `{"sub":"google-sub-123","email":"` + email + `","email_verified":true,"name":"Google User","given_name":"Google"}`},
	}
	calls := 0
	t.Cleanup(func() { require.Equal(t, len(steps), calls) })
	h.emailOAuthTransport = emailOAuthFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer func() { _ = r.Body.Close() }()
		}
		if calls >= len(steps) || r.Method != steps[calls].method || r.URL.String() != steps[calls].url {
			return nil, errors.New("unexpected Google OAuth fixture request")
		}
		if calls == 0 {
			require.NoError(t, r.ParseForm())
			require.Equal(t, code, r.PostForm.Get("code"))
		}
		step := steps[calls]
		calls++
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(step.body))
		return w.Result(), nil
	})
}

func extractQueryParamFromLocation(t *testing.T, rawLocation, param string) string {
	t.Helper()
	parsed, err := url.Parse(rawLocation)
	require.NoError(t, err)
	val := parsed.Query().Get(param)
	require.NotEmpty(t, val, "missing query param %q in %q", param, rawLocation)
	return val
}

func TestOAuthFragmentCallback_SingleLayerBrowserDecoding_GitHubGoogleLinuxDo(t *testing.T) {
	ctx := context.Background()

	t.Run("github_direct_token_fragment_mcp_redirect", func(t *testing.T) {
		handler, client := newOAuthPendingFlowTestHandler(t, false)
		_, err := client.User.Create().
			SetEmail("gh-existing@example.com").
			SetUsername("gh_existing").
			SetPasswordHash("hash").
			SetRole(service.RoleUser).
			SetStatus(service.StatusActive).
			Save(ctx)
		require.NoError(t, err)

		installGitHubOAuthFixture(t, handler, "gh-code-1", false, http.StatusOK, `[
			{"email":"gh-existing@example.com","primary":true,"verified":true}
		]`)

		// Start with MCP OAuth redirect
		startRec := httptest.NewRecorder()
		startCtx, _ := gin.CreateTestContext(startRec)
		startCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/start?redirect="+url.QueryEscape(testMCPOAuthAuthorizeRedirect), nil)
		handler.GitHubOAuthStart(startCtx)
		require.Equal(t, http.StatusFound, startRec.Code)
		state := extractQueryParamFromLocation(t, startRec.Header().Get("Location"), "state")

		// Callback using cookies from Start
		cbRec := httptest.NewRecorder()
		cbCtx, _ := gin.CreateTestContext(cbRec)
		cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/callback?code=gh-code-1&state="+url.QueryEscape(state), nil)
		for _, ck := range startRec.Result().Cookies() {
			if ck.MaxAge >= 0 {
				cbReq.AddCookie(ck)
			}
		}
		cbCtx.Request = cbReq
		handler.GitHubOAuthCallback(cbCtx)

		require.Equal(t, http.StatusFound, cbRec.Code)
		rawHash, values := parseBrowserHashFromRawLocation(t, cbRec.Header().Get("Location"))
		require.NotContains(t, rawHash, "redirect=%252F")
		require.Contains(t, rawHash, "redirect=%2Foauth%2Fmcp%2Fauthorize%3F")
		require.NotEmpty(t, values.Get("access_token"))
		require.Equal(t, testMCPOAuthAuthorizeRedirect, values.Get("redirect"))
	})

	t.Run("google_direct_token_fragment_mcp_redirect", func(t *testing.T) {
		handler, client := newOAuthPendingFlowTestHandler(t, false)
		_, err := client.User.Create().
			SetEmail("google-existing@example.com").
			SetUsername("google_existing").
			SetPasswordHash("hash").
			SetRole(service.RoleUser).
			SetStatus(service.StatusActive).
			Save(ctx)
		require.NoError(t, err)

		installGoogleOAuthFixture(t, handler, "google-code-1", "google-existing@example.com")

		startRec := httptest.NewRecorder()
		startCtx, _ := gin.CreateTestContext(startRec)
		startCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/google/start?redirect="+url.QueryEscape(testMCPOAuthAuthorizeRedirect), nil)
		handler.GoogleOAuthStart(startCtx)
		require.Equal(t, http.StatusFound, startRec.Code)
		state := extractQueryParamFromLocation(t, startRec.Header().Get("Location"), "state")

		cbRec := httptest.NewRecorder()
		cbCtx, _ := gin.CreateTestContext(cbRec)
		cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/google/callback?code=google-code-1&state="+url.QueryEscape(state), nil)
		for _, ck := range startRec.Result().Cookies() {
			if ck.MaxAge >= 0 {
				cbReq.AddCookie(ck)
			}
		}
		cbCtx.Request = cbReq
		handler.GoogleOAuthCallback(cbCtx)

		require.Equal(t, http.StatusFound, cbRec.Code)
		rawHash, values := parseBrowserHashFromRawLocation(t, cbRec.Header().Get("Location"))
		require.NotContains(t, rawHash, "redirect=%252F")
		require.Contains(t, rawHash, "redirect=%2Foauth%2Fmcp%2Fauthorize%3F")
		require.NotEmpty(t, values.Get("access_token"))
		require.Equal(t, testMCPOAuthAuthorizeRedirect, values.Get("redirect"))
	})

	t.Run("linuxdo_direct_token_fragment_mcp_redirect_and_long_3600b", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			redirect string
		}{
			{"standard_mcp_redirect", testMCPOAuthAuthorizeRedirect},
			{"long_3600b_mcp_redirect", buildLongMCPOAuthRedirect(3600)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				handler, client := newLinuxDoOAuthHandlerAndClient(t, false, config.LinuxDoConnectConfig{
					Enabled:             true,
					ClientID:            "linuxdo-client",
					ClientSecret:        "linuxdo-secret",
					AuthorizeURL:        linuxDoOAuthFixtureURL + "/authorize",
					TokenURL:            linuxDoOAuthFixtureURL + "/token",
					UserInfoURL:         linuxDoOAuthFixtureURL + "/userinfo",
					Scopes:              "read",
					RedirectURL:         "https://api.example.com/api/v1/auth/oauth/linuxdo/callback",
					FrontendRedirectURL: "/auth/linuxdo/callback",
					TokenAuthMethod:     "client_secret_post",
					UsePKCE:             true,
				})
				t.Cleanup(func() { _ = client.Close() })

				startRec := httptest.NewRecorder()
				startCtx, _ := gin.CreateTestContext(startRec)
				startCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/linuxdo/start?redirect="+url.QueryEscape(tc.redirect), nil)
				handler.LinuxDoOAuthStart(startCtx)
				require.Equal(t, http.StatusFound, startRec.Code)
				state := extractQueryParamFromLocation(t, startRec.Header().Get("Location"), "state")

				cookies := startRec.Result().Cookies()
				redirectCookie := findCookie(cookies, linuxDoOAuthRedirectCookie)
				require.NotNil(t, redirectCookie)
				require.Less(t, len(redirectCookie.String()), 2500, "redirect cookie must stay well under browser 4096B limit")
				verifierCookie := findCookie(cookies, linuxDoOAuthVerifierCookie)
				require.NotNil(t, verifierCookie)
				verifier := decodeCookieValueForTest(t, verifierCookie.Value)

				handler.linuxDoOAuthTransport = newLinuxDoOAuthFixture(t, "linuxdo-code-1", verifier, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/token":
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"access_token":"linuxdo-access","token_type":"Bearer","expires_in":3600}`))
					case "/userinfo":
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"id":"mcp-direct-1","username":"linuxdo_mcp","name":"LinuxDo MCP"}`))
					default:
						http.NotFound(w, r)
					}
				})

				cbRec := httptest.NewRecorder()
				cbCtx, _ := gin.CreateTestContext(cbRec)
				cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/linuxdo/callback?code=linuxdo-code-1&state="+url.QueryEscape(state), nil)
				for _, ck := range cookies {
					if ck.MaxAge >= 0 {
						cbReq.AddCookie(ck)
					}
				}
				cbCtx.Request = cbReq
				handler.LinuxDoOAuthCallback(cbCtx)

				require.Equal(t, http.StatusFound, cbRec.Code)
				rawHash, values := parseBrowserHashFromRawLocation(t, cbRec.Header().Get("Location"))
				require.NotContains(t, rawHash, "redirect=%252F")
				require.Contains(t, rawHash, "redirect=%2Foauth%2Fmcp%2Fauthorize%3F")
				require.NotEmpty(t, values.Get("access_token"))
				require.Equal(t, tc.redirect, values.Get("redirect"))
			})
		}
	})
}

func TestOAuthLongMCPRedirect_ServerSideStoreAndRedis_AllSixProviders(t *testing.T) {
	longRedirect := buildLongMCPOAuthRedirect(3600)
	require.Greater(t, len(longRedirect), 2048)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	// 1. Verify Redis-backed store directly: state-bound, provider-bound, one-time consumption, TTL expiry.
	store := newRedisOAuthRedirectStore(rdb)
	ctx := context.Background()
	tok, err := store.Store(ctx, "github", "state-A", longRedirect, 10*time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, tok)

	// Wrong provider / wrong state cannot consume or delete the entry.
	got, ok, err := store.Consume(ctx, tok, "google", "state-A")
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, got)

	got, ok, err = store.Consume(ctx, tok, "github", "state-WRONG")
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, got)

	// Matching provider + state recovers exact 3600B redirect and atomically deletes it.
	got, ok, err = store.Consume(ctx, tok, "github", "state-A")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, longRedirect, got)

	// Second consume fails (one-time).
	got, ok, err = store.Consume(ctx, tok, "github", "state-A")
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, got)

	// TTL expiry verified via miniredis fast-forward.
	tokExp, err := store.Store(ctx, "oidc", "state-exp", longRedirect, 5*time.Minute)
	require.NoError(t, err)
	mr.FastForward(6 * time.Minute)
	got, ok, err = store.Consume(ctx, tokExp, "oidc", "state-exp")
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, got)

	// 2. Verify all 6 social login Start handlers spill long redirect into Redis and emit compact cookies.
	type startCase struct {
		provider   string
		cookieName string
		startPath  string
		setup      func(t *testing.T) (*AuthHandler, func(*gin.Context))
	}
	cases := []startCase{
		{
			provider:   "github",
			cookieName: emailOAuthRedirectCookie,
			startPath:  "/api/v1/auth/oauth/github/start",
			setup: func(t *testing.T) (*AuthHandler, func(*gin.Context)) {
				h, _ := newOAuthPendingFlowTestHandler(t, false)
				h.SetOAuthRedirectRedisClient(rdb)
				h.settingSvc = service.NewSettingService(&oauthPendingFlowSettingRepoStub{}, &config.Config{
					GitHubOAuth: config.EmailOAuthProviderConfig{
						Enabled:      true,
						ClientID:     "gh-cid",
						ClientSecret: "gh-sec",
						AuthorizeURL: "https://github.com/login/oauth/authorize",
						RedirectURL:  "https://app.example/api/v1/auth/oauth/github/callback",
					},
				})
				return h, h.GitHubOAuthStart
			},
		},
		{
			provider:   "google",
			cookieName: emailOAuthRedirectCookie,
			startPath:  "/api/v1/auth/oauth/google/start",
			setup: func(t *testing.T) (*AuthHandler, func(*gin.Context)) {
				h, _ := newOAuthPendingFlowTestHandler(t, false)
				h.SetOAuthRedirectRedisClient(rdb)
				h.settingSvc = service.NewSettingService(&oauthPendingFlowSettingRepoStub{}, &config.Config{
					GoogleOAuth: config.EmailOAuthProviderConfig{
						Enabled:      true,
						ClientID:     "gg-cid",
						ClientSecret: "gg-sec",
						AuthorizeURL: "https://accounts.google.com/o/oauth2/v2/auth",
						RedirectURL:  "https://app.example/api/v1/auth/oauth/google/callback",
					},
				})
				return h, h.GoogleOAuthStart
			},
		},
		{
			provider:   "linuxdo",
			cookieName: linuxDoOAuthRedirectCookie,
			startPath:  "/api/v1/auth/oauth/linuxdo/start",
			setup: func(t *testing.T) (*AuthHandler, func(*gin.Context)) {
				h := newLinuxDoOAuthTestHandler(t, false, config.LinuxDoConnectConfig{
					Enabled:      true,
					ClientID:     "ld-cid",
					ClientSecret: "ld-sec",
					AuthorizeURL: "https://connect.linux.do/oauth2/authorize",
					RedirectURL:  "https://app.example/api/v1/auth/oauth/linuxdo/callback",
				})
				h.SetOAuthRedirectRedisClient(rdb)
				return h, h.LinuxDoOAuthStart
			},
		},
		{
			provider:   "oidc",
			cookieName: oidcOAuthRedirectCookie,
			startPath:  "/api/v1/auth/oauth/oidc/start",
			setup: func(t *testing.T) (*AuthHandler, func(*gin.Context)) {
				h := newOIDCOAuthTestHandler(t, false, config.OIDCConnectConfig{
					Enabled:      true,
					ClientID:     "oidc-cid",
					ClientSecret: "oidc-sec",
					IssuerURL:    "https://issuer.example.com",
					AuthorizeURL: "https://issuer.example.com/authorize",
					RedirectURL:  "https://app.example/api/v1/auth/oauth/oidc/callback",
				})
				h.SetOAuthRedirectRedisClient(rdb)
				return h, h.OIDCOAuthStart
			},
		},
		{
			provider:   "dingtalk",
			cookieName: dingTalkOAuthRedirectCookie,
			startPath:  "/api/v1/auth/oauth/dingtalk/start",
			setup: func(t *testing.T) (*AuthHandler, func(*gin.Context)) {
				cfg := &config.Config{
					DingTalk: config.DingTalkConnectConfig{
						Enabled:             true,
						DingTalkAppKind:     "internal_app",
						ClientID:            "dt-cid",
						ClientSecret:        "dt-sec",
						AuthorizeURL:        "https://login.dingtalk.com/oauth2/auth",
						TokenURL:            "https://api.dingtalk.com/v1.0/oauth2/userAccessToken",
						UserInfoURL:         "https://api.dingtalk.com/v1.0/contact/users/me",
						RedirectURL:         "https://app.example/api/v1/auth/oauth/dingtalk/callback",
						FrontendRedirectURL: "/auth/dingtalk/callback",
					},
				}
				settings := service.NewSettingService(dingTalkTestSettingRepo{}, cfg)
				authSvc := service.NewAuthService(nil, nil, nil, nil, cfg, settings, nil, nil, nil, nil, nil, nil, nil)
				h := &AuthHandler{authService: authSvc, settingSvc: settings, cfg: cfg}
				h.SetOAuthRedirectRedisClient(rdb)
				return h, h.DingTalkOAuthStart
			},
		},
		{
			provider:   "wechat",
			cookieName: wechatOAuthRedirectCookieName,
			startPath:  "/api/v1/auth/oauth/wechat/start",
			setup: func(t *testing.T) (*AuthHandler, func(*gin.Context)) {
				h, client := newWeChatOAuthTestHandlerWithSettings(t, false, map[string]string{
					service.SettingKeyWeChatConnectEnabled:             "true",
					service.SettingKeyWeChatConnectAppID:               "wx-app",
					service.SettingKeyWeChatConnectAppSecret:           "wx-sec",
					service.SettingKeyWeChatConnectMode:                "open",
					service.SettingKeyWeChatConnectScopes:              "snsapi_login",
					service.SettingKeyWeChatConnectRedirectURL:         "https://app.example/api/v1/auth/oauth/wechat/callback",
					service.SettingKeyWeChatConnectFrontendRedirectURL: "/auth/wechat/callback",
				})
				t.Cleanup(func() { _ = client.Close() })
				h.SetOAuthRedirectRedisClient(rdb)
				return h, h.WeChatOAuthStart
			},
		},
	}

	for _, tc := range cases {
		t.Run("provider/"+tc.provider, func(t *testing.T) {
			h, startFn := tc.setup(t)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, tc.startPath+"?redirect="+url.QueryEscape(longRedirect), nil)
			startFn(c)

			require.Equal(t, http.StatusFound, rec.Code)
			state := extractQueryParamFromLocation(t, rec.Header().Get("Location"), "state")

			ck := findCookie(rec.Result().Cookies(), tc.cookieName)
			require.NotNil(t, ck, "missing redirect cookie %s", tc.cookieName)
			require.Less(t, len(ck.String()), 300, "long redirect cookie must be compact server-side ref")
			decoded := decodeCookieValueForTest(t, ck.Value)
			require.True(t, strings.HasPrefix(decoded, oauthRedirectRefPrefix), "expected server-side ref prefix, got %q", decoded)

			// Simulate callback reading the redirect cookie with matching (provider, state).
			cbCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
			cbReq := httptest.NewRequest(http.MethodGet, "/callback", nil)
			cbReq.AddCookie(ck)
			cbCtx.Request = cbReq

			resolved := h.resolveOAuthRedirectFromCookie(cbCtx, tc.cookieName, tc.provider, state)
			require.Equal(t, longRedirect, resolved)

			// Replaying the same cookie fails (one-time server-side consume).
			replayed := h.resolveOAuthRedirectFromCookie(cbCtx, tc.cookieName, tc.provider, state)
			require.Empty(t, replayed)
		})
	}
}

func TestOAuthLongMCPRedirect_GitHubEndToEndViaRedisAndMemoryStoreIsolation(t *testing.T) {
	ctx := context.Background()
	longRedirect := buildLongMCPOAuthRedirect(3600)

	// End-to-end GitHub Start -> Redis server-side store -> Callback -> raw fragment single-layer decode.
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	handler, client := newOAuthPendingFlowTestHandler(t, false)
	handler.SetOAuthRedirectRedisClient(rdb)
	_, err := client.User.Create().
		SetEmail("gh-long@example.com").
		SetUsername("gh_long").
		SetPasswordHash("hash").
		SetRole(service.RoleUser).
		SetStatus(service.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	installGitHubOAuthFixture(t, handler, "gh-long-code", false, http.StatusOK, `[
		{"email":"gh-long@example.com","primary":true,"verified":true}
	]`)

	startRec := httptest.NewRecorder()
	startCtx, _ := gin.CreateTestContext(startRec)
	startCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/start?redirect="+url.QueryEscape(longRedirect), nil)
	handler.GitHubOAuthStart(startCtx)
	require.Equal(t, http.StatusFound, startRec.Code)
	state := extractQueryParamFromLocation(t, startRec.Header().Get("Location"), "state")

	redirectCookie := findCookie(startRec.Result().Cookies(), emailOAuthRedirectCookie)
	require.NotNil(t, redirectCookie)
	require.Less(t, len(redirectCookie.String()), 300)

	cbRec := httptest.NewRecorder()
	cbCtx, _ := gin.CreateTestContext(cbRec)
	cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/callback?code=gh-long-code&state="+url.QueryEscape(state), nil)
	for _, ck := range startRec.Result().Cookies() {
		if ck.MaxAge >= 0 {
			cbReq.AddCookie(ck)
		}
	}
	cbCtx.Request = cbReq
	handler.GitHubOAuthCallback(cbCtx)

	require.Equal(t, http.StatusFound, cbRec.Code)
	rawHash, values := parseBrowserHashFromRawLocation(t, cbRec.Header().Get("Location"))
	require.NotContains(t, rawHash, "redirect=%252F")
	require.Equal(t, longRedirect, values.Get("redirect"))

	// Verify memory fallback store isolation & one-time semantics when Redis is nil.
	mem := newMemoryOAuthRedirectStore()
	memTok, err := mem.Store(ctx, "dingtalk", "dt-state", longRedirect, time.Minute)
	require.NoError(t, err)

	_, ok, err := mem.Consume(ctx, memTok, "wechat", "dt-state")
	require.NoError(t, err)
	require.False(t, ok)

	_, ok, err = mem.Consume(ctx, memTok, "dingtalk", "wrong-state")
	require.NoError(t, err)
	require.False(t, ok)

	got, ok, err := mem.Consume(ctx, memTok, "dingtalk", "dt-state")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, longRedirect, got)

	_, ok, err = mem.Consume(ctx, memTok, "dingtalk", "dt-state")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestOAuthRedirectCookieInlineBoundaryAndConcurrentConsume(t *testing.T) {
	ctx := context.Background()

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	h := &AuthHandler{}
	h.SetOAuthRedirectRedisClient(rdb)

	exactInline := buildLongMCPOAuthRedirect(oauthRedirectCookieInlineMaxLen)
	require.Len(t, exactInline, oauthRedirectCookieInlineMaxLen)
	overInline := buildLongMCPOAuthRedirect(oauthRedirectCookieInlineMaxLen + 1)
	require.Len(t, overInline, oauthRedirectCookieInlineMaxLen+1)
	exactMax := buildLongMCPOAuthRedirect(oauthMaxRedirectLen)
	require.Len(t, exactMax, oauthMaxRedirectLen)
	overMax := buildLongMCPOAuthRedirect(oauthMaxRedirectLen + 1)
	require.Len(t, overMax, oauthMaxRedirectLen+1)

	t.Run("inline_1536_accepted_and_not_spilled", func(t *testing.T) {
		encoded, err := h.encodeOAuthRedirectCookieValue(ctx, "github", "st-1536", exactInline)
		require.NoError(t, err)
		require.Equal(t, exactInline, decodeCookieValueForTest(t, encoded))

		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := httptest.NewRequest(http.MethodGet, "/callback", nil)
		req.AddCookie(&http.Cookie{Name: emailOAuthRedirectCookie, Value: encoded})
		c.Request = req
		require.Equal(t, exactInline, h.resolveOAuthRedirectFromCookie(c, emailOAuthRedirectCookie, "github", "st-1536"))
	})

	t.Run("tampered_inline_1537_rejected_on_read", func(t *testing.T) {
		// Simulate an attacker forging an inline 1537-byte cookie to bypass server-side state-bound storage.
		tamperedVal := encodeCookieValue(overInline)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := httptest.NewRequest(http.MethodGet, "/callback", nil)
		req.AddCookie(&http.Cookie{Name: emailOAuthRedirectCookie, Value: tamperedVal})
		c.Request = req
		require.Empty(t, h.resolveOAuthRedirectFromCookie(c, emailOAuthRedirectCookie, "github", "st-1537"))
	})

	t.Run("legitimate_1537_and_8192_spilled_and_8193_rejected", func(t *testing.T) {
		for _, want := range []string{overInline, exactMax} {
			encoded, err := h.encodeOAuthRedirectCookieValue(ctx, "linuxdo", "st-spill", want)
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(decodeCookieValueForTest(t, encoded), oauthRedirectRefPrefix))

			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			req := httptest.NewRequest(http.MethodGet, "/callback", nil)
			req.AddCookie(&http.Cookie{Name: linuxDoOAuthRedirectCookie, Value: encoded})
			c.Request = req
			require.Equal(t, want, h.resolveOAuthRedirectFromCookie(c, linuxDoOAuthRedirectCookie, "linuxdo", "st-spill"))
		}

		encodedOverMax, err := h.encodeOAuthRedirectCookieValue(ctx, "linuxdo", "st-overmax", overMax)
		require.NoError(t, err)
		require.Empty(t, encodedOverMax)
	})

	t.Run("concurrent_one_time_consume_redis_and_memory", func(t *testing.T) {
		stores := []struct {
			name  string
			store oauthRedirectStore
		}{
			{"redis", newRedisOAuthRedirectStore(rdb)},
			{"memory", newMemoryOAuthRedirectStore()},
		}
		for _, sc := range stores {
			t.Run(sc.name, func(t *testing.T) {
				tok, err := sc.store.Store(ctx, "oidc", "st-race", overInline, time.Minute)
				require.NoError(t, err)

				const workers = 16
				var wins atomic.Int32
				startCh := make(chan struct{})
				var wg sync.WaitGroup
				wg.Add(workers)
				for range workers {
					go func() {
						defer wg.Done()
						<-startCh
						got, ok, consumeErr := sc.store.Consume(ctx, tok, "oidc", "st-race")
						require.NoError(t, consumeErr)
						if ok {
							require.Equal(t, overInline, got)
							wins.Add(1)
						} else {
							require.Empty(t, got)
						}
					}()
				}
				close(startCh)
				wg.Wait()
				require.Equal(t, int32(1), wins.Load(), "server-side redirect must be consumed strictly once")
			})
		}
	})
}
