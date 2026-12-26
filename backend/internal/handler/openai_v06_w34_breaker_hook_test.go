package handler

import (
	"context"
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

// v06w34BreakerCache counts breaker failure records per account. It never trips.
type v06w34BreakerCache struct {
	mu      sync.Mutex
	records []int64
}

func (c *v06w34BreakerCache) RecordOpenAIAPIKeyHealthFailure(_ context.Context, accountID int64, _, _ int) (int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, accountID)
	return int64(len(c.records)), false, nil
}

func (c *v06w34BreakerCache) ResetOpenAIAPIKeyHealthFailures(_ context.Context, _ int64) error {
	return nil
}

func (c *v06w34BreakerCache) snapshot() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int64(nil), c.records...)
}

// v06w34SettingRepo serves the breaker settings only. Every other key is not found.
type v06w34SettingRepo struct {
	service.SettingRepository
}

func (r *v06w34SettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if key == service.SettingKeyOpenAIAPIKeyHealthBreakerSettings {
		return `{"enabled":true,"window_minutes":1,"failure_threshold":100,"cooldown_minutes":5}`, nil
	}
	return "", service.ErrSettingNotFound
}

func (r *v06w34SettingRepo) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	values := make(map[string]string)
	for _, key := range keys {
		if value, err := r.GetValue(ctx, key); err == nil {
			values[key] = value
		}
	}
	return values, nil
}

// v06w34AccountRepo records temp-unschedulable writes so a trip would be visible.
type v06w34AccountRepo struct {
	*openAIWSSilentRetryAccountRepoStub
	mu    sync.Mutex
	trips int
}

func (r *v06w34AccountRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trips++
	return nil
}

// v06w34Upstream answers each account with a fixed HTTP status and a JSON error body.
type v06w34Upstream struct {
	service.HTTPUpstream
	mu       sync.Mutex
	status   map[int64]int
	accounts []int64
}

func (u *v06w34Upstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.accounts = append(u.accounts, accountID)
	u.mu.Unlock()
	code := u.status[accountID]
	if code == 0 || code == http.StatusOK {
		raw, _ := io.ReadAll(req.Body)
		if strings.Contains(string(raw), `"stream":true`) {
			sse := "event: response.completed\n" +
				`data: {"type":"response.completed","response":{"id":"resp_ok","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
		}
		body := `{"id":"resp_ok","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"upstream_error","message":"synthetic"}}`))}, nil
}

func (u *v06w34Upstream) calls() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.accounts...)
}

func v06w34PoolAccount(id int64, priority int) service.Account {
	return service.Account{
		ID: id, Name: "acct", Platform: service.PlatformOpenAI,
		Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Priority: priority,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test", "pool_mode": true, "pool_mode_retry_count": 0},
	}
}

// v06w34Run drives one endpoint against a fresh gateway. It returns the recorder,
// the breaker record calls, and the upstream account order.
func v06w34Run(t *testing.T, endpoint string, accounts []service.Account, status map[int64]int) (*httptest.ResponseRecorder, []int64, []int64) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.MaxAccountSwitches = 1

	repo := &v06w34AccountRepo{openAIWSSilentRetryAccountRepoStub: &openAIWSSilentRetryAccountRepoStub{accounts: accounts}}
	cache := &v06w34BreakerCache{}
	settings := service.NewSettingService(&v06w34SettingRepo{}, cfg)
	rl := service.NewRateLimitService(repo, nil, cfg, nil, nil)
	rl.SetSettingService(settings)
	rl.SetOpenAIAPIKeyHealthCache(cache)

	upstream := &v06w34Upstream{status: status}
	group := &service.Group{ID: 4411, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gatewaySvc := service.NewOpenAIGatewayService(
		repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), rl, billingCacheSvc, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(
		gatewaySvc,
		service.NewConcurrencyService(nil),
		billingCacheSvc,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, cfg,
	)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	var path, body string
	switch endpoint {
	case "responses":
		path, body = "/openai/v1/responses", `{"model":"gpt-5.6-sol","input":"hello"}`
	case "messages":
		path, body = "/openai/v1/messages", `{"model":"gpt-5.6-sol","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`
	case "chat":
		path, body = "/openai/v1/chat/completions", `{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hello"}]}`
	}
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID: 1811, GroupID: &group.ID,
		User:  &service.User{ID: 1711, Status: service.StatusActive},
		Group: group,
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1711, Concurrency: 0})

	switch endpoint {
	case "responses":
		h.Responses(c)
	case "messages":
		h.Messages(c)
	case "chat":
		h.ChatCompletions(c)
	}
	require.Zero(t, repo.trips, "threshold is 100, so the breaker must not trip")
	return rec, cache.snapshot(), upstream.calls()
}

// A genuine 500 on the first account fails over to the second account. Exactly one
// breaker record is written, for the failing account, on every hook site.
func TestV06W34BreakerCountsGenuine5xxFailoverOnce(t *testing.T) {
	for _, endpoint := range []string{"responses", "messages", "chat"} {
		t.Run(endpoint, func(t *testing.T) {
			accounts := []service.Account{v06w34PoolAccount(9101, 1), v06w34PoolAccount(9102, 2)}
			rec, records, order := v06w34Run(t, endpoint, accounts, map[int64]int{9101: http.StatusInternalServerError})
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []int64{9101, 9102}, order)
			require.Equal(t, []int64{9101}, records)
		})
	}
}

// A 502 is on the pool-mode same-account retry list, so it is excluded from the breaker.
func TestV06W34BreakerExcludesSameAccountRetryable502(t *testing.T) {
	for _, endpoint := range []string{"responses", "messages", "chat"} {
		t.Run(endpoint, func(t *testing.T) {
			accounts := []service.Account{v06w34PoolAccount(9301, 1), v06w34PoolAccount(9302, 2)}
			_, records, _ := v06w34Run(t, endpoint, accounts, map[int64]int{9301: http.StatusBadGateway})
			require.Empty(t, records)
		})
	}
}

// A 400 on the first account is a client error. It fails over nowhere and must not count.
func TestV06W34BreakerIgnoresClientError(t *testing.T) {
	for _, endpoint := range []string{"responses", "messages", "chat"} {
		t.Run(endpoint, func(t *testing.T) {
			accounts := []service.Account{v06w34PoolAccount(9201, 1), v06w34PoolAccount(9202, 2)}
			_, records, _ := v06w34Run(t, endpoint, accounts, map[int64]int{9201: http.StatusBadRequest})
			require.Empty(t, records)
		})
	}
}
