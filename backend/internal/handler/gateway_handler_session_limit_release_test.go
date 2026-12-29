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

	mu           sync.Mutex
	active       map[int64]map[string]int // >0 表示待确认引用计数；0 表示已确认
	unregCalls   map[int64][]string
	confirmCalls map[int64][]string
	registerErr  error
	lastUnregOK  bool
}

func newRecordingSessionLimitCache() *recordingSessionLimitCache {
	return &recordingSessionLimitCache{
		active:       make(map[int64]map[string]int),
		unregCalls:   make(map[int64][]string),
		confirmCalls: make(map[int64][]string),
	}
}

func (c *recordingSessionLimitCache) RegisterSession(ctx context.Context, accountID int64, sessionUUID string, maxSessions int, idleTimeout time.Duration) (bool, error) {
	allowed, _, err := c.RegisterSessionLease(ctx, accountID, sessionUUID, maxSessions, idleTimeout)
	return allowed, err
}

func (c *recordingSessionLimitCache) RegisterSessionLease(_ context.Context, accountID int64, sessionUUID string, maxSessions int, _ time.Duration) (bool, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.registerErr != nil {
		return true, false, c.registerErr
	}
	if c.active[accountID] == nil {
		c.active[accountID] = make(map[string]int)
	}
	if pending, exists := c.active[accountID][sessionUUID]; exists {
		if pending > 0 {
			c.active[accountID][sessionUUID] = pending + 1
			return true, true, nil
		}
		return true, false, nil
	}
	if len(c.active[accountID]) >= maxSessions {
		return false, false, nil
	}
	c.active[accountID][sessionUUID] = 1
	return true, true, nil
}

func (c *recordingSessionLimitCache) ConfirmSession(_ context.Context, accountID int64, sessionUUID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.confirmCalls[accountID] = append(c.confirmCalls[accountID], sessionUUID)
	if c.active[accountID] != nil {
		if _, exists := c.active[accountID][sessionUUID]; exists {
			c.active[accountID][sessionUUID] = 0
		}
	}
	return nil
}

func (c *recordingSessionLimitCache) UnregisterSession(ctx context.Context, accountID int64, sessionUUID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, hasDeadline := ctx.Deadline()
	c.lastUnregOK = ctx != nil && ctx.Err() == nil && hasDeadline
	c.unregCalls[accountID] = append(c.unregCalls[accountID], sessionUUID)
	if c.active[accountID] != nil {
		if pending, exists := c.active[accountID][sessionUUID]; exists && pending > 0 {
			if pending-1 <= 0 {
				delete(c.active[accountID], sessionUUID)
			} else {
				c.active[accountID][sessionUUID] = pending - 1
			}
		}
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

func (c *recordingSessionLimitCache) confirmCount(accountID int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.confirmCalls[accountID])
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
			c, rec := newSessionTestMessagesContext(group, body)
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
			if tc.cancelReq {
				require.Equal(t, statusClientClosedRequest, rec.Code)
				require.Empty(t, rec.Body.String())
			}
		})
	}
}

func TestGatewayHandlerMessages_SessionLimitRelease_ConfirmedSessionSurvivesSubsequentFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(2104)
	group := &service.Group{
		ID:       groupID,
		Hydrated: true,
		Platform: service.PlatformAnthropic,
		Status:   service.StatusActive,
	}
	acc := newSessionTestAnthropicOAuthAccount(1401, groupID, 1)
	sessionCache := newRecordingSessionLimitCache()

	var attempt int
	upstream := &scriptedSessionHTTPUpstream{
		handler: func(_ *http.Request, _ int64) (*http.Response, error) {
			attempt++
			if attempt == 1 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"msg_ok","type":"message","usage":{"input_tokens":5,"output_tokens":3}}`)),
				}, nil
			}
			return nil, errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`)
		},
	}

	h, cleanup := newSessionReleaseTestHandler(t, group, []*service.Account{acc}, sessionCache, upstream)
	defer cleanup()

	body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"metadata":{"user_id":"user_1_session_keepme"},"messages":[{"role":"user","content":"hi"}]}`)

	// 请求 A 成功，确认会话 S
	c1, rec1 := newSessionTestMessagesContext(group, body)
	h.Messages(c1)
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Equal(t, 1, sessionCache.activeCount(acc.ID))
	require.Equal(t, 1, sessionCache.confirmCount(acc.ID))

	// 请求 B 复用同一会话 S 但失败，不得删除原有有效会话
	c2, rec2 := newSessionTestMessagesContext(group, body)
	h.Messages(c2)
	require.Equal(t, http.StatusBadGateway, rec2.Code)
	require.Equal(t, 1, sessionCache.activeCount(acc.ID), "已成功会话 S 再次请求失败后原有会话仍必须存在")
	require.Equal(t, 0, sessionCache.unregCount(acc.ID), "复用已确认会话失败时不得触发 UnregisterSession")
}

func TestGatewayHandlerMessages_SessionLimitRelease_FailOpenDoesNotRelease(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(2105)
	group := &service.Group{
		ID:       groupID,
		Hydrated: true,
		Platform: service.PlatformAnthropic,
		Status:   service.StatusActive,
	}
	acc := newSessionTestAnthropicOAuthAccount(1501, groupID, 1)
	sessionCache := newRecordingSessionLimitCache()
	sessionCache.registerErr = errors.New("redis unavailable")

	upstream := &scriptedSessionHTTPUpstream{
		handler: func(_ *http.Request, _ int64) (*http.Response, error) {
			return nil, errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`)
		},
	}

	h, cleanup := newSessionReleaseTestHandler(t, group, []*service.Account{acc}, sessionCache, upstream)
	defer cleanup()

	body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"metadata":{"user_id":"user_1_session_failopen"},"messages":[{"role":"user","content":"hi"}]}`)
	c, _ := newSessionTestMessagesContext(group, body)
	h.Messages(c)

	require.Equal(t, 0, sessionCache.unregCount(acc.ID), "注册缓存报错 fail-open 时不得触发释放")
}

func TestGatewayHandlerMessages_SessionLimitRelease_ConcurrentSameSessionOneSucceedsOneFails(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name           string
		firstReqFails  bool
	}{
		{name: "second_fails_first_succeeds", firstReqFails: false},
		{name: "first_fails_second_succeeds", firstReqFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupID := int64(2106)
			group := &service.Group{
				ID:       groupID,
				Hydrated: true,
				Platform: service.PlatformAnthropic,
				Status:   service.StatusActive,
			}
			acc := newSessionTestAnthropicOAuthAccount(1601, groupID, 1)
			sessionCache := newRecordingSessionLimitCache()

			var mu sync.Mutex
			arrived := 0
			bothEntered := make(chan struct{})
			unblockWinner := make(chan struct{})

			upstream := &scriptedSessionHTTPUpstream{
				handler: func(_ *http.Request, _ int64) (*http.Response, error) {
					mu.Lock()
					arrived++
					myIdx := arrived
					if arrived == 2 {
						close(bothEntered)
					}
					mu.Unlock()

					<-bothEntered
					shouldFail := (myIdx == 1 && tc.firstReqFails) || (myIdx == 2 && !tc.firstReqFails)
					if shouldFail {
						return nil, errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`)
					}
					<-unblockWinner
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"id":"msg_concurrent","type":"message","usage":{"input_tokens":5,"output_tokens":3}}`)),
					}, nil
				},
			}

			h, cleanup := newSessionReleaseTestHandler(t, group, []*service.Account{acc}, sessionCache, upstream)
			defer cleanup()

			body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"metadata":{"user_id":"user_1_session_concurrent"},"messages":[{"role":"user","content":"hi"}]}`)
			c1, rec1 := newSessionTestMessagesContext(group, body)
			c2, rec2 := newSessionTestMessagesContext(group, body)

			failDone := make(chan struct{})
			winDone := make(chan struct{})

			runOne := func(c *gin.Context, rec *httptest.ResponseRecorder, isFailGuess bool) {
				h.Messages(c)
				if rec.Code == http.StatusOK {
					close(winDone)
				} else {
					close(failDone)
				}
				_ = isFailGuess
			}

			go runOne(c1, rec1, tc.firstReqFails)
			go runOne(c2, rec2, !tc.firstReqFails)

			<-bothEntered
			<-failDone
			// 失败请求已返回并完成释放，但成功请求仍在途，会话必须仍存在
			require.Equal(t, 1, sessionCache.activeCount(acc.ID), "并发请求 B 失败时不得删除仍在运行中的 A 的会话")

			close(unblockWinner)
			<-winDone
			require.Equal(t, 1, sessionCache.activeCount(acc.ID), "最终成功请求确认后，会话必须依然存在")
			require.GreaterOrEqual(t, sessionCache.confirmCount(acc.ID), 1)
		})
	}
}

func TestGatewayHandlerCountTokens_SessionLimitReleaseDoesNotDeleteMessagesSession(t *testing.T) {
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
		handler: func(req *http.Request, _ int64) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/count_tokens") {
				return nil, errors.New("dial tcp timeout")
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"msg_ok","type":"message","usage":{"input_tokens":5,"output_tokens":3}}`)),
			}, nil
		},
	}

	h, cleanup := newSessionReleaseTestHandler(t, group, []*service.Account{acc}, sessionCache, upstream)
	defer cleanup()

	// 先由 Messages 在该账号上建立有效会话
	msgBody := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"metadata":{"user_id":"user_1_session_cnt123"},"messages":[{"role":"user","content":"hi"}]}`)
	msgCtx, msgRec := newSessionTestMessagesContext(group, msgBody)
	h.Messages(msgCtx)
	require.Equal(t, http.StatusOK, msgRec.Code)
	require.Equal(t, 1, sessionCache.activeCount(acc.ID))

	// 同会话 CountTokens 失败：走 SelectAccountForModel 未注册会话槽，绝不可误删 Messages 已建立的会话
	cntBody := []byte(`{"model":"claude-sonnet-4-5","metadata":{"user_id":"user_1_session_cnt123"},"messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(cntBody))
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

	require.Equal(t, 0, sessionCache.unregCount(acc.ID), "CountTokens 未注册会话槽，失败时绝不得调用 ReleaseAccountSession")
	require.Equal(t, 1, sessionCache.activeCount(acc.ID), "Messages 已建立的有效会话必须保留")
}

func newSessionContinuationTestFixture(
	t *testing.T,
	accounts []*service.Account,
	steps map[int64][]streamBillingUpstreamStep,
	sessionCache service.SessionLimitCache,
) (*GatewayHandler, *service.Group, *service.APIKey, func()) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	groupID := int64(2190)
	for _, acc := range accounts {
		acc.AccountGroups = []service.AccountGroup{{AccountID: acc.ID, GroupID: groupID}}
	}
	group := &service.Group{
		ID:                 groupID,
		Hydrated:           true,
		Platform:           service.PlatformAnthropic,
		Status:             service.StatusActive,
		RateMultiplier:     1,
		FailoverOnAnyError: true,
	}
	cfg := &config.Config{
		RunMode: config.RunModeSimple,
		Default: config.DefaultConfig{RateMultiplier: 1},
		Gateway: config.GatewayConfig{
			MaxLineSize:                1 << 20,
			MaxAccountSwitches:         3,
			FailoverOnAnyError:         true,
			FailoverSameAccountRetries: 0,
		},
		Security: config.SecurityConfig{
			URLAllowlist: config.URLAllowlistConfig{Enabled: false, AllowInsecureHTTP: true},
		},
	}

	upstream := newStreamBillingUpstream(steps)
	schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: accounts}, nil, nil, nil, nil)
	billingRepo := newStreamBillingRepo()
	usageRepo := &streamBillingUsageLogRepo{}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)

	gwSvc := service.NewGatewayService(
		nil, &streamBillingGroupRepo{group: group}, usageRepo, billingRepo,
		nil, nil, nil, nil, cfg, schedulerSnapshot, nil,
		service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
		nil, upstream, &service.DeferredService{}, nil, sessionCache, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	h := &GatewayHandler{
		gatewayService:           gwSvc,
		billingCacheService:      billingCacheSvc,
		concurrencyHelper:        NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		cfg:                      cfg,
		maxAccountSwitches:       3,
		maxAccountSwitchesGemini: 3,
	}
	apiKey := &service.APIKey{
		ID:      3190,
		UserID:  4190,
		GroupID: &groupID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 4190, Concurrency: 10, Balance: 100, Status: service.StatusActive},
		Group:   group,
	}
	return h, group, apiKey, func() { billingCacheSvc.Stop() }
}

func TestGatewayHandlerMessages_StreamContinuationExhaustedPreservesBilledSessionSlot(t *testing.T) {
	accA := newSessionTestAnthropicOAuthAccount(1701, 2190, 1)
	accB := newSessionTestAnthropicOAuthAccount(1702, 2190, 2)
	sessionCache := newRecordingSessionLimitCache()
	failBody := `{"type":"error","error":{"type":"api_error","message":"upstream boom"}}`

	h, group, apiKey, cleanup := newSessionContinuationTestFixture(t, []*service.Account{accA, accB}, map[int64][]streamBillingUpstreamStep{
		accA.ID: {{body: continuationInterruptedAttemptSSE(), readErr: io.ErrUnexpectedEOF}},
		accB.ID: {{status: http.StatusInternalServerError, body: failBody}},
	}, sessionCache)
	defer cleanup()

	body := []byte(`{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":true,"metadata":{"user_id":"user_1_session_cont_msg"},"messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group))
	c.Request = req
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

	h.Messages(c)

	require.Contains(t, rec.Body.String(), "Hello from A. ")
	require.Equal(t, 1, sessionCache.activeCount(accA.ID), "流式续写耗尽后已计量计费归属账号 A 的会话槽必须保留")
	require.Equal(t, 0, sessionCache.unregCount(accA.ID), "已计量归属账号 A 不得被提前释放")
	require.Equal(t, 1, sessionCache.confirmCount(accA.ID), "已计量归属账号 A 应确认会话")
	require.Equal(t, 0, sessionCache.activeCount(accB.ID), "未计量失败账号 B 的会话槽必须释放")
	require.Equal(t, 1, sessionCache.unregCount(accB.ID))
}

func TestGatewayHandlerMessages_StreamContinuationSuccessReleasesPreviousCandidateAndKeepsFinalAccount(t *testing.T) {
	accA := newSessionTestAnthropicOAuthAccount(1711, 2190, 1)
	accB := newSessionTestAnthropicOAuthAccount(1712, 2190, 2)
	sessionCache := newRecordingSessionLimitCache()

	h, group, apiKey, cleanup := newSessionContinuationTestFixture(t, []*service.Account{accA, accB}, map[int64][]streamBillingUpstreamStep{
		accA.ID: {{body: continuationInterruptedAttemptSSE(), readErr: io.ErrUnexpectedEOF}},
		accB.ID: {{body: continuationCompletedAttemptSSE()}},
	}, sessionCache)
	defer cleanup()

	body := []byte(`{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":true,"metadata":{"user_id":"user_1_session_cont_win"},"messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group))
	c.Request = req
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

	h.Messages(c)

	require.Contains(t, rec.Body.String(), "And B finishes.")
	require.Equal(t, 0, sessionCache.activeCount(accA.ID), "B 接管最终计费后，先前的候选账号 A 应在退出时释放")
	require.Equal(t, 1, sessionCache.unregCount(accA.ID))
	require.Equal(t, 1, sessionCache.activeCount(accB.ID), "最终成功账号 B 的会话槽必须保留并确认")
	require.Equal(t, 1, sessionCache.confirmCount(accB.ID))
}

func TestGatewayHandlerResponses_StreamContinuationExhaustedPreservesBilledSessionSlot(t *testing.T) {
	accA := newSessionTestAnthropicOAuthAccount(1721, 2190, 1)
	accB := newSessionTestAnthropicOAuthAccount(1722, 2190, 2)
	sessionCache := newRecordingSessionLimitCache()
	failBody := `{"type":"error","error":{"type":"api_error","message":"upstream boom"}}`

	h, group, apiKey, cleanup := newSessionContinuationTestFixture(t, []*service.Account{accA, accB}, map[int64][]streamBillingUpstreamStep{
		accA.ID: {{body: responsesContinuationAttemptSSE("msg_A", "ALPHA ", false), readErr: io.ErrUnexpectedEOF}},
		accB.ID: {{status: http.StatusInternalServerError, body: failBody}},
	}, sessionCache)
	defer cleanup()

	body := []byte(`{"model":"claude-sonnet-4-6","max_output_tokens":1024,"stream":true,"input":"hello"}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, group)
	ctx = context.WithValue(ctx, ctxkey.RequestID, "responses-cont-session-1")
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

	h.Responses(c)

	require.Contains(t, rec.Body.String(), `"delta":"ALPHA "`)
	require.Equal(t, 1, sessionCache.activeCount(accA.ID), "Responses 流式续写耗尽后已计量归属账号 A 的会话槽必须保留")
	require.Equal(t, 0, sessionCache.unregCount(accA.ID), "Responses 已计量归属账号 A 不得提前释放")
	require.Equal(t, 1, sessionCache.confirmCount(accA.ID))
	require.Equal(t, 0, sessionCache.activeCount(accB.ID), "Responses 未计量失败账号 B 的会话槽必须释放")
	require.Equal(t, 1, sessionCache.unregCount(accB.ID))
}
