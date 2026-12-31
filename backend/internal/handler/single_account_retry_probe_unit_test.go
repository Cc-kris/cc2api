//go:build unit

package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// bucketRecordingSchedulerCache records which platform buckets are read during request handling.
type bucketRecordingSchedulerCache struct {
	*fakeSchedulerCache
	mu        sync.Mutex
	platforms []string
}

func (c *bucketRecordingSchedulerCache) GetSnapshot(ctx context.Context, bucket service.SchedulerBucket) ([]*service.Account, bool, error) {
	c.mu.Lock()
	c.platforms = append(c.platforms, bucket.Platform)
	c.mu.Unlock()
	return c.fakeSchedulerCache.GetSnapshot(ctx, bucket)
}

func (c *bucketRecordingSchedulerCache) readPlatforms() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.platforms...)
}

type singleProbeRecordingUpstream struct {
	calls atomic.Int32
	body  string
}

func (u *singleProbeRecordingUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func (u *singleProbeRecordingUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func TestSingleAntigravityProbe_GeminiAndAnthropicGroupsDoNotReadAntigravityBucket(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("gemini_native_group_skips_antigravity_bucket", func(t *testing.T) {
		groupID := int64(9301)
		accountID := int64(9302)
		group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive}
		account := &service.Account{
			ID:            accountID,
			Name:          "gemini-native-1",
			Platform:      service.PlatformGemini,
			Type:          service.AccountTypeAPIKey,
			Credentials:   map[string]any{"api_key": "gk-test", "base_url": "https://generativelanguage.googleapis.com"},
			Concurrency:   2,
			Priority:      1,
			Status:        service.StatusActive,
			Schedulable:   true,
			AccountGroups: []service.AccountGroup{{AccountID: accountID, GroupID: groupID}},
		}
		cache := &bucketRecordingSchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{account}}}
		h, cleanup := newTestGatewayHandlerWithSchedulerCache(t, group, cache)
		defer cleanup()

		upstream := &singleProbeRecordingUpstream{body: `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}]}`}
		h.geminiCompatService = service.NewGeminiMessagesCompatService(nil, nil, nil, nil, nil, nil, upstream, nil, &config.Config{
			Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false, AllowInsecureHTTP: true}},
		})

		router := gin.New()
		router.POST("/v1beta/models/*modelAction", func(c *gin.Context) {
			apiKey := &service.APIKey{
				ID: 9303, UserID: 9304, GroupID: &groupID, Group: group, Status: service.StatusActive,
				User: &service.User{ID: 9304, Concurrency: 10, Balance: 100},
			}
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})
			h.GeminiV1BetaModels(c)
		})

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewBufferString(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, int32(1), upstream.calls.Load())
		platforms := cache.readPlatforms()
		require.NotEmpty(t, platforms)
		require.NotContains(t, platforms, service.PlatformAntigravity)
	})

	t.Run("messages_on_anthropic_group_skips_antigravity_bucket", func(t *testing.T) {
		groupID := int64(9401)
		accountID := int64(9402)
		group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
		account := &service.Account{
			ID:            accountID,
			Name:          "claude-1",
			Platform:      service.PlatformAnthropic,
			Type:          service.AccountTypeAPIKey,
			Credentials:   map[string]any{"api_key": "sk-test", "intercept_warmup_requests": true},
			Concurrency:   2,
			Priority:      1,
			Status:        service.StatusActive,
			Schedulable:   true,
			AccountGroups: []service.AccountGroup{{AccountID: accountID, GroupID: groupID}},
		}
		cache := &bucketRecordingSchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{account}}}
		h, cleanup := newTestGatewayHandlerWithSchedulerCache(t, group, cache)
		defer cleanup()

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"Warmup"}]}]}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group))
		c.Request = req

		apiKey := &service.APIKey{
			ID: 9403, UserID: 9404, GroupID: &groupID, Group: group, Status: service.StatusActive,
			User: &service.User{ID: 9404, Concurrency: 10, Balance: 100},
		}
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

		h.Messages(c)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		platforms := cache.readPlatforms()
		require.NotEmpty(t, platforms)
		require.NotContains(t, platforms, service.PlatformAntigravity)
	})
}
