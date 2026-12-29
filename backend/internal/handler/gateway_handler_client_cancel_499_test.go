package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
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

type cancelRecordingAccountRepo struct {
	service.AccountRepository

	mu            sync.Mutex
	tempUnschedID []int64
}

func (r *cancelRecordingAccountRepo) SetTempUnschedulable(_ context.Context, id int64, _ time.Time, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tempUnschedID = append(r.tempUnschedID, id)
	return nil
}

func (r *cancelRecordingAccountRepo) tempUnschedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.tempUnschedID)
}

type cancelTestUpstream struct {
	mu      sync.Mutex
	calls   map[int64]int
	handler func(req *http.Request, accountID int64) (*http.Response, error)
}

func (u *cancelTestUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls[accountID]++
	u.mu.Unlock()
	return u.handler(req, accountID)
}

func (u *cancelTestUpstream) DoWithTLS(req *http.Request, _ string, accountID int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.mu.Lock()
	u.calls[accountID]++
	u.mu.Unlock()
	return u.handler(req, accountID)
}

func (u *cancelTestUpstream) callCount(accountID int64) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[accountID]
}

// 回归用例 8：客户端取消时（Messages / ChatCompletions / Responses）
// 返回 499、不写伪 502、不生成通用 502 Ops 记录、不换号、不摘号。
func TestGatewayHandler_ClientCanceledReturns499No502NoOpsNoFailoverNoEviction(t *testing.T) {
	gin.SetMode(gin.TestMode)

	endpoints := []struct {
		name string
		path string
		body string
		call func(h *GatewayHandler, c *gin.Context)
	}{
		{
			name: "messages",
			path: "/v1/messages",
			body: `{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
			call: func(h *GatewayHandler, c *gin.Context) { h.Messages(c) },
		},
		{
			name: "chat_completions",
			path: "/v1/chat/completions",
			body: `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`,
			call: func(h *GatewayHandler, c *gin.Context) { h.ChatCompletions(c) },
		},
		{
			name: "responses",
			path: "/v1/responses",
			body: `{"model":"claude-sonnet-4-5","input":"hi"}`,
			call: func(h *GatewayHandler, c *gin.Context) { h.Responses(c) },
		},
	}

	errCases := []struct {
		name string
		err  error
	}{
		{name: "direct_canceled", err: context.Canceled},
		{name: "wrapped_url_canceled", err: &url.Error{Op: "Post", URL: "https://api.anthropic.com/v1/messages", Err: context.Canceled}},
	}

	for _, ep := range endpoints {
		for _, ec := range errCases {
			t.Run(ep.name+"_"+ec.name, func(t *testing.T) {
				groupID := int64(8201)
				accA := &service.Account{
					ID:          8211,
					Name:        "cancel-acc-a",
					Platform:    service.PlatformAnthropic,
					Type:        service.AccountTypeAPIKey,
					Credentials: map[string]any{"api_key": "sk-a", "base_url": "https://api.anthropic.com"},
					Concurrency: 5,
					Priority:    1,
					Status:      service.StatusActive,
					Schedulable: true,
					AccountGroups: []service.AccountGroup{
						{AccountID: 8211, GroupID: groupID},
					},
				}
				accB := &service.Account{
					ID:          8212,
					Name:        "cancel-acc-b",
					Platform:    service.PlatformAnthropic,
					Type:        service.AccountTypeAPIKey,
					Credentials: map[string]any{"api_key": "sk-b", "base_url": "https://api.anthropic.com"},
					Concurrency: 5,
					Priority:    2,
					Status:      service.StatusActive,
					Schedulable: true,
					AccountGroups: []service.AccountGroup{
						{AccountID: 8212, GroupID: groupID},
					},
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
						FailoverSameAccountRetries: 1,
					},
					Security: config.SecurityConfig{
						URLAllowlist: config.URLAllowlistConfig{Enabled: false, AllowInsecureHTTP: true},
					},
				}

				accountRepo := &cancelRecordingAccountRepo{}
				var cancelFn context.CancelFunc
				upstream := &cancelTestUpstream{
					calls: make(map[int64]int),
					handler: func(_ *http.Request, _ int64) (*http.Response, error) {
						if cancelFn != nil {
							cancelFn()
						}
						return nil, ec.err
					},
				}
				schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: []*service.Account{accA, accB}}, nil, nil, nil, nil)
				billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
				defer billingCacheSvc.Stop()

				gwSvc := service.NewGatewayService(
					accountRepo, &streamBillingGroupRepo{group: group}, &streamBillingUsageLogRepo{}, newStreamBillingRepo(),
					nil, nil, nil, nil, cfg, schedulerSnapshot, nil,
					service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
					nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				)
				h := &GatewayHandler{
					gatewayService:      gwSvc,
					billingCacheService: billingCacheSvc,
					concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{
						acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
						acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
					}), SSEPingFormatClaude, 0),
					cfg:                      cfg,
					maxAccountSwitches:       3,
					maxAccountSwitchesGemini: 3,
				}

				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				req := httptest.NewRequest(http.MethodPost, ep.path, bytes.NewReader([]byte(ep.body)))
				req.Header.Set("Content-Type", "application/json")
				reqCtx, cancel := context.WithCancel(context.WithValue(req.Context(), ctxkey.Group, group))
				cancelFn = cancel
				defer cancel()
				c.Request = req.WithContext(reqCtx)
				apiKey := &service.APIKey{
					ID:      8291,
					UserID:  9291,
					GroupID: &groupID,
					Status:  service.StatusActive,
					User:    &service.User{ID: 9291, Concurrency: 10, Balance: 100, Status: service.StatusActive},
					Group:   group,
				}
				c.Set(string(middleware.ContextKeyAPIKey), apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

				ep.call(h, c)

				require.Equal(t, statusClientClosedRequest, rec.Code, "客户端取消必须标记 499 而非伪 502")
				require.Empty(t, rec.Body.String(), "客户端取消不得回写伪 502 Upstream request failed")
				_, hasOpsErrs := c.Get(service.OpsUpstreamErrorsKey)
				require.False(t, hasOpsErrs, "客户端取消不得记录 Ops 上游错误事件")
				_, hasOpsStatus := c.Get(service.OpsUpstreamStatusCodeKey)
				require.False(t, hasOpsStatus, "客户端取消不得设置 Ops 上游状态码")
				require.Equal(t, 1, upstream.callCount(accA.ID), "只应尝试首个账号")
				require.Equal(t, 0, upstream.callCount(accB.ID), "客户端取消不得触发换号")
				require.Equal(t, 0, accountRepo.tempUnschedCount(), "客户端取消不得触发摘号")
			})
		}
	}
}
