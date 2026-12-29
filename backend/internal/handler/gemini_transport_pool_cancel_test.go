//go:build unit

package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/tidwall/gjson"
)

type geminiHandlerUpstreamStub struct {
	mu       sync.Mutex
	handler  func(accountID int64, call int, req *http.Request) (*http.Response, error)
	calls    int
	accounts []int64
}

func (u *geminiHandlerUpstreamStub) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls++
	call := u.calls
	u.accounts = append(u.accounts, accountID)
	fn := u.handler
	u.mu.Unlock()
	return fn(accountID, call, req)
}

func (u *geminiHandlerUpstreamStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

type geminiHandlerTempUnschedRepo struct {
	service.AccountRepository
	mu        sync.Mutex
	calls     int
	lastID    int64
	lastUntil time.Time
}

func (r *geminiHandlerTempUnschedRepo) SetTempUnschedulable(_ context.Context, id int64, until time.Time, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.lastID = id
	r.lastUntil = until
	return nil
}

type blockingConcurrencyCache struct {
	fakeConcurrencyCache
	blockUser    bool
	blockAccount bool
}

func (c *blockingConcurrencyCache) AcquireUserSlot(_ context.Context, _ int64, _ int, _ string) (bool, error) {
	return !c.blockUser, nil
}

func (c *blockingConcurrencyCache) AcquireAccountSlot(_ context.Context, _ int64, _ int, _ string) (bool, error) {
	return !c.blockAccount, nil
}

const geminiHandlerOKResp = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}}`

func newGeminiHandlerTestFixture(t *testing.T, accounts []*service.Account, failoverOnAnyError bool, upstream *geminiHandlerUpstreamStub) (*GatewayHandler, *service.Group, *service.APIKey, *geminiHandlerTempUnschedRepo) {
	t.Helper()
	groupID := int64(8100)
	group := &service.Group{
		ID:                 groupID,
		Hydrated:           true,
		Platform:           service.PlatformGemini,
		Status:             service.StatusActive,
		FailoverOnAnyError: failoverOnAnyError,
		RateMultiplier:     1,
	}
	for _, acc := range accounts {
		acc.AccountGroups = []service.AccountGroup{{AccountID: acc.ID, GroupID: groupID}}
	}
	h, cleanup := newTestGatewayHandler(t, group, accounts)
	t.Cleanup(cleanup)

	cfg := &config.Config{}
	cfg.Gateway.FailoverOnAnyError = failoverOnAnyError
	cfg.Gateway.FailoverSameAccountRetries = 0
	h.cfg = cfg
	h.maxAccountSwitchesGemini = 3

	repo := &geminiHandlerTempUnschedRepo{}
	rlSvc := service.NewRateLimitService(repo, nil, cfg, nil, nil)
	h.geminiCompatService = service.NewGeminiMessagesCompatService(repo, nil, nil, nil, nil, rlSvc, upstream, nil, cfg)

	apiKey := &service.APIKey{
		ID:      8101,
		UserID:  8102,
		GroupID: &groupID,
		Group:   group,
		Status:  service.StatusActive,
		User:    &service.User{ID: 8102, Concurrency: 10, Balance: 100},
	}
	return h, group, apiKey, repo
}

func invokeGeminiV1Beta(h *GatewayHandler, group *service.Group, apiKey *service.APIKey, ctx context.Context, path, body string) *httptest.ResponseRecorder {
	router := gin.New()
	router.POST("/v1beta/models/*modelAction", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})
		h.GeminiV1BetaModels(c)
	})
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	if ctx == nil {
		ctx = context.Background()
	}
	req = req.WithContext(context.WithValue(ctx, ctxkey.Group, group))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestGeminiPoolModeRetry_MergesIntoFailoverAnyErrorAndFailoverLoop(t *testing.T) {
	ctx := ctxWithGroupFailover(true)
	cfg := anyErrorCfg(5)

	// 未配置 pool_mode_retry_count / pool_mode_retry_status_codes 时沿用本地默认 2 次和宽列表。
	poolDefault := &service.Account{
		ID:          10,
		Platform:    service.PlatformGemini,
		Type:        service.AccountTypeAPIKey,
		Credentials: map[string]any{"pool_mode": true},
	}
	err502 := &service.UpstreamFailoverError{
		StatusCode:             http.StatusBadGateway,
		Reason:                 service.GatewayFailureReasonPoolStatus,
		ResponseBody:           []byte(`{"error":{"code":502,"message":"bad gateway"}}`),
		RetryableOnSameAccount: poolDefault.IsPoolModeRetryableStatus(http.StatusBadGateway),
	}
	require.Equal(t, 2, sameAccountRetryLimit(ctx, cfg, poolDefault, err502), "pool mode default retry count must stay 2 (not upstream 3)")

	// 500 不在本地默认池模式重试状态码列表中，不进行同账号重试，直接换号。
	err500 := &service.UpstreamFailoverError{
		StatusCode:             http.StatusInternalServerError,
		Reason:                 service.GatewayFailureReasonPoolStatus,
		ResponseBody:           []byte(`{"error":{"code":500,"message":"internal"}}`),
		RetryableOnSameAccount: poolDefault.IsPoolModeRetryableStatus(http.StatusInternalServerError),
	}
	require.Zero(t, sameAccountRetryLimit(ctx, cfg, poolDefault, err500))

	// FailoverState 复用单一 SameAccountRetryCount 计数器：同账号重试 2 次后切号。
	mock := &mockTempUnscheduler{}
	fs := NewFailoverState(2, false).WithAnyErrorFailover(ctx, cfg)
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, poolDefault.ID, service.PlatformGemini, err502, poolDefault))
	require.Equal(t, 1, fs.SameAccountRetryCount[poolDefault.ID])
	require.Equal(t, 0, fs.SwitchCount)

	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, poolDefault.ID, service.PlatformGemini, err502, poolDefault))
	require.Equal(t, 2, fs.SameAccountRetryCount[poolDefault.ID])
	require.Equal(t, 0, fs.SwitchCount)

	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, poolDefault.ID, service.PlatformGemini, err502, poolDefault))
	require.Equal(t, 1, fs.SwitchCount)
	require.Contains(t, fs.FailedAccountIDs, poolDefault.ID)
}

func TestGeminiV1BetaModels_PoolModeDefaultRetriesTwoThenFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	acc1 := &service.Account{
		ID:          8201,
		Name:        "pool-acc-1",
		Platform:    service.PlatformGemini,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 5,
		Priority:    1,
		Credentials: map[string]any{"api_key": "k1", "pool_mode": true},
	}
	acc2 := &service.Account{
		ID:          8202,
		Name:        "pool-acc-2",
		Platform:    service.PlatformGemini,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 5,
		Priority:    2,
		Credentials: map[string]any{"api_key": "k2", "pool_mode": true},
	}
	upstream := &geminiHandlerUpstreamStub{
		handler: func(accountID int64, _ int, _ *http.Request) (*http.Response, error) {
			if accountID == acc1.ID {
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":502,"message":"pool upstream 502"}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(geminiHandlerOKResp)),
			}, nil
		},
	}

	h, group, apiKey, _ := newGeminiHandlerTestFixture(t, []*service.Account{acc1, acc2}, true, upstream)
	rec := invokeGeminiV1Beta(h, group, apiKey, context.Background(),
		"/v1beta/models/gemini-2.5-flash:generateContent",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	// acc1 首发 1 次 + 本地默认池模式重试 2 次 = 3 次，随后切换到 acc2 1 次成功。
	require.Equal(t, []int64{acc1.ID, acc1.ID, acc1.ID, acc2.ID}, upstream.accounts)
}

func TestGeminiV1BetaModels_TransportErrorFailsOverImmediately(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name        string
		upstreamErr error
		expectEvict bool
	}{
		{"transient_eof", errors.New("EOF"), false},
		{"persistent_refused", errors.New("dial tcp 1.2.3.4:443: connect: connection refused"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acc1 := &service.Account{
				ID:          8301,
				Name:        "gemini-1",
				Platform:    service.PlatformGemini,
				Type:        service.AccountTypeAPIKey,
				Status:      service.StatusActive,
				Schedulable: true,
				Concurrency: 5,
				Priority:    1,
				Credentials: map[string]any{"api_key": "k1", "pool_mode": true},
			}
			acc2 := &service.Account{
				ID:          8302,
				Name:        "gemini-2",
				Platform:    service.PlatformGemini,
				Type:        service.AccountTypeAPIKey,
				Status:      service.StatusActive,
				Schedulable: true,
				Concurrency: 5,
				Priority:    2,
				Credentials: map[string]any{"api_key": "k2", "pool_mode": true},
			}
			upstream := &geminiHandlerUpstreamStub{
				handler: func(accountID int64, _ int, _ *http.Request) (*http.Response, error) {
					if accountID == acc1.ID {
						return nil, tc.upstreamErr
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(geminiHandlerOKResp)),
					}, nil
				},
			}

			h, group, apiKey, repo := newGeminiHandlerTestFixture(t, []*service.Account{acc1, acc2}, true, upstream)
			before := time.Now()
			rec := invokeGeminiV1Beta(h, group, apiKey, context.Background(),
				"/v1beta/models/gemini-2.5-flash:generateContent",
				`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []int64{acc1.ID, acc2.ID}, upstream.accounts, "传输错误应直接换号")
			if tc.expectEvict {
				require.Equal(t, 1, repo.calls)
				require.Equal(t, acc1.ID, repo.lastID)
				require.WithinDuration(t, before.Add(10*time.Minute), repo.lastUntil, 5*time.Second)
			} else {
				require.Zero(t, repo.calls)
			}
		})
	}
}

func TestGeminiV1BetaModels_FailoverOnAnyErrorSwitchesOnArbitraryStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	acc1 := &service.Account{
		ID:          8401,
		Platform:    service.PlatformGemini,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 5,
		Priority:    1,
		Credentials: map[string]any{"api_key": "k1"},
	}
	acc2 := &service.Account{
		ID:          8402,
		Platform:    service.PlatformGemini,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 5,
		Priority:    2,
		Credentials: map[string]any{"api_key": "k2"},
	}
	upstream := &geminiHandlerUpstreamStub{
		handler: func(accountID int64, _ int, _ *http.Request) (*http.Response, error) {
			if accountID == acc1.ID {
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":404,"message":"model not found"}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(geminiHandlerOKResp)),
			}, nil
		},
	}

	h, group, apiKey, _ := newGeminiHandlerTestFixture(t, []*service.Account{acc1, acc2}, true, upstream)
	rec := invokeGeminiV1Beta(h, group, apiKey, context.Background(),
		"/v1beta/models/gemini-2.5-flash:generateContent",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{acc1.ID, acc2.ID}, upstream.accounts)
}

func TestGeminiV1Beta_ConcurrencyAndClientCancelReturn499Cancelled(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("googleConcurrencyError_canceled_returns_499_CANCELLED", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)

		googleConcurrencyError(c, context.Canceled, "user")

		require.Equal(t, statusClientClosedRequest, rec.Code)
		require.EqualValues(t, 499, gjson.Get(rec.Body.String(), "error.code").Int())
		require.Equal(t, "CANCELLED", gjson.Get(rec.Body.String(), "error.status").String())
	})

	t.Run("googleConcurrencyError_canceled_ctx_with_concurrency_timeout_returns_499_CANCELLED", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil).WithContext(ctx)

		googleConcurrencyError(c, &ConcurrencyError{SlotType: "account", IsTimeout: true}, "account")

		require.Equal(t, statusClientClosedRequest, rec.Code)
		require.Equal(t, "CANCELLED", gjson.Get(rec.Body.String(), "error.status").String())
	})

	t.Run("googleConcurrencyError_live_ctx_timeout_stays_429", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)

		googleConcurrencyError(c, &ConcurrencyError{SlotType: "account", IsTimeout: true}, "account")

		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Equal(t, "RESOURCE_EXHAUSTED", gjson.Get(rec.Body.String(), "error.status").String())
	})

	t.Run("user_slot_wait_client_cancel_returns_499_CANCELLED", func(t *testing.T) {
		acc := &service.Account{
			ID:          8501,
			Platform:    service.PlatformGemini,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Priority:    1,
			Credentials: map[string]any{"api_key": "k1"},
		}
		upstream := &geminiHandlerUpstreamStub{
			handler: func(int64, int, *http.Request) (*http.Response, error) {
				return nil, errors.New("should not reach upstream")
			},
		}
		h, group, apiKey, _ := newGeminiHandlerTestFixture(t, []*service.Account{acc}, true, upstream)
		h.concurrencyHelper = NewConcurrencyHelper(service.NewConcurrencyService(&blockingConcurrencyCache{blockUser: true}), SSEPingFormatNone, 0)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rec := invokeGeminiV1Beta(h, group, apiKey, ctx,
			"/v1beta/models/gemini-2.5-flash:generateContent",
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)

		require.Equal(t, statusClientClosedRequest, rec.Code, rec.Body.String())
		require.Equal(t, "CANCELLED", gjson.Get(rec.Body.String(), "error.status").String())
		require.Zero(t, upstream.calls)
	})

	t.Run("client_cancel_during_forward_marks_499_without_body", func(t *testing.T) {
		acc := &service.Account{
			ID:          8502,
			Platform:    service.PlatformGemini,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 5,
			Priority:    1,
			Credentials: map[string]any{"api_key": "k1"},
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		upstream := &geminiHandlerUpstreamStub{
			handler: func(_ int64, _ int, req *http.Request) (*http.Response, error) {
				cancel()
				return nil, &url.Error{Op: "Post", URL: req.URL.String(), Err: context.Canceled}
			},
		}
		h, group, apiKey, _ := newGeminiHandlerTestFixture(t, []*service.Account{acc}, true, upstream)

		rec := invokeGeminiV1Beta(h, group, apiKey, ctx,
			"/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse",
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)

		require.Equal(t, 1, upstream.calls)
		require.Equal(t, statusClientClosedRequest, rec.Code)
		require.Zero(t, rec.Body.Len())
	})
}
