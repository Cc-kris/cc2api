package handler

// T16 逐例对照（只读来源：上游 45b51a8ac 的
// backend/internal/handler/grok_media_slots_test.go）。
//
// 本地已覆盖、此处不重复的部分：
//   - 源 TestGrokMediaLookupSlotLifecycle 的 normal / full / queue full /
//     cancel while waiting 与 mismatch（key/user/group）→ grok_media_owner_wire_test.go
//   - 源 TestGrokMediaEligibilityReleasesBeforeSwitch（switch / exhausted /
//     cancel during probe / prober panic）→ grok_media_task_failure_matrix_test.go
//   - 源 TestGrokMediaVideoCompletionStillClaimsBillingOnce → 本地上报路径用
//     ClaimGrokVideoBilled，由 groove_media_task_failure_matrix_test.go 的并发
//     done 轮询用例覆盖（本地不存在 prepareGrokVideoCompletionBilling 这个函数）。
//
// 这里补的是此前没有具名断言的缺口：其它任务隔离、lookup 上游 transport 错误、
// 上游 panic、上游取消，以及排到槽位后成功返回。
//
// 全部为合成夹具，不访问真实 provider。

import (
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
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	t16SlotGroupID int64 = 96000
	t16SlotOwnerID int64 = 96002
	t16SlotKeyID   int64 = 96003
	t16SlotUserID  int64 = 96004
	t16SlotTaskID        = "t16-slot-task"
	t16SlotOrigin        = "https://t16-media-slot-fixture.invalid"
)

type t16SlotBindingRepo struct {
	grokMediaCredentialBindingRepo
	owner  int64
	taskID string
}

func (r *t16SlotBindingRepo) GetGrokVideoTaskBinding(_ context.Context, _, _ int64, groupID *int64, taskID string) (*service.GrokVideoTaskBinding, error) {
	if groupID == nil || *groupID != t16SlotGroupID || taskID != r.taskID {
		return nil, service.ErrUsageLogNotFound
	}
	return &service.GrokVideoTaskBinding{AccountID: r.owner}, nil
}

type t16SlotCache struct {
	*concurrencyCacheMock
	mu                               sync.Mutex
	accountAcquires, accountReleases int
	userAcquires, userReleases       int
	accountCalls                     int
	denyAccountOnce                  bool
}

func newT16SlotCache() *t16SlotCache {
	c := &t16SlotCache{}
	c.concurrencyCacheMock = &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			c.mu.Lock()
			c.userAcquires++
			c.mu.Unlock()
			return true, nil
		},
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.accountCalls++
			if c.denyAccountOnce && c.accountCalls == 1 {
				return false, nil
			}
			c.accountAcquires++
			return true, nil
		},
	}
	return c
}

func (c *t16SlotCache) ReleaseAccountSlot(context.Context, int64, string) error {
	c.mu.Lock()
	c.accountReleases++
	c.mu.Unlock()
	return nil
}

func (c *t16SlotCache) ReleaseUserSlot(context.Context, int64, string) error {
	c.mu.Lock()
	c.userReleases++
	c.mu.Unlock()
	return nil
}

func (c *t16SlotCache) counts() (accountAcquires, accountReleases, accountCalls, userAcquires, userReleases int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accountAcquires, c.accountReleases, c.accountCalls, c.userAcquires, c.userReleases
}

func t16NewSlotHandler(t *testing.T, cache *t16SlotCache, repo *t16SlotBindingRepo, upstream ac57VideoUpstream) *OpenAIGatewayHandler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: t16SlotOwnerID, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		GroupIDs: []int64{t16SlotGroupID}, Priority: 1,
		Credentials: map[string]any{"api_key": "t16-fixture-key", "base_url": t16SlotOrigin},
	}}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.Scheduling.StickySessionWaitTimeout = 5 * time.Second
	cfg.Gateway.Scheduling.StickySessionMaxWaiting = 1
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	concurrency := service.NewConcurrencyService(cache)
	gateway := service.NewOpenAIGatewayService(accounts, repo, nil, nil, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	return NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)
}

func t16SlotStatusRequest(t *testing.T, ctx context.Context, taskID string) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/videos/"+taskID, nil)
	groupID := t16SlotGroupID
	c.Params = gin.Params{{Key: "request_id", Value: taskID}}
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID: t16SlotKeyID, GroupID: &groupID,
		Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true},
		User:  &service.User{ID: t16SlotUserID, Status: service.StatusActive},
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: t16SlotUserID, Concurrency: 1})
	return rec, c
}

func t16OKVideoResponse() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"` + t16SlotTaskID + `","status":"pending"}`)),
	}
}

// 上游 TestGrokMediaVideoLookupOwnerIsolation 的 task 子例。
func TestGrokT16ParityLookupIsolatesOtherTask(t *testing.T) {
	cache := newT16SlotCache()
	repo := &t16SlotBindingRepo{owner: t16SlotOwnerID, taskID: t16SlotTaskID}
	var dispatched int
	upstream := ac57VideoUpstream(func(*http.Request, string, int64, int) (*http.Response, error) {
		dispatched++
		return t16OKVideoResponse(), nil
	})
	h := t16NewSlotHandler(t, cache, repo, upstream)

	rec, c := t16SlotStatusRequest(t, t.Context(), "t16-other-task")
	h.GrokVideoStatus(c)

	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	acq, rel, calls, userAcq, userRel := cache.counts()
	require.Zero(t, acq, "another task's lookup must not acquire an account slot")
	require.Zero(t, rel)
	require.Zero(t, calls)
	require.Zero(t, userAcq, "another task's lookup must not acquire a user slot")
	require.Zero(t, userRel)
	require.Zero(t, dispatched, "another task's lookup must be denied before upstream dispatch")
}

// 上游 TestGrokMediaLookupSlotLifecycle 的 upstream error 子例：上游返回错误
// 仍必须恰好释放一次槽位。
func TestGrokT16ParityLookupReleasesSlotOnUpstreamError(t *testing.T) {
	cache := newT16SlotCache()
	repo := &t16SlotBindingRepo{owner: t16SlotOwnerID, taskID: t16SlotTaskID}
	var dispatched int
	upstream := ac57VideoUpstream(func(*http.Request, string, int64, int) (*http.Response, error) {
		dispatched++
		return nil, errors.New("synthetic upstream transport failure")
	})
	h := t16NewSlotHandler(t, cache, repo, upstream)

	rec, c := t16SlotStatusRequest(t, t.Context(), t16SlotTaskID)
	h.GrokVideoStatus(c)

	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	acq, rel, _, userAcq, userRel := cache.counts()
	require.Equal(t, 1, dispatched)
	require.Equal(t, 1, acq)
	require.Equal(t, 1, rel, "upstream failure must release the account slot exactly once")
	require.Equal(t, 1, userAcq)
	require.Equal(t, 1, userRel)
}

// 上游 TestGrokMediaLookupSlotLifecycle 的 panic 子例：上游 panic 被恢复，
// 槽位仍恰好释放一次。
func TestGrokT16ParityLookupReleasesSlotOnUpstreamPanic(t *testing.T) {
	cache := newT16SlotCache()
	repo := &t16SlotBindingRepo{owner: t16SlotOwnerID, taskID: t16SlotTaskID}
	upstream := ac57VideoUpstream(func(*http.Request, string, int64, int) (*http.Response, error) {
		panic("synthetic upstream panic")
	})
	h := t16NewSlotHandler(t, cache, repo, upstream)

	rec, c := t16SlotStatusRequest(t, t.Context(), t16SlotTaskID)
	h.GrokVideoStatus(c)

	acq, rel, _, userAcq, userRel := cache.counts()
	require.Equal(t, 1, acq)
	require.Equal(t, acq, rel, "a panicking upstream must release its acquired slot exactly once")
	require.Equal(t, userAcq, userRel)
	require.NotEqual(t, http.StatusOK, rec.Code)
}

// 上游 TestGrokMediaLookupSlotLifecycle 的 cancel 子例：请求在飞行中被取消，
// 上游只被调用一次，槽位只释放一次。
func TestGrokT16ParityLookupReleasesSlotOnCancel(t *testing.T) {
	cache := newT16SlotCache()
	repo := &t16SlotBindingRepo{owner: t16SlotOwnerID, taskID: t16SlotTaskID}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var dispatched int
	upstream := ac57VideoUpstream(func(*http.Request, string, int64, int) (*http.Response, error) {
		dispatched++
		cancel()
		return nil, context.Canceled
	})
	h := t16NewSlotHandler(t, cache, repo, upstream)

	rec, c := t16SlotStatusRequest(t, ctx, t16SlotTaskID)
	h.GrokVideoStatus(c)

	require.Equal(t, 1, dispatched, "a canceled lookup must not retry upstream")
	acq, rel, _, userAcq, userRel := cache.counts()
	require.Equal(t, 1, acq)
	require.Equal(t, 1, rel, "cancellation must release the account slot exactly once")
	require.Equal(t, userAcq, userRel)
	require.NotEqual(t, http.StatusNotFound, rec.Code)
}

// 上游 TestGrokMediaLookupSlotLifecycle 的 wait then acquired 子例：第一次
// 槽位检查失败、排到后再拿到槽位，最终正常返回且只释放一次。
func TestGrokT16ParityLookupWaitsThenAcquires(t *testing.T) {
	cache := newT16SlotCache()
	cache.denyAccountOnce = true
	repo := &t16SlotBindingRepo{owner: t16SlotOwnerID, taskID: t16SlotTaskID}
	var dispatched int
	upstream := ac57VideoUpstream(func(*http.Request, string, int64, int) (*http.Response, error) {
		dispatched++
		return t16OKVideoResponse(), nil
	})
	h := t16NewSlotHandler(t, cache, repo, upstream)

	rec, c := t16SlotStatusRequest(t, t.Context(), t16SlotTaskID)
	h.GrokVideoStatus(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	acq, rel, calls, userAcq, userRel := cache.counts()
	require.GreaterOrEqual(t, calls, 2, "the lookup must retry the account slot after waiting")
	require.Equal(t, 1, acq)
	require.Equal(t, 1, rel)
	require.Equal(t, 1, dispatched)
	require.Equal(t, userAcq, userRel, "lookups must not leak the user slot")
}
