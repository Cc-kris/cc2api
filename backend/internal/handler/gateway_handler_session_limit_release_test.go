//go:build unit

package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type recordingSessionLimitCache struct {
	service.SessionLimitCache

	mu          sync.Mutex
	active      map[int64]map[string]struct{}
	unregCalls  map[int64][]string
	lastUnregOK bool
}

func newRecordingSessionLimitCache() *recordingSessionLimitCache {
	return &recordingSessionLimitCache{
		active:     make(map[int64]map[string]struct{}),
		unregCalls: make(map[int64][]string),
	}
}

func (c *recordingSessionLimitCache) RegisterSession(_ context.Context, accountID int64, sessionUUID string, maxSessions int, _ time.Duration) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active[accountID] == nil {
		c.active[accountID] = make(map[string]struct{})
	}
	if _, exists := c.active[accountID][sessionUUID]; exists {
		return true, nil
	}
	if len(c.active[accountID]) >= maxSessions {
		return false, nil
	}
	c.active[accountID][sessionUUID] = struct{}{}
	return true, nil
}

func (c *recordingSessionLimitCache) UnregisterSession(ctx context.Context, accountID int64, sessionUUID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, hasDeadline := ctx.Deadline()
	c.lastUnregOK = ctx != nil && ctx.Err() == nil && hasDeadline
	c.unregCalls[accountID] = append(c.unregCalls[accountID], sessionUUID)
	if c.active[accountID] != nil {
		delete(c.active[accountID], sessionUUID)
	}
	return nil
}

func (c *recordingSessionLimitCache) activeCount(accountID int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.active[accountID])
}

func (c *recordingSessionLimitCache) unregCount(accountID int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.unregCalls[accountID])
}

type scriptedSessionHTTPUpstream struct {
	handler func(req *http.Request, accountID int64) (*http.Response, error)
}

func (u *scriptedSessionHTTPUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	return u.handler(req, accountID)
}

func (u *scriptedSessionHTTPUpstream) DoWithTLS(req *http.Request, _ string, accountID int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.handler(req, accountID)
}

func newSessionReleaseTestHandler(
	t *testing.T,
	group *service.Group,
	accounts []*service.Account,
	sessionCache service.SessionLimitCache,
	upstream service.HTTPUpstream,
) (*GatewayHandler, func()) {
	t.Helper()

	cfg := &config.Config{
		RunMode: config.RunModeSimple,
		Gateway: config.GatewayConfig{
			MaxAccountSwitches: 3,
		},
		Security: config.SecurityConfig{
			URLAllowlist: config.URLAllowlistConfig{Enabled: false},
		},
	}
	schedulerCache := &fakeSchedulerCache{accounts: accounts}
	schedulerSnapshot := service.NewSchedulerSnapshotService(schedulerCache, nil, nil, nil, nil)

	gwSvc := service.NewGatewayService(
		nil,
		&fakeGroupRepo{group: group},
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		cfg,
		schedulerSnapshot,
		nil,
		nil,
		nil,
		nil,
		nil,
		upstream,
		nil,
		nil,
		sessionCache,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
	)

	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	concurrencySvc := service.NewConcurrencyService(&fakeConcurrencyCache{})
	concurrencyHelper := NewConcurrencyHelper(concurrencySvc, SSEPingFormatClaude, 0)

	h := &GatewayHandler{
		gatewayService:           gwSvc,
		billingCacheService:      billingCacheSvc,
		concurrencyHelper:        concurrencyHelper,
		cfg:                      cfg,
		maxAccountSwitches:       3,
		maxAccountSwitchesGemini: 1,
	}
	return h, func() { billingCacheSvc.Stop() }
}

func newSessionTestAnthropicOAuthAccount(id, groupID int64, priority int) *service.Account {
	return &service.Account{
		ID:          id,
		Name:        "anth-oauth",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "tok-test"},
		Extra:       map[string]any{"max_sessions": 1},
		Concurrency: 2,
		Priority:    priority,
		Status:      service.StatusActive,
		Schedulable: true,
		AccountGroups: []service.AccountGroup{
			{AccountID: id, GroupID: groupID},
		},
	}
}

func newSessionTestMessagesContext(group *service.Group, body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group))
	c.Request = req
	apiKey := &service.APIKey{
		ID:      3101,
		UserID:  4101,
		GroupID: &group.ID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 4101, Concurrency: 10, Balance: 100},
		Group:   group,
	}
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})
	return c, rec
}

func TestGatewayHandlerMessages_SessionLimitReleaseOnFailoverAndSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(2101)
	group := &service.Group{
		ID:       groupID,
		Hydrated: true,
		Platform: service.PlatformAnthropic,
		Status:   service.StatusActive,
	}
	acc1 := newSessionTestAnthropicOAuthAccount(1101, groupID, 1)
	acc2 := newSessionTestAnthropicOAuthAccount(1102, groupID, 2)
	sessionCache := newRecordingSessionLimitCache()

	upstream := &scriptedSessionHTTPUpstream{
		handler: func(_ *http.Request, accountID int64) (*http.Response, error) {
			if accountID == acc1.ID {
				return nil, errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"msg_ok","type":"message","usage":{"input_tokens":5,"output_tokens":3}}`)),
			}, nil
		},
	}

	h, cleanup := newSessionReleaseTestHandler(t, group, []*service.Account{acc1, acc2}, sessionCache, upstream)
	defer cleanup()

	body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"metadata":{"user_id":"user_1_session_abc123"},"messages":[{"role":"user","content":"hi"}]}`)
	c, rec := newSessionTestMessagesContext(group, body)

	h.Messages(c)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 0, sessionCache.activeCount(acc1.ID), "failover 失败账号的会话槽必须立即释放")
	require.Equal(t, 1, sessionCache.unregCount(acc1.ID))
	require.True(t, sessionCache.lastUnregOK, "释放必须使用未取消且有界的上下文")
	require.Equal(t, 1, sessionCache.activeCount(acc2.ID), "成功转发账号的会话槽应保留空闲超时语义")
	require.Equal(t, 0, sessionCache.unregCount(acc2.ID))
}

func TestGatewayHandlerMessages_SessionLimitReleaseOnFinalFailureAndClientCancel(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name      string
		cancelReq bool
		err       error
	}{
		{name: "final_transport_failure", err: errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`)},
		{name: "client_canceled", cancelReq: true, err: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupID := int64(2102)
			group := &service.Group{
				ID:       groupID,
				Hydrated: true,
				Platform: service.PlatformAnthropic,
				Status:   service.StatusActive,
			}
			acc := newSessionTestAnthropicOAuthAccount(1201, groupID, 1)
			sessionCache := newRecordingSessionLimitCache()

			var cancelFn context.CancelFunc
			upstream := &scriptedSessionHTTPUpstream{
				handler: func(_ *http.Request, _ int64) (*http.Response, error) {
					if tc.cancelReq && cancelFn != nil {
						cancelFn()
					}
					return nil, tc.err
				},
			}

			h, cleanup := newSessionReleaseTestHandler(t, group, []*service.Account{acc}, sessionCache, upstream)
			defer cleanup()

			body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"metadata":{"user_id":"user_1_session_fail999"},"messages":[{"role":"user","content":"hi"}]}`)
			c, _ := newSessionTestMessagesContext(group, body)
			if tc.cancelReq {
				ctx, cancel := context.WithCancel(c.Request.Context())
				cancelFn = cancel
				defer cancel()
				c.Request = c.Request.WithContext(ctx)
			}

			h.Messages(c)

			require.Equal(t, 0, sessionCache.activeCount(acc.ID), "最终失败/客户端中断必须释放会话槽")
			require.GreaterOrEqual(t, sessionCache.unregCount(acc.ID), 1)
			require.True(t, sessionCache.lastUnregOK, "客户端中断后仍必须以独立有界上下文完成释放")
		})
	}
}

func TestGatewayHandlerCountTokens_SessionLimitReleaseOnForwardFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(2103)
	group := &service.Group{
		ID:       groupID,
		Hydrated: true,
		Platform: service.PlatformAnthropic,
		Status:   service.StatusActive,
	}
	acc := newSessionTestAnthropicOAuthAccount(1301, groupID, 1)
	sessionCache := newRecordingSessionLimitCache()
	upstream := &scriptedSessionHTTPUpstream{
		handler: func(_ *http.Request, _ int64) (*http.Response, error) {
			return nil, errors.New("dial tcp timeout")
		},
	}

	h, cleanup := newSessionReleaseTestHandler(t, group, []*service.Account{acc}, sessionCache, upstream)
	defer cleanup()

	body := []byte(`{"model":"claude-sonnet-4-5","metadata":{"user_id":"user_1_session_cnt123"},"messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group))
	c.Request = req
	apiKey := &service.APIKey{
		ID:      3103,
		UserID:  4103,
		GroupID: &groupID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 4103, Concurrency: 10, Balance: 100},
		Group:   group,
	}
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

	h.CountTokens(c)

	require.Equal(t, 1, sessionCache.unregCount(acc.ID), "CountTokens 转发失败必须调用 ReleaseAccountSession")
	require.True(t, sessionCache.lastUnregOK)
}
