package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type v1betaStickyAccountRepo struct {
	service.AccountRepository
	mu          sync.Mutex
	modelLimits []string
	tempCalls   int
}

func (r *v1betaStickyAccountRepo) SetModelRateLimit(_ context.Context, _ int64, scope string, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.modelLimits = append(r.modelLimits, scope)
	return nil
}

func (r *v1betaStickyAccountRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tempCalls++
	return nil
}

type v1betaStickyUpstream struct {
	service.HTTPUpstream
	mu    sync.Mutex
	calls []int64
}

func (u *v1betaStickyUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls = append(u.calls, accountID)
	u.mu.Unlock()

	if accountID == 9101 {
		body := `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","metadata":{"model":"gemini-3-flash"},"reason":"RATE_LIMIT_EXCEEDED"},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"20s"}]}}`
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewBufferString(body)),
		}, nil
	}
	sse := "data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok-from-backup\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":2}}}\n\n"
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewBufferString(sse)),
	}, nil
}

func TestGeminiV1BetaHandler_AntigravityStickySessionClearedOnModelRateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	antigravity.BaseURLs = []string{"https://ag-handler-sticky.test"}
	t.Cleanup(func() { antigravity.BaseURLs = oldBaseURLs })

	groupID := int64(9100)
	primary := &service.Account{
		ID:          9101,
		Name:        "ag-primary",
		Platform:    service.PlatformAntigravity,
		Type:        service.AccountTypeOAuth,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    1,
		AccountGroups: []service.AccountGroup{{AccountID: 9101, GroupID: groupID}},
		Credentials: map[string]any{
			"access_token": "tok-primary",
			"expires_at":   time.Now().Add(time.Hour).Format(time.RFC3339),
			"project_id":   "proj-9101",
		},
		Extra: map[string]any{"mixed_scheduling": true},
	}
	backup := &service.Account{
		ID:          9102,
		Name:        "ag-backup",
		Platform:    service.PlatformAntigravity,
		Type:        service.AccountTypeOAuth,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    2,
		AccountGroups: []service.AccountGroup{{AccountID: 9102, GroupID: groupID}},
		Credentials: map[string]any{
			"access_token": "tok-backup",
			"expires_at":   time.Now().Add(time.Hour).Format(time.RFC3339),
			"project_id":   "proj-9102",
		},
		Extra: map[string]any{"mixed_scheduling": true},
	}

	group := &service.Group{
		ID:             groupID,
		Hydrated:       true,
		Platform:       service.PlatformGemini,
		Status:         service.StatusActive,
		RateMultiplier: 1,
	}
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxLineSize = 1 << 20

	stickyCache := newT69StickyCache()
	accountRepo := &v1betaStickyAccountRepo{}
	upstream := &v1betaStickyUpstream{}
	schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: []*service.Account{primary, backup}}, nil, nil, nil, nil)
	rlSvc := service.NewRateLimitService(accountRepo, nil, cfg, nil, nil)

	eligibilityCfg := &config.Config{RunMode: config.RunModeSimple}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, eligibilityCfg, nil)
	t.Cleanup(billingCacheSvc.Stop)

	gwSvc := service.NewGatewayService(
		accountRepo, &streamBillingGroupRepo{group: group}, &streamBillingUsageLogRepo{}, newStreamBillingRepo(),
		nil, nil, nil, stickyCache, cfg, schedulerSnapshot, nil,
		service.NewBillingService(cfg, nil), rlSvc, billingCacheSvc,
		nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	agSvc := service.NewAntigravityGatewayService(
		accountRepo, stickyCache, schedulerSnapshot, &service.AntigravityTokenProvider{}, rlSvc, upstream, service.NewSettingService(nil, cfg), nil,
	)

	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 4})
	t.Cleanup(pool.Stop)

	h := &GatewayHandler{
		gatewayService:            gwSvc,
		antigravityGatewayService: agSvc,
		billingCacheService:       billingCacheSvc,
		usageRecordWorkerPool:     pool,
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{
			acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		}), SSEPingFormatClaude, 0),
		maxAccountSwitches:       3,
		maxAccountSwitchesGemini: 3,
		cfg:                      cfg,
	}

	reqBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"sticky clear test"}]}]}`)
	parsedReq, err := service.ParseGatewayRequest(reqBody, service.PlatformGemini)
	require.NoError(t, err)
	parsedReq.SessionContext = &service.SessionContext{
		ClientIP: "192.0.2.1",
		APIKeyID: 9100,
	}
	sessionHash := gwSvc.GenerateSessionHash(parsedReq)
	require.NotEmpty(t, sessionHash)
	sessionKey := "gemini:" + sessionHash
	stickyCache.seed(groupID, sessionKey, primary.ID)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	ctx = context.WithValue(ctx, ctxkey.ClientRequestID, "req-v1beta-sticky")
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1beta/models/gemini-3-flash:generateContent", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Params = gin.Params{{Key: "modelAction", Value: "/gemini-3-flash:generateContent"}}
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID:      9100,
		UserID:  9200,
		GroupID: &groupID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 9200, Concurrency: 10, Balance: 10, Status: service.StatusActive},
		Group:   group,
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9200, Concurrency: 10})

	h.GeminiV1BetaModels(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{primary.ID, backup.ID}, upstream.calls)
	require.Contains(t, accountRepo.modelLimits, "gemini-3-flash")
	require.Contains(t, accountRepo.modelLimits, "antigravity:gemini")
	require.Zero(t, accountRepo.tempCalls)

	stickyCache.mu.Lock()
	deletes := append([]t69StickyCacheKey(nil), stickyCache.deletes...)
	stickyCache.mu.Unlock()
	require.NotEmpty(t, deletes, "GeminiV1BetaModels must pass WithForwardGeminiSession so Antigravity clears sticky session on 429")
	require.Equal(t, t69StickyCacheKey{groupID: groupID, hash: sessionKey}, deletes[0])
}
