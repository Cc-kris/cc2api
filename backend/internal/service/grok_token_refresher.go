package service

import (
	"context"
	"encoding/binary"
	"errors"
	"hash/fnv"
	"strings"
	"time"
)

const (
	grokTokenRefreshSkew      = time.Hour
	grokTokenRefreshJitterMax = 3 * time.Minute
	grokTokenRefreshWindowMin = 30 * time.Minute
)

type GrokTokenRefresher struct {
	grokOAuthService GrokOAuthTokenService
}

func NewGrokTokenRefresher(grokOAuthService GrokOAuthTokenService) *GrokTokenRefresher {
	return &GrokTokenRefresher{grokOAuthService: grokOAuthService}
}

func (r *GrokTokenRefresher) CacheKey(account *Account) string {
	return GrokTokenCacheKey(account)
}

func (r *GrokTokenRefresher) CanRefresh(account *Account) bool {
	return account != nil && account.Platform == PlatformGrok && account.Type == AccountTypeOAuth &&
		strings.TrimSpace(account.GetGrokRefreshToken()) != ""
}

func (r *GrokTokenRefresher) NeedsRefresh(account *Account, refreshWindow time.Duration) bool {
	if account == nil || strings.TrimSpace(account.GetGrokRefreshToken()) == "" {
		return false
	}
	if strings.TrimSpace(account.GetGrokAccessToken()) == "" {
		return true
	}
	expiresAt := account.GetCredentialAsTime("expires_at")
	if expiresAt == nil {
		return true
	}
	if refreshWindow < grokTokenRefreshSkew {
		refreshWindow = grokTokenRefreshSkew
	}
	return time.Until(*expiresAt) < grokTokenRefreshWindowWithJitter(account.ID, refreshWindow)
}

// Spread simultaneous prewarming across accounts without introducing random
// behavior or delaying refresh beyond the useful window.
func grokTokenRefreshWindowWithJitter(accountID int64, window time.Duration) time.Duration {
	if accountID <= 0 || window <= grokTokenRefreshWindowMin {
		return window
	}
	var key [8]byte
	binary.LittleEndian.PutUint64(key[:], uint64(accountID))
	hash := fnv.New32a()
	_, _ = hash.Write(key[:])
	jitter := time.Duration(hash.Sum32()%uint32(grokTokenRefreshJitterMax/time.Second)) * time.Second
	if adjusted := window - jitter; adjusted > grokTokenRefreshWindowMin {
		return adjusted
	}
	return grokTokenRefreshWindowMin
}

func (r *GrokTokenRefresher) Refresh(ctx context.Context, account *Account) (map[string]any, error) {
	if r == nil || r.grokOAuthService == nil {
		return nil, errors.New("grok oauth service is not configured")
	}
	tokenInfo, err := r.grokOAuthService.RefreshAccountToken(ctx, account)
	if err != nil {
		return nil, err
	}
	newCredentials := r.grokOAuthService.BuildAccountCredentials(tokenInfo)
	newCredentials = MergeCredentials(account.Credentials, newCredentials)
	if baseURL := strings.TrimSpace(account.GetCredential("base_url")); baseURL != "" {
		newCredentials["base_url"] = baseURL
	}
	return newCredentials, nil
}
