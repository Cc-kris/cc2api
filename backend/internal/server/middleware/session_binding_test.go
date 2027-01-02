//go:build unit

package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSessionBindingContextFollowsForwardedIPSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name           string
		trustForwarded bool
		trustedProxies []string
		wantIP         string
	}{
		{name: "enabled switch takes over raw headers", trustForwarded: true, wantIP: "1.2.3.4"},
		{name: "disabled switch ignores untrusted headers", trustForwarded: false, wantIP: "127.0.0.1"},
		{name: "disabled switch uses configured Gin proxy", trustForwarded: false, trustedProxies: []string{"127.0.0.1"}, wantIP: "1.2.3.4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.SetTrustForwardedIPForAPIKeyACL(tc.trustForwarded)

			r := gin.New()
			require.NoError(t, r.SetTrustedProxies(tc.trustedProxies))
			r.Use(SessionBindingContext(cfg))
			r.GET("/t", func(c *gin.Context) {
				binding := service.SessionBindingFromContext(c.Request.Context())
				require.NotNil(t, binding)
				require.Equal(t, tc.wantIP, binding.IP)
				require.Equal(t, "test-agent", binding.UserAgent)
				require.Equal(t, tc.wantIP, SecurityClientIP(c))
				require.Equal(t, tc.wantIP, ip.GetClientIP(c))
				c.Status(200)
			})

			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/t", nil)
			req.RemoteAddr = "127.0.0.1:54321"
			req.Header.Set("X-Real-IP", "1.2.3.4")
			req.Header.Set("X-Forwarded-For", "1.2.3.4")
			req.Header.Set("User-Agent", "test-agent")
			r.ServeHTTP(w, req)

			require.Equal(t, 200, w.Code)
		})
	}
}

func TestSessionBindingContextSnapshotsForwardedModeAndHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{}
	cfg.SetForwardedClientIPSettings(true, []string{"X-Initial-IP"})

	r := gin.New()
	require.NoError(t, r.SetTrustedProxies(nil))
	r.Use(SessionBindingContext(cfg))
	r.GET("/t", func(c *gin.Context) {
		binding := service.SessionBindingFromContext(c.Request.Context())
		require.NotNil(t, binding)
		require.Equal(t, "1.2.3.4", binding.IP)

		cfg.SetForwardedClientIPSettings(false, []string{"X-Changed-IP"})
		require.Equal(t, "1.2.3.4", ip.GetSecurityClientIP(c, false))
		require.Equal(t, "1.2.3.4", SecurityClientIP(c))
		c.Status(200)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/t", nil)
	req.RemoteAddr = "9.9.9.9:12345"
	req.Header.Set("X-Initial-IP", "1.2.3.4")
	req.Header.Set("X-Changed-IP", "4.4.4.4")
	req.Header.Set("X-Real-IP", "8.8.8.8")
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
	runtimeSettings := cfg.ForwardedClientIPSettings()
	require.False(t, runtimeSettings.TrustForwardedIP)
	require.Equal(t, []string{"X-Changed-IP"}, runtimeSettings.Headers)
}

func TestSecurityClientIPFallsBackWithoutInjectedBinding(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	require.NoError(t, r.SetTrustedProxies(nil))
	r.GET("/t", func(c *gin.Context) {
		c.String(200, SecurityClientIP(c))
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/t", nil)
	req.RemoteAddr = "9.9.9.9:12345"
	req.Header.Set("X-Real-IP", "1.2.3.4")
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
	require.Equal(t, "9.9.9.9", w.Body.String())
}

type sessionBindingSettingRepoStub struct {
	service.SettingRepository
	values map[string]string
}

func (s *sessionBindingSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := s.values[key]; ok {
		return v, nil
	}
	return "", service.ErrSettingNotFound
}

type sessionBindingRefreshCacheStub struct {
	mu              sync.Mutex
	tokens          map[string]*service.RefreshTokenData
	familyTokens    map[string]map[string]struct{}
	revokedFamilies []string
	consumeErr      error
}

func newSessionBindingRefreshCacheStub() *sessionBindingRefreshCacheStub {
	return &sessionBindingRefreshCacheStub{
		tokens:       make(map[string]*service.RefreshTokenData),
		familyTokens: make(map[string]map[string]struct{}),
	}
}

func (s *sessionBindingRefreshCacheStub) StoreRefreshToken(_ context.Context, tokenHash string, data *service.RefreshTokenData, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	clone := *data
	s.tokens[tokenHash] = &clone
	return nil
}

func (s *sessionBindingRefreshCacheStub) GetRefreshToken(_ context.Context, tokenHash string) (*service.RefreshTokenData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.tokens[tokenHash]
	if !ok {
		return nil, service.ErrRefreshTokenNotFound
	}
	clone := *data
	return &clone, nil
}

func (s *sessionBindingRefreshCacheStub) DeleteRefreshToken(_ context.Context, tokenHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, tokenHash)
	for _, tokenSet := range s.familyTokens {
		delete(tokenSet, tokenHash)
	}
	return nil
}

func (s *sessionBindingRefreshCacheStub) ConsumeRefreshToken(_ context.Context, tokenHash string) (*service.RefreshTokenData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.consumeErr != nil {
		return nil, s.consumeErr
	}
	data, ok := s.tokens[tokenHash]
	if !ok {
		return nil, service.ErrRefreshTokenNotFound
	}
	delete(s.tokens, tokenHash)
	for _, tokenSet := range s.familyTokens {
		delete(tokenSet, tokenHash)
	}
	clone := *data
	return &clone, nil
}

func (s *sessionBindingRefreshCacheStub) DeleteUserRefreshTokens(_ context.Context, _ int64) error {
	return nil
}

func (s *sessionBindingRefreshCacheStub) DeleteTokenFamily(_ context.Context, familyID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revokedFamilies = append(s.revokedFamilies, familyID)
	for tokenHash := range s.familyTokens[familyID] {
		delete(s.tokens, tokenHash)
	}
	delete(s.familyTokens, familyID)
	return nil
}

func (s *sessionBindingRefreshCacheStub) AddToUserTokenSet(_ context.Context, _ int64, _ string, _ time.Duration) error {
	return nil
}

func (s *sessionBindingRefreshCacheStub) AddToFamilyTokenSet(_ context.Context, familyID, tokenHash string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.familyTokens[familyID] == nil {
		s.familyTokens[familyID] = make(map[string]struct{})
	}
	s.familyTokens[familyID][tokenHash] = struct{}{}
	return nil
}

func (s *sessionBindingRefreshCacheStub) GetUserTokenHashes(_ context.Context, _ int64) ([]string, error) {
	return nil, nil
}

func (s *sessionBindingRefreshCacheStub) GetFamilyTokenHashes(_ context.Context, familyID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for h := range s.familyTokens[familyID] {
		out = append(out, h)
	}
	return out, nil
}

func (s *sessionBindingRefreshCacheStub) IsTokenInFamily(_ context.Context, familyID, tokenHash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.familyTokens[familyID][tokenHash]
	return ok, nil
}

func TestRequestSessionBindingPrefersInjectedBinding(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{}
	cfg.SetTrustForwardedIPForAPIKeyACL(true)

	r := gin.New()
	require.NoError(t, r.SetTrustedProxies(nil))
	r.Use(SessionBindingContext(cfg))
	r.GET("/t", func(c *gin.Context) {
		issued := &service.SessionBinding{IP: "1.2.3.4", UserAgent: "test-agent"}
		require.Equal(t, issued.Hash(), requestSessionBinding(c).Hash())
		c.Status(200)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/t", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("X-Real-IP", "1.2.3.4")
	req.Header.Set("User-Agent", "test-agent")
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
}

func TestJWTAuthSessionBindingEnforcement(t *testing.T) {
	gin.SetMode(gin.TestMode)

	user := &service.User{
		ID:                   10,
		Email:                "user@example.com",
		Role:                 service.RoleUser,
		Status:               service.StatusActive,
		Concurrency:          2,
		TokenVersion:         1,
		TokenVersionResolved: true,
	}
	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:                   "test-jwt-secret-32bytes-long!!!",
			AccessTokenExpireMinutes: 60,
			RefreshTokenExpireDays:   7,
		},
	}
	cfg.SetTrustForwardedIPForAPIKeyACL(false)

	userRepo := &stubJWTUserRepo{users: map[int64]*service.User{user.ID: user}}
	userSvc := service.NewUserService(userRepo, nil, nil, nil)

	t.Run("enabled_ip_mismatch_rejects_revokes_family_and_audits", func(t *testing.T) {
		refreshCache := newSessionBindingRefreshCacheStub()
		settingSvc := service.NewSettingService(&sessionBindingSettingRepoStub{
			values: map[string]string{service.SettingKeySessionBindingEnabled: "true"},
		}, cfg)
		auditSvc, auditRepo := newTestAuditService()
		authSvc := service.NewAuthService(nil, userRepo, nil, refreshCache, cfg, settingSvc, nil, nil, nil, nil, nil, nil, nil)

		issueCtx := service.WithSessionBinding(context.Background(), &service.SessionBinding{
			IP:        "10.0.0.1",
			UserAgent: "Chrome/120",
		})
		pair, err := authSvc.GenerateTokenPair(issueCtx, user, "")
		require.NoError(t, err)

		claims, err := authSvc.ValidateToken(pair.AccessToken)
		require.NoError(t, err)
		require.NotEmpty(t, claims.SessionID)
		require.NotEmpty(t, claims.BindingHash)

		r := gin.New()
		require.NoError(t, r.SetTrustedProxies(nil))
		r.Use(SessionBindingContext(cfg))
		r.Use(gin.HandlerFunc(NewJWTAuthMiddleware(authSvc, userSvc, settingSvc, auditSvc)))
		r.GET("/api/v1/user/profile", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"sid": c.GetString(ContextKeySessionID)})
		})

		// Same IP and UA succeeds
		wOK := httptest.NewRecorder()
		reqOK := httptest.NewRequest(http.MethodGet, "/api/v1/user/profile", nil)
		reqOK.RemoteAddr = "10.0.0.1:40000"
		reqOK.Header.Set("User-Agent", "Chrome/120")
		reqOK.Header.Set("Authorization", "Bearer "+pair.AccessToken)
		r.ServeHTTP(wOK, reqOK)
		require.Equal(t, http.StatusOK, wOK.Code)
		var okBody map[string]string
		require.NoError(t, json.Unmarshal(wOK.Body.Bytes(), &okBody))
		require.Equal(t, claims.SessionID, okBody["sid"])

		// Different IP fails with 401 SESSION_BINDING_MISMATCH, revokes family, and records audit
		wFail := httptest.NewRecorder()
		reqFail := httptest.NewRequest(http.MethodGet, "/api/v1/user/profile", nil)
		reqFail.RemoteAddr = "10.0.0.2:40001"
		reqFail.Header.Set("User-Agent", "Chrome/120")
		reqFail.Header.Set("Authorization", "Bearer "+pair.AccessToken)
		r.ServeHTTP(wFail, reqFail)

		require.Equal(t, http.StatusUnauthorized, wFail.Code)
		var errBody ErrorResponse
		require.NoError(t, json.Unmarshal(wFail.Body.Bytes(), &errBody))
		require.Equal(t, "SESSION_BINDING_MISMATCH", errBody.Code)

		// Refresh token family is revoked
		_, refreshErr := authSvc.RefreshTokenPair(issueCtx, pair.RefreshToken)
		require.ErrorIs(t, refreshErr, service.ErrRefreshTokenInvalid)
		require.Contains(t, refreshCache.revokedFamilies, claims.SessionID)

		// Audit log recorded with auth.session_binding.mismatch
		auditSvc.Stop()
		logs := auditRepo.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, service.AuditActionSessionBindingMismatch, logs[0].Action)
		require.Equal(t, "10.0.0.2", logs[0].ClientIP)
		require.Equal(t, "/api/v1/user/profile", logs[0].Path)
		require.Equal(t, http.StatusUnauthorized, logs[0].StatusCode)
		require.NotNil(t, logs[0].ActorUserID)
		require.Equal(t, user.ID, *logs[0].ActorUserID)
	})

	t.Run("legacy_token_without_binding_hash_allowed_when_enabled", func(t *testing.T) {
		settingSvc := service.NewSettingService(&sessionBindingSettingRepoStub{
			values: map[string]string{service.SettingKeySessionBindingEnabled: "true"},
		}, cfg)
		authSvc := service.NewAuthService(nil, userRepo, nil, nil, cfg, settingSvc, nil, nil, nil, nil, nil, nil, nil)

		// Issue token without SessionBinding in context -> empty BindingHash
		legacyToken, err := authSvc.GenerateToken(context.Background(), user)
		require.NoError(t, err)
		claims, err := authSvc.ValidateToken(legacyToken)
		require.NoError(t, err)
		require.Empty(t, claims.BindingHash)

		r := gin.New()
		require.NoError(t, r.SetTrustedProxies(nil))
		r.Use(SessionBindingContext(cfg))
		r.Use(gin.HandlerFunc(NewJWTAuthMiddleware(authSvc, userSvc, settingSvc, nil)))
		r.GET("/api/v1/user/profile", func(c *gin.Context) {
			c.Status(http.StatusOK)
		})

		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/user/profile", nil)
		req.RemoteAddr = "10.0.0.9:40002"
		req.Header.Set("User-Agent", "Safari/17")
		req.Header.Set("Authorization", "Bearer "+legacyToken)
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("disabled_allows_ip_change", func(t *testing.T) {
		// Empty setting repo -> default false
		settingSvc := service.NewSettingService(&sessionBindingSettingRepoStub{values: map[string]string{}}, cfg)
		authSvc := service.NewAuthService(nil, userRepo, nil, nil, cfg, settingSvc, nil, nil, nil, nil, nil, nil, nil)

		issueCtx := service.WithSessionBinding(context.Background(), &service.SessionBinding{
			IP:        "10.0.0.1",
			UserAgent: "Chrome/120",
		})
		token, err := authSvc.GenerateToken(issueCtx, user)
		require.NoError(t, err)

		r := gin.New()
		require.NoError(t, r.SetTrustedProxies(nil))
		r.Use(SessionBindingContext(cfg))
		r.Use(gin.HandlerFunc(NewJWTAuthMiddleware(authSvc, userSvc, settingSvc, nil)))
		r.GET("/api/v1/user/profile", func(c *gin.Context) {
			c.Status(http.StatusOK)
		})

		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/user/profile", nil)
		req.RemoteAddr = "10.0.0.99:40003"
		req.Header.Set("User-Agent", "Firefox/121")
		req.Header.Set("Authorization", "Bearer "+token)
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
	})
}

func TestAdminAuthSessionBindingPreservesOpsRoleOrder(t *testing.T) {
	gin.SetMode(gin.TestMode)

	opsUser := &service.User{
		ID:                   7,
		Email:                "ops@example.com",
		Role:                 "ops",
		Status:               service.StatusActive,
		Concurrency:          1,
		TokenVersion:         1,
		TokenVersionResolved: true,
	}
	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:                   "test-jwt-secret-32bytes-long!!!",
			AccessTokenExpireMinutes: 60,
			RefreshTokenExpireDays:   7,
		},
	}
	userRepo := &stubJWTUserRepo{users: map[int64]*service.User{opsUser.ID: opsUser}}
	userSvc := service.NewUserService(userRepo, nil, nil, nil)
	refreshCache := newSessionBindingRefreshCacheStub()
	settingSvc := service.NewSettingService(&sessionBindingSettingRepoStub{
		values: map[string]string{service.SettingKeySessionBindingEnabled: "true"},
	}, cfg)
	auditSvc, auditRepo := newTestAuditService()
	authSvc := service.NewAuthService(nil, userRepo, nil, refreshCache, cfg, settingSvc, nil, nil, nil, nil, nil, nil, nil)

	issueCtx := service.WithSessionBinding(context.Background(), &service.SessionBinding{
		IP:        "10.0.1.1",
		UserAgent: "OpsBrowser/1.0",
	})
	pair, err := authSvc.GenerateTokenPair(issueCtx, opsUser, "")
	require.NoError(t, err)

	r := gin.New()
	require.NoError(t, r.SetTrustedProxies(nil))
	r.Use(SessionBindingContext(cfg))
	r.Use(gin.HandlerFunc(NewAdminAuthMiddleware(authSvc, userSvc, settingSvc, auditSvc)))
	r.GET("/api/v1/admin/ops/unified-errors/export", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"role": c.GetString(string(ContextKeyUserRole)), "sid": c.GetString(ContextKeySessionID)})
	})
	r.GET("/api/v1/admin/users", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	// Matching fingerprint: ops role allowed on export path
	wAllowed := httptest.NewRecorder()
	reqAllowed := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/unified-errors/export", nil)
	reqAllowed.RemoteAddr = "10.0.1.1:50000"
	reqAllowed.Header.Set("User-Agent", "OpsBrowser/1.0")
	reqAllowed.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	r.ServeHTTP(wAllowed, reqAllowed)
	require.Equal(t, http.StatusOK, wAllowed.Code)

	// Matching fingerprint: ops role still receives 403 on non-ops admin path
	wForbidden := httptest.NewRecorder()
	reqForbidden := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
	reqForbidden.RemoteAddr = "10.0.1.1:50001"
	reqForbidden.Header.Set("User-Agent", "OpsBrowser/1.0")
	reqForbidden.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	r.ServeHTTP(wForbidden, reqForbidden)
	require.Equal(t, http.StatusForbidden, wForbidden.Code)

	// Mismatched fingerprint on non-ops admin path: session binding runs BEFORE role check -> 401
	wMismatch := httptest.NewRecorder()
	reqMismatch := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
	reqMismatch.RemoteAddr = "10.0.1.2:50002"
	reqMismatch.Header.Set("User-Agent", "OpsBrowser/1.0")
	reqMismatch.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	r.ServeHTTP(wMismatch, reqMismatch)
	require.Equal(t, http.StatusUnauthorized, wMismatch.Code)
	require.Contains(t, wMismatch.Body.String(), "SESSION_BINDING_MISMATCH")

	auditSvc.Stop()
	logs := auditRepo.snapshot()
	require.Len(t, logs, 1)
	require.Equal(t, service.AuditActionSessionBindingMismatch, logs[0].Action)
	require.Equal(t, "10.0.1.2", logs[0].ClientIP)
}
