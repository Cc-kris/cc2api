//go:build unit

package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type sessionBindingTestRefreshCache struct {
	mu              sync.Mutex
	tokens          map[string]*RefreshTokenData
	familyTokens    map[string]map[string]struct{}
	revokedFamilies []string
	consumeErr      error
}

func newSessionBindingTestRefreshCache() *sessionBindingTestRefreshCache {
	return &sessionBindingTestRefreshCache{
		tokens:       make(map[string]*RefreshTokenData),
		familyTokens: make(map[string]map[string]struct{}),
	}
}

func (c *sessionBindingTestRefreshCache) StoreRefreshToken(_ context.Context, tokenHash string, data *RefreshTokenData, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	clone := *data
	c.tokens[tokenHash] = &clone
	return nil
}

func (c *sessionBindingTestRefreshCache) GetRefreshToken(_ context.Context, tokenHash string) (*RefreshTokenData, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.tokens[tokenHash]
	if !ok {
		return nil, ErrRefreshTokenNotFound
	}
	clone := *data
	return &clone, nil
}

func (c *sessionBindingTestRefreshCache) DeleteRefreshToken(_ context.Context, tokenHash string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tokens, tokenHash)
	for _, tokenSet := range c.familyTokens {
		delete(tokenSet, tokenHash)
	}
	return nil
}

func (c *sessionBindingTestRefreshCache) ConsumeRefreshToken(_ context.Context, tokenHash string) (*RefreshTokenData, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.consumeErr != nil {
		return nil, c.consumeErr
	}
	data, ok := c.tokens[tokenHash]
	if !ok {
		return nil, ErrRefreshTokenNotFound
	}
	delete(c.tokens, tokenHash)
	for _, tokenSet := range c.familyTokens {
		delete(tokenSet, tokenHash)
	}
	clone := *data
	return &clone, nil
}

func (c *sessionBindingTestRefreshCache) DeleteUserRefreshTokens(_ context.Context, _ int64) error {
	return nil
}

func (c *sessionBindingTestRefreshCache) DeleteTokenFamily(_ context.Context, familyID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.revokedFamilies = append(c.revokedFamilies, familyID)
	for tokenHash := range c.familyTokens[familyID] {
		delete(c.tokens, tokenHash)
	}
	delete(c.familyTokens, familyID)
	return nil
}

func (c *sessionBindingTestRefreshCache) AddToUserTokenSet(_ context.Context, _ int64, _ string, _ time.Duration) error {
	return nil
}

func (c *sessionBindingTestRefreshCache) AddToFamilyTokenSet(_ context.Context, familyID, tokenHash string, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.familyTokens[familyID] == nil {
		c.familyTokens[familyID] = make(map[string]struct{})
	}
	c.familyTokens[familyID][tokenHash] = struct{}{}
	return nil
}

func (c *sessionBindingTestRefreshCache) GetUserTokenHashes(_ context.Context, _ int64) ([]string, error) {
	return nil, nil
}

func (c *sessionBindingTestRefreshCache) GetFamilyTokenHashes(_ context.Context, familyID string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for h := range c.familyTokens[familyID] {
		out = append(out, h)
	}
	return out, nil
}

func (c *sessionBindingTestRefreshCache) IsTokenInFamily(_ context.Context, familyID, tokenHash string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.familyTokens[familyID][tokenHash]
	return ok, nil
}

type sessionBindingTestUserRepo struct {
	UserRepository
	user *User
}

func (r *sessionBindingTestUserRepo) GetByID(_ context.Context, id int64) (*User, error) {
	if r.user == nil || r.user.ID != id {
		return nil, ErrUserNotFound
	}
	clone := *r.user
	return &clone, nil
}

func TestSettingService_IsSessionBindingEnabled_DefaultsFalse(t *testing.T) {
	cfg := &config.Config{}
	repo := &settingUpdateRepoStub{values: map[string]string{}}
	svc := NewSettingService(repo, cfg)

	require.False(t, svc.IsSessionBindingEnabled(context.Background()))

	repo.values[SettingKeySessionBindingEnabled] = "true"
	require.True(t, svc.IsSessionBindingEnabled(context.Background()))

	repo.values[SettingKeySessionBindingEnabled] = "false"
	require.False(t, svc.IsSessionBindingEnabled(context.Background()))
}

func TestAuthService_SessionBinding_TokenPairAndRefresh(t *testing.T) {
	user := &User{
		ID:                   42,
		Email:                "alice@example.com",
		Role:                 RoleUser,
		Status:               StatusActive,
		TokenVersion:         1,
		TokenVersionResolved: true,
	}
	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:                   "test-jwt-secret-32bytes-long!!!",
			AccessTokenExpireMinutes: 30,
			RefreshTokenExpireDays:   7,
		},
	}
	userRepo := &sessionBindingTestUserRepo{user: user}

	ctxA := WithSessionBinding(context.Background(), &SessionBinding{IP: "1.1.1.1", UserAgent: "AgentA"})
	ctxB := WithSessionBinding(context.Background(), &SessionBinding{IP: "2.2.2.2", UserAgent: "AgentA"})

	t.Run("mismatch_on_refresh_revokes_family_when_enabled", func(t *testing.T) {
		refreshCache := newSessionBindingTestRefreshCache()
		settingSvc := NewSettingService(&settingUpdateRepoStub{
			values: map[string]string{SettingKeySessionBindingEnabled: "true"},
		}, cfg)
		authSvc := NewAuthService(nil, userRepo, nil, refreshCache, cfg, settingSvc, nil, nil, nil, nil, nil, nil, nil)

		pair, err := authSvc.GenerateTokenPair(ctxA, user, "")
		require.NoError(t, err)

		claims, err := authSvc.ValidateToken(pair.AccessToken)
		require.NoError(t, err)
		require.NotEmpty(t, claims.SessionID)
		require.Equal(t, SessionBindingFromContext(ctxA).Hash(), claims.BindingHash)

		// Refresh from same IP/UA succeeds
		rotated, err := authSvc.RefreshTokenPair(ctxA, pair.RefreshToken)
		require.NoError(t, err)
		rotatedClaims, err := authSvc.ValidateToken(rotated.AccessToken)
		require.NoError(t, err)
		require.Equal(t, claims.SessionID, rotatedClaims.SessionID)
		require.Equal(t, claims.BindingHash, rotatedClaims.BindingHash)

		// Refresh from different IP fails and revokes family
		_, err = authSvc.RefreshTokenPair(ctxB, rotated.RefreshToken)
		require.ErrorIs(t, err, ErrSessionBindingMismatch)
		require.Contains(t, refreshCache.revokedFamilies, claims.SessionID)

		// Subsequent refresh from original IP also fails because family is revoked
		_, err = authSvc.RefreshTokenPair(ctxA, rotated.RefreshToken)
		require.ErrorIs(t, err, ErrRefreshTokenInvalid)
	})

	t.Run("legacy_refresh_without_binding_upgrades_to_bound_token", func(t *testing.T) {
		refreshCache := newSessionBindingTestRefreshCache()
		settingSvc := NewSettingService(&settingUpdateRepoStub{
			values: map[string]string{SettingKeySessionBindingEnabled: "true"},
		}, cfg)
		authSvc := NewAuthService(nil, userRepo, nil, refreshCache, cfg, settingSvc, nil, nil, nil, nil, nil, nil, nil)

		// Issued without SessionBinding in context (legacy token)
		legacyPair, err := authSvc.GenerateTokenPair(context.Background(), user, "")
		require.NoError(t, err)
		legacyClaims, err := authSvc.ValidateToken(legacyPair.AccessToken)
		require.NoError(t, err)
		require.Empty(t, legacyClaims.BindingHash)

		// Refresh with SessionBinding enabled and ctxA succeeds and binds new token
		upgraded, err := authSvc.RefreshTokenPair(ctxA, legacyPair.RefreshToken)
		require.NoError(t, err)
		upgradedClaims, err := authSvc.ValidateToken(upgraded.AccessToken)
		require.NoError(t, err)
		require.Equal(t, SessionBindingFromContext(ctxA).Hash(), upgradedClaims.BindingHash)
	})

	t.Run("disabled_allows_refresh_from_different_ip", func(t *testing.T) {
		refreshCache := newSessionBindingTestRefreshCache()
		settingSvc := NewSettingService(&settingUpdateRepoStub{
			values: map[string]string{},
		}, cfg)
		authSvc := NewAuthService(nil, userRepo, nil, refreshCache, cfg, settingSvc, nil, nil, nil, nil, nil, nil, nil)

		pair, err := authSvc.GenerateTokenPair(ctxA, user, "")
		require.NoError(t, err)

		rotated, err := authSvc.RefreshTokenPair(ctxB, pair.RefreshToken)
		require.NoError(t, err)
		require.NotEmpty(t, rotated.AccessToken)
	})

	t.Run("revoke_session_family_and_legacy_refresh_token_mismatch", func(t *testing.T) {
		refreshCache := newSessionBindingTestRefreshCache()
		settingSvc := NewSettingService(&settingUpdateRepoStub{
			values: map[string]string{SettingKeySessionBindingEnabled: "true"},
		}, cfg)
		authSvc := NewAuthService(nil, userRepo, nil, refreshCache, cfg, settingSvc, nil, nil, nil, nil, nil, nil, nil)

		require.NoError(t, authSvc.RevokeSessionFamily(context.Background(), ""))

		tokenA, err := authSvc.GenerateToken(ctxA, user)
		require.NoError(t, err)
		claimsA, err := authSvc.ValidateToken(tokenA)
		require.NoError(t, err)

		_, err = authSvc.RefreshToken(ctxB, tokenA)
		require.ErrorIs(t, err, ErrSessionBindingMismatch)
		require.Contains(t, refreshCache.revokedFamilies, claimsA.SessionID)
	})
}
