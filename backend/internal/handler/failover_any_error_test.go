package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func anyErrorCfg(retries int) *config.Config {
	cfg := &config.Config{}
	cfg.Gateway.FailoverOnAnyError = true
	cfg.Gateway.FailoverSameAccountRetries = retries
	return cfg
}

func ctxWithGroupFailover(enabled bool) context.Context {
	return context.WithValue(context.Background(), ctxkey.Group, &service.Group{ID: 1, FailoverOnAnyError: enabled})
}

func TestEffectiveMaxAccountSwitches(t *testing.T) {
	bg := context.Background()
	require.Equal(t, 3, effectiveMaxAccountSwitches(bg, nil, 3))
	require.Equal(t, 3, effectiveMaxAccountSwitches(bg, &config.Config{}, 3))
	require.Equal(t, anyErrorMaxSwitchesSafetyCap, effectiveMaxAccountSwitches(bg, anyErrorCfg(1), 3))
}

func TestAnyErrorFailover_GroupSwitch(t *testing.T) {
	cfg := anyErrorCfg(1)
	// 分组开启 + 全局开启 → 生效
	require.True(t, anyErrorFailoverEnabled(ctxWithGroupFailover(true), cfg))
	// 分组关闭 → 不生效（即使全局开启）
	require.False(t, anyErrorFailoverEnabled(ctxWithGroupFailover(false), cfg))
	require.Equal(t, 3, effectiveMaxAccountSwitches(ctxWithGroupFailover(false), cfg, 3))
	// 全局总开关关闭 → 分组开启也不生效（紧急回滚）
	require.False(t, anyErrorFailoverEnabled(ctxWithGroupFailover(true), &config.Config{}))
	// ctx 无分组 → 按全局
	require.True(t, anyErrorFailoverEnabled(context.Background(), cfg))
}

func TestAnyErrorSameAccountRetryLimit(t *testing.T) {
	bg := context.Background()
	cfg := anyErrorCfg(1)
	require.Equal(t, 1, anyErrorSameAccountRetryLimit(bg, cfg, &service.UpstreamFailoverError{StatusCode: 500}))
	require.Equal(t, 1, anyErrorSameAccountRetryLimit(bg, cfg, &service.UpstreamFailoverError{StatusCode: 502}))
	// 确定性错误直接切换
	for _, code := range []int{401, 402, 403, 404, 429} {
		require.Equal(t, 0, anyErrorSameAccountRetryLimit(bg, cfg, &service.UpstreamFailoverError{StatusCode: code}), code)
	}
	// 400 model not found 直接切换，其他 400 先重试
	require.Equal(t, 0, anyErrorSameAccountRetryLimit(bg, cfg, &service.UpstreamFailoverError{
		StatusCode: 400, ResponseBody: []byte(`{"error":{"message":"The model gpt-01 does not exist"}}`),
	}))
	require.Equal(t, 1, anyErrorSameAccountRetryLimit(bg, cfg, &service.UpstreamFailoverError{
		StatusCode: 400, ResponseBody: []byte(`{"error":{"message":"bad things"}}`),
	}))
	// 关闭时为 0；上限截断
	require.Equal(t, 0, anyErrorSameAccountRetryLimit(bg, &config.Config{}, &service.UpstreamFailoverError{StatusCode: 500}))
	require.Equal(t, 0, anyErrorSameAccountRetryLimit(ctxWithGroupFailover(false), cfg, &service.UpstreamFailoverError{StatusCode: 500}))
	require.Equal(t, 5, anyErrorSameAccountRetryLimit(bg, anyErrorCfg(99), &service.UpstreamFailoverError{StatusCode: 500}))
	require.Equal(t, 0, anyErrorSameAccountRetryLimit(bg, anyErrorCfg(-1), &service.UpstreamFailoverError{StatusCode: 500}))
}

func TestShouldRespectOAuth429StormStop(t *testing.T) {
	bg := context.Background()
	require.True(t, shouldRespectOAuth429StormStop(bg, nil))
	require.False(t, shouldRespectOAuth429StormStop(bg, anyErrorCfg(1)))
	require.True(t, shouldRespectOAuth429StormStop(ctxWithGroupFailover(false), anyErrorCfg(1)))
}

// 场景：A 返回 500（同账号重试 1 次后切换），B 返回 404 model not found（直接切换），
// 所有账号都被排除后才耗尽。
func TestFailoverState_AnyError_RetryThenSwitchAllAccounts(t *testing.T) {
	mock := &mockTempUnscheduler{}
	ctx := ctxWithGroupFailover(true)
	fs := NewFailoverState(1, false).WithAnyErrorFailover(ctx, anyErrorCfg(1))
	require.Equal(t, anyErrorMaxSwitchesSafetyCap, fs.MaxSwitches)

	errA := &service.UpstreamFailoverError{StatusCode: 500}
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, 1, "openai", errA))
	require.NotContains(t, fs.FailedAccountIDs, int64(1))
	require.Equal(t, 0, fs.SwitchCount)
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, 1, "openai", errA))
	require.Contains(t, fs.FailedAccountIDs, int64(1))
	require.Equal(t, 1, fs.SwitchCount)

	errB := &service.UpstreamFailoverError{StatusCode: 404, ResponseBody: []byte(`{"error":{"message":"model not found"}}`)}
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, 2, "openai", errB))
	require.Contains(t, fs.FailedAccountIDs, int64(2))
	require.Equal(t, 2, fs.SwitchCount)

	errC := &service.UpstreamFailoverError{StatusCode: 403}
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, 3, "openai", errC))
	require.Len(t, fs.FailedAccountIDs, 3)
}

func TestFailoverState_AnyErrorDisabled_KeepsLegacyBehavior(t *testing.T) {
	mock := &mockTempUnscheduler{}
	for name, tc := range map[string]struct {
		ctx context.Context
		cfg *config.Config
	}{
		"global_off": {context.Background(), &config.Config{}},
		"group_off":  {ctxWithGroupFailover(false), anyErrorCfg(1)},
	} {
		t.Run(name, func(t *testing.T) {
			fs := NewFailoverState(1, false).WithAnyErrorFailover(tc.ctx, tc.cfg)
			require.Equal(t, 1, fs.MaxSwitches)
			err := &service.UpstreamFailoverError{StatusCode: 500}
			require.Equal(t, FailoverContinue, fs.HandleFailoverError(tc.ctx, mock, 1, "openai", err))
			require.Equal(t, 1, fs.SwitchCount, "关闭时不做额外同账号重试")
			require.Equal(t, FailoverExhausted, fs.HandleFailoverError(tc.ctx, mock, 2, "openai", err))
		})
	}
}

// 单账号 503 退避循环保持原上限，避免开启模式后无限退避。
func TestFailoverState_AnyError_SelectionBackoffKeepsOriginalCap(t *testing.T) {
	fs := NewFailoverState(2, false).WithAnyErrorFailover(context.Background(), anyErrorCfg(0))
	fs.LastFailoverErr = &service.UpstreamFailoverError{StatusCode: 503}
	fs.SwitchCount = 3
	require.Equal(t, FailoverExhausted, fs.HandleSelectionExhausted(context.Background()))
}

func runMessagesFailoverScenario(
	t *testing.T,
	accounts []*service.Account,
	steps map[int64][]streamBillingUpstreamStep,
	sameAccountRetries int,
) (*httptest.ResponseRecorder, *streamBillingUpstream) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	groupID := int64(7901)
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
			FailoverSameAccountRetries: sameAccountRetries,
		},
		Security: config.SecurityConfig{
			URLAllowlist: config.URLAllowlistConfig{Enabled: false, AllowInsecureHTTP: true},
		},
	}

	upstream := newStreamBillingUpstream(steps)
	schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: accounts}, nil, nil, nil, nil)
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	defer billingCacheSvc.Stop()

	gwSvc := service.NewGatewayService(
		nil, &streamBillingGroupRepo{group: group}, &streamBillingUsageLogRepo{}, newStreamBillingRepo(),
		nil, nil, nil, nil, cfg, schedulerSnapshot, nil,
		service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
		nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	h := &GatewayHandler{
		gatewayService:           gwSvc,
		billingCacheService:      billingCacheSvc,
		concurrencyHelper:        NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil }, acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil }}), SSEPingFormatClaude, 0),
		cfg:                      cfg,
		maxAccountSwitches:       3,
		maxAccountSwitchesGemini: 3,
	}

	body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group))
	c.Request = req
	apiKey := &service.APIKey{
		ID:      8901,
		UserID:  9901,
		GroupID: &groupID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 9901, Concurrency: 10, Balance: 100, Status: service.StatusActive},
		Group:   group,
	}
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

	h.Messages(c)
	return rec, upstream
}

// 回归用例 6：failover_on_any_error=true、全局同号重试 1 次时，
// 非池非 JSON 200 与瞬时传输错误均不得发生同号重试（直接换号）；
// 同时保留普通错误（如 HTTP 500）的本地同号重试定制。
func TestFailoverOnAnyError_NonPoolNonJSON200AndTransientTransportNoSameAccountRetry(t *testing.T) {
	okJSON := `{"id":"msg_ok","type":"message","usage":{"input_tokens":5,"output_tokens":3}}`

	t.Run("non_pool_non_json_200_switches_without_same_account_retry", func(t *testing.T) {
		accA := &service.Account{
			ID: 7911, Name: "nonpool-a", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-a", "base_url": "https://api.anthropic.com"},
			Extra:       map[string]any{"anthropic_passthrough": true},
			Concurrency: 5, Priority: 1, Status: service.StatusActive, Schedulable: true,
		}
		accB := &service.Account{
			ID: 7912, Name: "nonpool-b", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-b", "base_url": "https://api.anthropic.com"},
			Extra:       map[string]any{"anthropic_passthrough": true},
			Concurrency: 5, Priority: 2, Status: service.StatusActive, Schedulable: true,
		}
		rec, upstream := runMessagesFailoverScenario(t, []*service.Account{accA, accB}, map[int64][]streamBillingUpstreamStep{
			accA.ID: {{status: http.StatusOK, body: "<html>bad gateway</html>"}},
			accB.ID: {{status: http.StatusOK, body: okJSON}},
		}, 1)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 1, upstream.callCount(accA.ID), "非池非 JSON 200 在 failover_on_any_error=true 下也不得同号重试")
		require.Equal(t, 1, upstream.callCount(accB.ID))
	})

	t.Run("transient_transport_error_switches_without_same_account_retry", func(t *testing.T) {
		accA := &service.Account{
			ID: 7913, Name: "trans-a", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-a", "base_url": "https://api.anthropic.com"},
			Extra:       map[string]any{"anthropic_passthrough": false},
			Concurrency: 5, Priority: 1, Status: service.StatusActive, Schedulable: true,
		}
		accB := &service.Account{
			ID: 7914, Name: "trans-b", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-b", "base_url": "https://api.anthropic.com"},
			Extra:       map[string]any{"anthropic_passthrough": false},
			Concurrency: 5, Priority: 2, Status: service.StatusActive, Schedulable: true,
		}
		// 通过自定义 transport 错误（EOF）验证瞬时传输故障仅换号、不同号重试
		gin.SetMode(gin.TestMode)
		groupID := int64(7902)
		accA.AccountGroups = []service.AccountGroup{{AccountID: accA.ID, GroupID: groupID}}
		accB.AccountGroups = []service.AccountGroup{{AccountID: accB.ID, GroupID: groupID}}
		group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive, RateMultiplier: 1, FailoverOnAnyError: true}
		cfg := &config.Config{
			RunMode:  config.RunModeSimple,
			Default:  config.DefaultConfig{RateMultiplier: 1},
			Gateway:  config.GatewayConfig{MaxLineSize: 1 << 20, MaxAccountSwitches: 3, FailoverOnAnyError: true, FailoverSameAccountRetries: 1},
			Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false, AllowInsecureHTTP: true}},
		}
		calls := map[int64]int{}
		upstream := &scriptedFailoverHTTPUpstream{
			fn: func(_ *http.Request, accountID int64) (*http.Response, error) {
				calls[accountID]++
				if accountID == accA.ID {
					return nil, errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(okJSON)),
				}, nil
			},
		}
		schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: []*service.Account{accA, accB}}, nil, nil, nil, nil)
		billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		defer billingCacheSvc.Stop()
		gwSvc := service.NewGatewayService(
			nil, &streamBillingGroupRepo{group: group}, &streamBillingUsageLogRepo{}, newStreamBillingRepo(),
			nil, nil, nil, nil, cfg, schedulerSnapshot, nil,
			service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
			nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		)
		h := &GatewayHandler{
			gatewayService:           gwSvc,
			billingCacheService:      billingCacheSvc,
			concurrencyHelper:        NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil }, acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil }}), SSEPingFormatClaude, 0),
			cfg:                      cfg,
			maxAccountSwitches:       3,
			maxAccountSwitchesGemini: 3,
		}
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		c.Request = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group))
		apiKey := &service.APIKey{ID: 8902, UserID: 9902, GroupID: &groupID, Status: service.StatusActive, User: &service.User{ID: 9902, Concurrency: 10, Balance: 100, Status: service.StatusActive}, Group: group}
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

		h.Messages(c)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 1, calls[accA.ID], "瞬时传输错误仅换号，不得触发同号重试")
		require.Equal(t, 1, calls[accB.ID])
	})

	t.Run("normal_http_500_preserves_failover_on_any_error_same_account_retry", func(t *testing.T) {
		ctx := ctxWithGroupFailover(true)
		fs := NewFailoverState(3, false).WithAnyErrorFailover(ctx, anyErrorCfg(1))
		err500 := &service.UpstreamFailoverError{StatusCode: http.StatusInternalServerError, ResponseBody: []byte(`{"error":{"message":"internal"}}`)}
		require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, &mockTempUnscheduler{}, 1, service.PlatformAnthropic, err500))
		require.NotContains(t, fs.FailedAccountIDs, int64(1), "普通 HTTP 500 仍应保留本地 failover_on_any_error 同号重试语义")
		require.Equal(t, 1, fs.SameAccountRetryCount[1])
	})
}

type scriptedFailoverHTTPUpstream struct {
	fn func(req *http.Request, accountID int64) (*http.Response, error)
}

func (u *scriptedFailoverHTTPUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	return u.fn(req, accountID)
}

func (u *scriptedFailoverHTTPUpstream) DoWithTLS(req *http.Request, _ string, accountID int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.fn(req, accountID)
}

// 回归用例 7：204 空 body 配合池模式 502 禁用、启用及自定义重试次数。
func TestFailover_NonJSON204EmptyBody_PoolMode502RetryPolicy(t *testing.T) {
	okJSON := `{"id":"msg_ok","type":"message","usage":{"input_tokens":5,"output_tokens":3}}`

	for _, tc := range []struct {
		name           string
		retryCodes     []any
		retryCount     int
		wantAccACalls  int
		wantRetryLimit int
	}{
		{
			name:           "pool_502_disabled",
			retryCodes:     []any{float64(http.StatusTooManyRequests), float64(http.StatusServiceUnavailable)},
			retryCount:     3,
			wantAccACalls:  1,
			wantRetryLimit: 0,
		},
		{
			name:           "pool_502_enabled_retry_count_0",
			retryCodes:     []any{float64(http.StatusBadGateway)},
			retryCount:     0,
			wantAccACalls:  1,
			wantRetryLimit: 0,
		},
		{
			name:           "pool_502_enabled_retry_count_1",
			retryCodes:     []any{float64(http.StatusBadGateway)},
			retryCount:     1,
			wantAccACalls:  2,
			wantRetryLimit: 1,
		},
		{
			name:           "pool_502_enabled_retry_count_3",
			retryCodes:     []any{float64(http.StatusBadGateway)},
			retryCount:     3,
			wantAccACalls:  4,
			wantRetryLimit: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accA := &service.Account{
				ID:       7921,
				Name:     "pool-204-a",
				Platform: service.PlatformAnthropic,
				Type:     service.AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key":                      "sk-pool-a",
					"base_url":                     "https://api.anthropic.com",
					"pool_mode":                    true,
					"pool_mode_retry_count":        float64(tc.retryCount),
					"pool_mode_retry_status_codes": tc.retryCodes,
				},
				Extra:       map[string]any{"anthropic_passthrough": true},
				Concurrency: 5,
				Priority:    1,
				Status:      service.StatusActive,
				Schedulable: true,
			}
			accB := &service.Account{
				ID:          7922,
				Name:        "pool-204-b",
				Platform:    service.PlatformAnthropic,
				Type:        service.AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-b", "base_url": "https://api.anthropic.com"},
				Extra:       map[string]any{"anthropic_passthrough": true},
				Concurrency: 5,
				Priority:    2,
				Status:      service.StatusActive,
				Schedulable: true,
			}

			// 策略层校验：204 空 body 的 Reason=non_json_response 不得因 len(ResponseBody)==0 逃逸 isPoolHTTPStatusFailure
			poolRetryable := accA.IsPoolModeRetryableStatus(http.StatusBadGateway)
			failoverErr := &service.UpstreamFailoverError{
				StatusCode:                      http.StatusBadGateway,
				ResponseBody:                    nil,
				Reason:                          service.GatewayFailureReasonNonJSONResponse,
				RetryableOnSameAccount:          poolRetryable,
				SameAccountRetryBudgetExhausted: !poolRetryable,
			}
			require.True(t, isPoolHTTPStatusFailure(accA, failoverErr))
			require.Equal(t, tc.wantRetryLimit, sameAccountRetryLimit(ctxWithGroupFailover(true), anyErrorCfg(1), accA, failoverErr))

			// 端到端 Handler 校验（全局 failover_on_any_error=true, failover_same_account_retries=1）
			stepsA := make([]streamBillingUpstreamStep, tc.wantAccACalls+1)
			for i := range stepsA {
				stepsA[i] = streamBillingUpstreamStep{status: http.StatusNoContent, body: ""}
			}
			rec, upstream := runMessagesFailoverScenario(t, []*service.Account{accA, accB}, map[int64][]streamBillingUpstreamStep{
				accA.ID: stepsA,
				accB.ID: {{status: http.StatusOK, body: okJSON}},
			}, 1)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, tc.wantAccACalls, upstream.callCount(accA.ID), "204 空 body 必须严格遵循池模式 502 配置与重试次数")
			require.Equal(t, 1, upstream.callCount(accB.ID))
		})
	}
}
