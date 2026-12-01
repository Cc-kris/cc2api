package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Chat-only API-key pool retry through the real Messages handler. The first
// configured retryable status is retried on the same account, which then
// succeeds once. The request is charged once and never dispatched to Responses.
func TestOpenAIMessagesChatOnlyPoolRetrySameAccountSucceedsOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	func() {
		const (
			apiOrigin   = "https://ac102-pool-upstream.invalid"
			accountID   = int64(10301)
			requestBody = `{"model":"gpt-5.4","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"pool prompt"}]}`
			rateLimit   = `{"error":{"type":"rate_limit_error","message":"synthetic rate limit"}}`
			chatReply   = `{"id":"chatcmpl-pool","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"pool reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":21,"completion_tokens":8,"total_tokens":29}}`
		)
		account := service.Account{
			ID: accountID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
			Credentials: map[string]any{
				"api_key":                      "fixture-api-credential",
				"base_url":                     apiOrigin,
				"pool_mode":                    true,
				"pool_mode_retry_count":        float64(1),
				"pool_mode_retry_status_codes": []any{float64(http.StatusTooManyRequests)},
			},
			Extra: map[string]any{
				openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions),
			},
		}
		upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
			accountID: {
				{body: rateLimit, status: http.StatusTooManyRequests},
				{body: chatReply},
			},
		})
		usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
		cfg := &config.Config{}
		cfg.Default.RateMultiplier = 1
		cfg.Gateway.MaxAccountSwitches = 1
		cache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
		t.Cleanup(cache.Stop)
		concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
			acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		})
		gateway := service.NewOpenAIGatewayService(
			&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}},
			usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
			service.NewBillingService(cfg, nil), nil, cache, upstream, &service.DeferredService{},
			nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, concurrency, cache, &service.APIKeyService{}, nil, nil, nil, cfg)
		group := &service.Group{ID: 10302, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1, AllowMessagesDispatch: true}
		user := &service.User{ID: 10303, Balance: 10, Concurrency: 1, Status: service.StatusActive}
		key := &service.APIKey{ID: 10304, UserID: user.ID, User: user, Group: group, GroupID: &group.ID, Status: service.StatusActive}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
		})
		router.POST("/v1/messages", h.Messages)
		rec := httptest.NewRecorder()
		// Only the request runs in the bubble: the 500 ms same-account retry delay
		// then elapses on the fake clock. Cache janitors started during setup stay outside it.
		synctest.Test(t, func(*testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(requestBody)))
		})

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "pool reply", gjson.GetBytes(rec.Body.Bytes(), "content.0.text").String())

		// Same account twice: the 429 and the successful retry. No other account, no Responses path.
		require.Equal(t, 2, upstream.callCount(accountID), "one same-account pool retry")
		require.Len(t, upstream.requests, 2)
		for _, req := range upstream.requests {
			require.Equal(t, accountID, req.accountID)
			require.Equal(t, "/v1/chat/completions", req.path)
			require.False(t, gjson.GetBytes(req.body, "input").Exists(), "Responses shape must not be dispatched")
			require.Equal(t, "pool prompt", gjson.GetBytes(req.body, "messages.0.content").String())
		}

		charges, calls := billing.snapshot()
		logs := usage.snapshot()
		require.Equal(t, 1, calls, "exactly one billing apply")
		require.Len(t, charges, 1)
		require.Len(t, logs, 1)
		require.Equal(t, accountID, logs[0].AccountID)
		require.Equal(t, 21, logs[0].InputTokens)
		require.Equal(t, 8, logs[0].OutputTokens)
	}()
}
