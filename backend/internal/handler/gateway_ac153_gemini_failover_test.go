package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type ac153GeminiAccountRepository struct {
	service.AccountRepository
	rateLimited []int64
}

func (r *ac153GeminiAccountRepository) SetRateLimited(_ context.Context, id int64, _ time.Time) error {
	r.rateLimited = append(r.rateLimited, id)
	return nil
}

func TestGatewayGeminiNative_AC153FailoverPreservesRequestAndUsage(t *testing.T) {
	const (
		firstID      int64 = 15371
		secondID     int64 = 15372
		clientModel        = "gemini-2.5-flash"
		firstModel         = "gemini-2.5-pro"
		secondModel        = "gemini-3.1-pro" // Has built-in pricing in the offline billing fixture.
		action             = ":generateContent"
		upstreamPath       = "/v1beta/models/"
	)
	newAccount := func(id int64, priority int, mapped string) *service.Account {
		account := newStreamBillingAccount(id, 0, priority)
		account.Platform = service.PlatformGemini
		account.Credentials = map[string]any{
			"api_key":       "fixture-only",
			"base_url":      "https://ac153-gemini.invalid",
			"model_mapping": map[string]any{clientModel: mapped},
		}
		return account
	}
	body := []byte(`{"contents" : [{"role":"user","parts":[{"text":"保持原字节\/ ` + strings.Repeat("界", 32<<10) + `"}]}], "generationConfig":{"temperature":1.2300e-4}, "opaque":9007199254740993}`)
	const success = `{"responseId":"gemini-fixture-response","candidates":[{"content":{"role":"model","parts":[{"text":"fixture success"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":17,"candidatesTokenCount":5,"totalTokenCount":22}}`
	h := newStreamBillingHarness(t, false, []*service.Account{newAccount(firstID, 0, firstModel), newAccount(secondID, 1, secondModel)}, map[int64][]streamBillingUpstreamStep{
		firstID:  {{status: http.StatusTooManyRequests, body: `{"error":{"code":429,"message":"fixture rejection","status":"RESOURCE_EXHAUSTED"}}`}},
		secondID: {{body: success}},
	})
	t.Cleanup(h.cleanup)
	h.group.Platform = service.PlatformGemini
	accounts := &ac153GeminiAccountRepository{}
	limiter := service.NewRateLimitService(accounts, nil, h.handler.cfg, nil, nil)
	h.handler.geminiCompatService = service.NewGeminiMessagesCompatService(accounts, nil, nil, nil, nil, limiter, h.upstream, nil, h.handler.cfg)
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 2})
	t.Cleanup(pool.Stop)
	h.handler.usageRecordWorkerPool = pool

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx := context.WithValue(t.Context(), ctxkey.Group, h.group)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, upstreamPath+clientModel+action, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "modelAction", Value: "/" + clientModel + action}}
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.GeminiV1BetaModels(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "fixture success", gjson.Get(rec.Body.String(), "candidates.0.content.parts.0.text").String())
	require.NotContains(t, rec.Body.String(), "fixture rejection")
	require.NotEmpty(t, accounts.rateLimited)
	for _, id := range accounts.rateLimited {
		require.Equal(t, firstID, id, "the successful account must not be rate limited")
	}
	require.Len(t, h.upstream.requests, 2)
	for i, want := range []struct {
		accountID int64
		model     string
	}{{firstID, firstModel}, {secondID, secondModel}} {
		got := h.upstream.requests[i]
		require.Equal(t, want.accountID, got.accountID)
		require.Equal(t, upstreamPath+want.model+action, got.path)
		require.True(t, bytes.Equal(body, got.body), "attempt %d changed the wire body", i+1)
	}

	pool.Stop()
	require.EqualValues(t, 1, pool.Stats().SuccessfulTasks)
	usage := h.usage.snapshot()
	require.Len(t, usage, 1)
	require.Equal(t, secondID, usage[0].AccountID)
	require.Equal(t, 17, usage[0].InputTokens)
	require.Equal(t, 5, usage[0].OutputTokens)
	applied, calls := h.billing.snapshot()
	require.Equal(t, 1, calls)
	require.Len(t, applied, 1)
	require.Equal(t, secondID, applied[0].AccountID)
	require.Positive(t, applied[0].BalanceCost)
}
