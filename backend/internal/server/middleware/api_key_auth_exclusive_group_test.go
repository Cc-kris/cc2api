//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type exclusiveAuthCache struct{ entry *service.APIKeyAuthCacheEntry }

func (c *exclusiveAuthCache) GetCreateAttemptCount(context.Context, int64) (int, error) {
	return 0, nil
}
func (c *exclusiveAuthCache) IncrementCreateAttemptCount(context.Context, int64) error { return nil }
func (c *exclusiveAuthCache) IncrementCreateCount(context.Context, int64, time.Duration) (int64, error) {
	return 0, nil
}
func (c *exclusiveAuthCache) IncrementDailyUsage(context.Context, string) error { return nil }
func (c *exclusiveAuthCache) SetDailyUsageExpiry(context.Context, string, time.Duration) error {
	return nil
}
func (c *exclusiveAuthCache) GetAuthCache(context.Context, string) (*service.APIKeyAuthCacheEntry, error) {
	return c.entry, nil
}
func (c *exclusiveAuthCache) SetAuthCache(_ context.Context, _ string, entry *service.APIKeyAuthCacheEntry, _ time.Duration) error {
	c.entry = entry
	return nil
}
func (c *exclusiveAuthCache) DeleteAuthCache(context.Context, string) error {
	c.entry = nil
	return nil
}
func (c *exclusiveAuthCache) PublishAuthCacheInvalidation(context.Context, string) error { return nil }
func (c *exclusiveAuthCache) SubscribeAuthCacheInvalidation(context.Context, func(string)) error {
	return nil
}

func exclusiveGroupAPIKey(allowed []int64, restricted, exclusive bool, subscription string) *service.APIKey {
	user := &service.User{ID: 7, Role: service.RoleUser, Status: service.StatusActive, Balance: 10, Concurrency: 3, AllowedGroups: allowed, RestrictPublicGroups: restricted}
	group := &service.Group{ID: 202, Name: "exclusive", Status: service.StatusActive, IsExclusive: exclusive, SubscriptionType: subscription, Hydrated: true}
	return &service.APIKey{ID: 100, UserID: user.ID, Key: "exclusive-test-key", Status: service.StatusActive, User: user, Group: group, GroupID: &group.ID}
}

func exclusiveGroupRouter(t *testing.T, apiKey *service.APIKey, google bool, cfg *config.Config, calls *atomic.Int32, marked *bool) *gin.Engine {
	t.Helper()
	repo := &stubApiKeyRepo{getByKey: func(ctx context.Context, key string) (*service.APIKey, error) {
		calls.Add(1)
		if key != apiKey.Key {
			return nil, service.ErrAPIKeyNotFound
		}
		clone := *apiKey
		return &clone, nil
	}}
	cache := &exclusiveAuthCache{}
	cfg.APIKeyAuth.L2TTLSeconds = 60
	apiKeyService := service.NewAPIKeyService(repo, nil, nil, nil, nil, cache, cfg)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Next(); *marked = service.HasOpsClientBusinessLimited(c) })
	if google {
		r.Use(APIKeyAuthWithSubscriptionGoogle(apiKeyService, nil, cfg))
	} else {
		r.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeyService, nil, cfg)))
	}
	r.GET("/t", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	return r
}

func doExclusiveRequest(r http.Handler, key string, google bool) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/t", nil)
	if google {
		req.Header.Set("x-goog-api-key", key)
	} else {
		req.Header.Set("x-api-key", key)
	}
	r.ServeHTTP(w, req)
	return w
}

func TestAPIKeyAuthRejectsExclusiveGroupWhenUserNoLongerAllowed(t *testing.T) {
	apiKey := exclusiveGroupAPIKey(nil, false, true, "")
	cfg := &config.Config{RunMode: config.RunModeSimple, APIKeyAuth: config.APIKeyAuthCacheConfig{L1Size: 10, L1TTLSeconds: 60}}
	var calls atomic.Int32
	var marked bool
	r := exclusiveGroupRouter(t, apiKey, false, cfg, &calls, &marked)
	w := doExclusiveRequest(r, apiKey.Key, false)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), "GROUP_NOT_ALLOWED")
	require.Eventually(t, func() bool { return calls.Load() == 1 }, time.Second, time.Millisecond)
	w = doExclusiveRequest(r, apiKey.Key, false)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), "GROUP_NOT_ALLOWED")
	require.True(t, marked)
	require.Equal(t, int32(1), calls.Load(), "second rejection must use the auth cache")
}

func TestAPIKeyAuthAllowsExclusiveGroupWhenStillAllowed(t *testing.T) {
	apiKey := exclusiveGroupAPIKey([]int64{202}, false, true, "")
	cfg := &config.Config{RunMode: config.RunModeSimple}
	var calls atomic.Int32
	var marked bool
	r := exclusiveGroupRouter(t, apiKey, false, cfg, &calls, &marked)
	w := doExclusiveRequest(r, apiKey.Key, false)
	require.Equal(t, http.StatusOK, w.Code)
	require.False(t, marked)
}

func TestAPIKeyAuthRejectsRestrictedPublicGroup(t *testing.T) {
	apiKey := exclusiveGroupAPIKey(nil, true, false, "")
	cfg := &config.Config{RunMode: config.RunModeSimple}
	var calls atomic.Int32
	var marked bool
	r := exclusiveGroupRouter(t, apiKey, false, cfg, &calls, &marked)
	w := doExclusiveRequest(r, apiKey.Key, false)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), "GROUP_NOT_ALLOWED")
	require.True(t, marked)
}

func TestAPIKeyAuthSkipsExclusiveGroupCheckForSubscription(t *testing.T) {
	apiKey := exclusiveGroupAPIKey(nil, false, true, service.SubscriptionTypeSubscription)
	cfg := &config.Config{RunMode: config.RunModeStandard}
	var calls atomic.Int32
	var marked bool
	r := exclusiveGroupRouter(t, apiKey, false, cfg, &calls, &marked)
	w := doExclusiveRequest(r, apiKey.Key, false)
	require.NotEqual(t, http.StatusForbidden, w.Code)
	require.NotContains(t, w.Body.String(), "GROUP_NOT_ALLOWED")
}

func TestApiKeyAuthGoogleRejectsExclusiveGroupWhenNoLongerAllowed(t *testing.T) {
	apiKey := exclusiveGroupAPIKey(nil, false, true, "")
	cfg := &config.Config{RunMode: config.RunModeSimple}
	var calls atomic.Int32
	var marked bool
	r := exclusiveGroupRouter(t, apiKey, true, cfg, &calls, &marked)
	w := doExclusiveRequest(r, apiKey.Key, true)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), "API Key 所属专属分组不再允许当前用户使用")
	require.True(t, marked)
}
