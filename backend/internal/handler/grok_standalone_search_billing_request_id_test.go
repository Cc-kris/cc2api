package handler

// V06-T33 AC95 / R07 / R15 / R17：/v1/web_search 的 forced billing event ID
// 必须先于 client/local context，避免相同 client ID 的独立请求被合并扣款。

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
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokStandaloneSearchForcedBillingIDKeepsSharedClientIDIndependent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	upstream := &grokStandaloneFakeUpstream{}
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: 9501, Name: "grok-search-id", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic"},
	}}}
	records := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 8)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	defer billing.Stop()
	gateway := service.NewOpenAIGatewayService(accounts, records, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	concurrency := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(concurrency), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	price := decimal.NewFromInt(10)
	groupID := int64(95)
	newCtx := func(path, body string) (*httptest.ResponseRecorder, *gin.Context) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.ClientRequestID, "shared-client-id"))
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 95, GroupID: &groupID, User: &service.User{ID: 66, Status: service.StatusActive}, Group: &service.Group{
			ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1, SearchPricePer1K: &price,
		}})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 66, Concurrency: 1})
		return w, c
	}

	// 两次独立的 /v1/web_search 携带完全相同的 client ID：各自仍必须有自己的
	// forced 结算 ID，否则 usage_logs 的 (request_id, api_key_id) 会合并两次扣款。
	for i := 0; i < 2; i++ {
		w, c := newCtx("/v1/web_search", `{"query":"independent billing","max_results":1}`)
		h.XSearch(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}

	// 普通 /v1/responses 请求保持旧优先级：client ID 仍覆盖普通上游 ID。
	w, c := newCtx("/v1/responses", `{"model":"grok","input":"ordinary prompt","stream":false}`)
	h.Responses(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	ids := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		select {
		case log := <-records.created:
			ids = append(ids, log.RequestID)
		case <-time.After(2 * time.Second):
			t.Fatalf("expected 3 usage records, got %d: %v", len(ids), ids)
		}
	}
	require.True(t, strings.HasPrefix(ids[0], "web_search:"), ids[0])
	require.True(t, strings.HasPrefix(ids[1], "web_search:"), ids[1])
	require.NotEqual(t, ids[0], ids[1], "same client ID must not merge two independent searches")
	// 普通 Responses 请求不得继承搜索入口的 forced 事件 ID。
	require.False(t, strings.HasPrefix(ids[2], "web_search:"), ids[2])
}

// grokForcedIDFailoverUpstream 按账号返回 503 或成功响应，并按请求的 stream 标志
// 选择 JSON / SSE 形态，模拟真实 Grok 上游在换号重试时的行为。
type grokForcedIDFailoverUpstream struct {
	mu          sync.Mutex
	failAccount int64
	hits        map[int64]int
	paths       []string
}

func newGrokForcedIDFailoverUpstream(failAccount int64) *grokForcedIDFailoverUpstream {
	return &grokForcedIDFailoverUpstream{failAccount: failAccount, hits: map[int64]int{}}
}

func (u *grokForcedIDFailoverUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	u.hits[accountID]++
	u.paths = append(u.paths, req.URL.Path)
	u.mu.Unlock()
	if accountID == u.failAccount {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"fixture unavailable"}}`)),
		}, nil
	}
	result := `{"id":"resp_search","object":"response","status":"completed","output":[{"id":"native_search","type":"web_search_call","status":"completed","action":{"sources":[{"url":"https://example.test/results","title":"Result","snippet":"Matches query"}]}}],"usage":{"input_tokens":300,"output_tokens":20}}`
	contentType := "application/json"
	if gjson.GetBytes(body, "stream").Bool() {
		contentType = "text/event-stream"
		result = `event: response.completed` + "\n" + `data: {"type":"response.completed","response":` + result + "}\n\n"
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {contentType}},
		Body:       io.NopCloser(strings.NewReader(result)),
	}, nil
}

func (u *grokForcedIDFailoverUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, limit int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, limit)
}

func (u *grokForcedIDFailoverUpstream) callCount(accountID int64) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[accountID]
}

func TestGrokStandaloneSearchForcedBillingIDStableAcrossFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const firstID, secondID = 9511, 9512
	price := decimal.NewFromInt(10)
	group := &service.Group{ID: 9510, Platform: service.PlatformGrok, Status: service.StatusActive,
		RateMultiplier: 1, SearchPricePer1K: &price}
	user := &service.User{ID: 9513, Balance: 10, Status: service.StatusActive}
	key := &service.APIKey{ID: 9514, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
	accounts := make([]service.Account, 0, 2)
	for priority, id := range []int64{firstID, secondID} {
		accounts = append(accounts, service.Account{
			ID: id, GroupIDs: []int64{group.ID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Priority: priority, Concurrency: 1,
			Credentials: map[string]any{"api_key": "fixture-token", "base_url": "https://forced-id.invalid"},
		})
	}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 1
	upstream := newGrokForcedIDFailoverUpstream(firstID)
	billing := service.NewBillingCacheService(nil, snapshotBalanceUserRepo{}, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	usageRepo := &streamBillingUsageLogRepo{}
	billingRepo := newStreamBillingRepo()
	accountRepo := &grokAC95SearchAccountRepo{openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{accounts: accounts}}
	svc := service.NewOpenAIGatewayService(
		accountRepo, usageRepo, billingRepo, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	acquire := func(context.Context, int64, int, string) (bool, error) { return true, nil }
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{acquireUserSlotFn: acquire, acquireAccountSlotFn: acquire})
	h := NewOpenAIGatewayHandler(svc, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/web_search", strings.NewReader(`{"query":"failover billing","max_results":1}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.ClientRequestID, "shared-client-id"))
	c.Set(string(middleware2.ContextKeyAPIKey), key)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: user.ID, Concurrency: 1})
	h.XSearch(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// 换号重试：两次上游调用只产生一次用量与一次扣款，且使用入口绑定的 forced ID。
	require.Equal(t, 1, upstream.callCount(firstID))
	require.Equal(t, 1, upstream.callCount(secondID))
	logs := usageRepo.snapshot()
	require.Len(t, logs, 1)
	require.True(t, strings.HasPrefix(logs[0].RequestID, "web_search:"), logs[0].RequestID)
	require.EqualValues(t, secondID, logs[0].AccountID)
	applied, calls := billingRepo.snapshot()
	require.Equal(t, 1, calls)
	require.Len(t, applied, 1)
	require.Equal(t, logs[0].RequestID, applied[0].RequestID)
}
