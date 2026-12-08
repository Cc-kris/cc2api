package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T69 / AC153 — native Gemini /v1beta digest-chain fallback.
//
// GeminiV1BetaModels derives a digest chain from the request contents when the
// generic sticky key has no binding (sessionBoundAccountID == 0). A matching
// chain (longest prefix) reuses the account that served the earlier turn. On
// success the handler saves the chain for the account that served the request.
// These tests drive that path through the real handler with an in-memory
// DigestSessionStore and a synthetic upstream. No network is used.

const (
	digestT69GroupID     = int64(7001)
	digestT69FirstID     = int64(69101)
	digestT69SecondID    = int64(69102)
	digestT69ClientModel = "gemini-2.5-flash"
	digestT69FirstModel  = "gemini-2.5-pro"
	digestT69SecondModel = "gemini-3.1-pro" // Built-in pricing in the offline billing fixture.
	digestT69Action      = ":generateContent"
	digestT69Success     = `{"responseId":"digest-t69-response","candidates":[{"content":{"role":"model","parts":[{"text":"digest t69 success"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":3,"totalTokenCount":14}}`
	digestT69Rejected    = `{"error":{"code":429,"message":"digest t69 rejection","status":"RESOURCE_EXHAUSTED"}}`
	digestT69ClientIP    = "198.51.100.69"
	digestT69UserAgent   = "digest-t69-client/1.0"
)

// digestT69Cache wraps the T69 in-memory sticky cache. readErr and setErr, when
// set, make every sticky read or write fail, modelling a Redis outage.
type digestT69Cache struct {
	*t69StickyCache
	readErr error
	setErr  error
}

func (c *digestT69Cache) GetSessionAccountID(ctx context.Context, groupID int64, hash string) (int64, error) {
	if c.readErr != nil {
		return 0, c.readErr
	}
	return c.t69StickyCache.GetSessionAccountID(ctx, groupID, hash)
}

func (c *digestT69Cache) SetSessionAccountID(ctx context.Context, groupID int64, hash string, accountID int64, ttl time.Duration) error {
	if c.setErr != nil {
		return c.setErr
	}
	return c.t69StickyCache.SetSessionAccountID(ctx, groupID, hash, accountID, ttl)
}

// newDigestT69Harness mirrors newT69StickyHarness, except that it passes a real
// DigestSessionStore into GatewayService so the digest fallback is active. The
// store is returned so tests can seed and inspect it.
func newDigestT69Harness(t *testing.T, accounts []*service.Account, steps map[int64][]streamBillingUpstreamStep, cache service.GatewayCache) (*streamBillingHarness, *service.DigestSessionStore) {
	t.Helper()
	return newDigestT69HarnessWithPricing(t, accounts, steps, cache, nil)
}

func newDigestT69HarnessWithPricing(t *testing.T, accounts []*service.Account, steps map[int64][]streamBillingUpstreamStep, cache service.GatewayCache, pricing *service.PricingService) (*streamBillingHarness, *service.DigestSessionStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	for _, account := range accounts {
		account.AccountGroups = []service.AccountGroup{{AccountID: account.ID, GroupID: digestT69GroupID}}
	}
	group := &service.Group{
		ID:                 digestT69GroupID,
		Hydrated:           true,
		Platform:           service.PlatformGemini,
		Status:             service.StatusActive,
		RateMultiplier:     1,
		FailoverOnAnyError: false,
	}

	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxLineSize = 1 << 20
	cfg.Gateway.FailoverOnAnyError = false
	cfg.Gateway.FailoverSameAccountRetries = 0

	upstream := newStreamBillingUpstream(steps)
	schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: accounts}, nil, nil, nil, nil)

	eligibilityCfg := &config.Config{RunMode: config.RunModeSimple}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, eligibilityCfg, nil)

	usageRepo := &streamBillingUsageLogRepo{}
	billingRepo := newStreamBillingRepo()
	digestStore := service.NewDigestSessionStore()

	gwSvc := service.NewGatewayService(
		nil, &streamBillingGroupRepo{group: group}, usageRepo, billingRepo,
		nil, nil, nil, cache, cfg, schedulerSnapshot, nil,
		service.NewBillingService(cfg, pricing), &service.RateLimitService{}, billingCacheSvc,
		nil, upstream, &service.DeferredService{}, nil, nil, nil, digestStore, nil, nil, nil, nil, nil, nil,
	)

	h := &GatewayHandler{
		gatewayService:      gwSvc,
		billingCacheService: billingCacheSvc,
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{
			acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
				return true, nil
			},
		}), SSEPingFormatClaude, 0),
		maxAccountSwitches:       3,
		maxAccountSwitchesGemini: 3,
		cfg:                      cfg,
	}

	apiKey := &service.APIKey{
		ID:      8001,
		UserID:  9001,
		GroupID: &group.ID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 9001, Concurrency: 10, Balance: 10, Status: service.StatusActive},
		Group:   group,
	}

	return &streamBillingHarness{
		handler:  h,
		upstream: upstream,
		billing:  billingRepo,
		usage:    usageRepo,
		group:    group,
		apiKey:   apiKey,
		accounts: accounts,
		cleanup:  billingCacheSvc.Stop,
	}, digestStore
}

func digestT69Account(id int64, priority int, mapped string) *service.Account {
	account := newStreamBillingAccount(id, 0, priority)
	account.Platform = service.PlatformGemini
	account.Credentials = map[string]any{
		"api_key":       "fixture-only",
		"base_url":      "https://digest-t69.invalid",
		"model_mapping": map[string]any{digestT69ClientModel: mapped},
	}
	return account
}

// digestT69Body builds a native generateContent body. Turns alternate between
// "user" and "model" in the order given, so each turn adds one digest segment.
func digestT69Body(t *testing.T, texts ...string) []byte {
	t.Helper()
	contents := make([]map[string]any, 0, len(texts))
	for i, text := range texts {
		role := "user"
		if i%2 == 1 {
			role = "model"
		}
		contents = append(contents, map[string]any{
			"role":  role,
			"parts": []map[string]any{{"text": text}},
		})
	}
	body, err := json.Marshal(map[string]any{"contents": contents})
	require.NoError(t, err)
	return body
}

// digestT69Serve sends one native generateContent request through the real
// GeminiV1BetaModels handler and returns the recorder.
func digestT69Serve(t *testing.T, h *streamBillingHarness, body []byte) *httptest.ResponseRecorder {
	t.Helper()

	accounts := &ac153GeminiAccountRepository{}
	limiter := service.NewRateLimitService(accounts, nil, h.handler.cfg, nil, nil)
	h.handler.geminiCompatService = service.NewGeminiMessagesCompatService(accounts, nil, nil, nil, nil, limiter, h.upstream, nil, h.handler.cfg)

	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 4})
	t.Cleanup(pool.Stop)
	h.handler.usageRecordWorkerPool = pool

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx := context.WithValue(t.Context(), ctxkey.Group, h.group)
	// V08-T02 起网关改为经 middleware.SecurityClientIP 取客户端 IP，它优先读
	// SessionBindingContext 注入的会话指纹；这里模拟该中间件，让摘要前缀 hash
	// 与 digestT69Keys 用同一份客户端 IP 计算。
	ctx = service.WithSessionBinding(ctx, &service.SessionBinding{IP: digestT69ClientIP, UserAgent: digestT69UserAgent})
	path := "/v1beta/models/" + digestT69ClientModel + digestT69Action
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("User-Agent", digestT69UserAgent)
	c.Request.Header.Set("CF-Connecting-IP", digestT69ClientIP)
	c.Params = gin.Params{{Key: "modelAction", Value: "/" + digestT69ClientModel + digestT69Action}}
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.GeminiV1BetaModels(c)

	pool.Stop()
	return rec
}

// digestT69ServedAccounts returns the account ID of every upstream attempt, in order.
func digestT69ServedAccounts(h *streamBillingHarness) []int64 {
	ids := make([]int64, 0, len(h.upstream.requests))
	for _, req := range h.upstream.requests {
		ids = append(ids, req.accountID)
	}
	return ids
}

// digestT69Keys returns the prefix hash and digest chain the handler computes
// for a body sent with digestT69ClientIP, digestT69UserAgent and the test model.
func digestT69Keys(t *testing.T, body []byte) (prefixHash, chain string) {
	t.Helper()
	var req antigravity.GeminiRequest
	require.NoError(t, json.Unmarshal(body, &req))
	chain = service.BuildGeminiDigestChain(&req)
	require.NotEmpty(t, chain)
	prefixHash = service.GenerateGeminiPrefixHash(9001, 8001, digestT69ClientIP, digestT69UserAgent, service.PlatformGemini, digestT69ClientModel)
	return prefixHash, chain
}

// TestGeminiV1BetaDigest_T69FallbackBindsMatchedAccountOverPriority seeds the
// digest store with an earlier turn served by the lower-priority account. The
// next turn must reuse that account even though the other account has better
// priority, and the success must move the digest entry to the served chain.
func TestGeminiV1BetaDigest_T69FallbackBindsMatchedAccountOverPriority(t *testing.T) {
	first := digestT69Account(digestT69FirstID, 0, digestT69FirstModel)
	second := digestT69Account(digestT69SecondID, 1, digestT69SecondModel)
	steps := map[int64][]streamBillingUpstreamStep{
		digestT69FirstID:  {{body: digestT69Success}},
		digestT69SecondID: {{body: digestT69Success}},
	}
	cache := &digestT69Cache{t69StickyCache: newT69StickyCache()}
	h, store := newDigestT69Harness(t, []*service.Account{first, second}, steps, cache)
	t.Cleanup(h.cleanup)

	const seedUUID = "digest-t69-seed-uuid"
	seedPrefix, seedChain := digestT69Keys(t, digestT69Body(t, "digest t69 turn one"))
	store.Save(digestT69GroupID, seedPrefix, seedChain, seedUUID, digestT69SecondID, "")

	body := digestT69Body(t, "digest t69 turn one", "digest t69 reply", "digest t69 turn two")
	rec := digestT69Serve(t, h, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "digest t69 success", gjson.Get(rec.Body.String(), "candidates.0.content.parts.0.text").String())
	require.Equal(t, []int64{digestT69SecondID}, digestT69ServedAccounts(h), "matched digest account must serve, not the priority-0 account")

	// This body also yields a non-empty content-hash sticky key, so the fallback
	// keeps that key instead of minting a digest key. After the serve, the
	// generic binding is written for the served account on that key.
	writes := cache.writeKeys()
	require.Len(t, writes, 1)
	require.Equal(t, "gemini:", writes[0].hash[:len("gemini:")])
	require.Equal(t, digestT69SecondID, cache.binding(digestT69GroupID, writes[0].hash),
		"the served account must be bound on the generic sticky key")

	// Success saves the full chain for the served account and drops the matched entry.
	newPrefix, newChain := digestT69Keys(t, body)
	require.Equal(t, seedPrefix, newPrefix)
	uuid, accountID, _, found := store.Find(digestT69GroupID, newPrefix, newChain)
	require.True(t, found)
	require.Equal(t, seedUUID, uuid)
	require.Equal(t, digestT69SecondID, accountID)
	_, _, _, found = store.Find(digestT69GroupID, seedPrefix, seedChain)
	require.False(t, found, "matched entry must be replaced once the new chain is saved")
}

// TestGeminiV1BetaDigest_T69SuccessSavesNewChain covers a chain with no prior
// match: the request goes to the priority-0 account, and success saves the
// chain against it under a freshly generated session UUID.
func TestGeminiV1BetaDigest_T69SuccessSavesNewChain(t *testing.T) {
	first := digestT69Account(digestT69FirstID, 0, digestT69FirstModel)
	second := digestT69Account(digestT69SecondID, 1, digestT69SecondModel)
	steps := map[int64][]streamBillingUpstreamStep{
		digestT69FirstID:  {{body: digestT69Success}},
		digestT69SecondID: {{body: digestT69Success}},
	}
	cache := &digestT69Cache{t69StickyCache: newT69StickyCache()}
	h, store := newDigestT69Harness(t, []*service.Account{first, second}, steps, cache)
	t.Cleanup(h.cleanup)

	body := digestT69Body(t, "digest t69 fresh turn")
	rec := digestT69Serve(t, h, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{digestT69FirstID}, digestT69ServedAccounts(h))

	prefix, chain := digestT69Keys(t, body)
	uuid, accountID, matchedChain, found := store.Find(digestT69GroupID, prefix, chain)
	require.True(t, found, "success must save the digest chain")
	require.NotEmpty(t, uuid)
	require.Equal(t, digestT69FirstID, accountID)
	require.Equal(t, chain, matchedChain)
}

// TestGeminiV1BetaDigest_T69FailoverUpdatesBinding binds the session to the
// lower-priority account, then makes that account reject the request. After
// failover the chain must point at the account that actually served it.
func TestGeminiV1BetaDigest_T69FailoverUpdatesBinding(t *testing.T) {
	first := digestT69Account(digestT69FirstID, 0, digestT69FirstModel)
	second := digestT69Account(digestT69SecondID, 1, digestT69SecondModel)
	steps := map[int64][]streamBillingUpstreamStep{
		digestT69FirstID:  {{body: digestT69Success}},
		digestT69SecondID: {{status: http.StatusTooManyRequests, body: digestT69Rejected}},
	}
	cache := &digestT69Cache{t69StickyCache: newT69StickyCache()}
	h, store := newDigestT69Harness(t, []*service.Account{first, second}, steps, cache)
	t.Cleanup(h.cleanup)

	const seedUUID = "digest-t69-failover-uuid"
	prefix, seedChain := digestT69Keys(t, digestT69Body(t, "digest t69 turn one"))
	store.Save(digestT69GroupID, prefix, seedChain, seedUUID, digestT69SecondID, "")

	body := digestT69Body(t, "digest t69 turn one", "digest t69 reply", "digest t69 turn two")
	rec := digestT69Serve(t, h, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "digest t69 success", gjson.Get(rec.Body.String(), "candidates.0.content.parts.0.text").String())
	require.Equal(t, []int64{digestT69SecondID, digestT69FirstID}, digestT69ServedAccounts(h),
		"the bound account must be tried first, then fail over to the surviving account")

	_, newChain := digestT69Keys(t, body)
	uuid, accountID, _, found := store.Find(digestT69GroupID, prefix, newChain)
	require.True(t, found)
	require.Equal(t, seedUUID, uuid)
	require.Equal(t, digestT69FirstID, accountID, "binding must follow the account that served the retried request")
}

// TestGeminiV1BetaDigest_T69CacheReadErrorDegrades pins what a Redis read error
// on the sticky lookup degrades to. The handler treats the session as unbound
// (the digest lookup itself still runs against the in-memory store), but the
// scheduler cannot read the in-memory binding either, so account selection
// falls back to priority order. The request must still succeed and record the
// digest entry for the account that served it.
func TestGeminiV1BetaDigest_T69CacheReadErrorDegrades(t *testing.T) {
	first := digestT69Account(digestT69FirstID, 0, digestT69FirstModel)
	second := digestT69Account(digestT69SecondID, 1, digestT69SecondModel)
	steps := map[int64][]streamBillingUpstreamStep{
		digestT69FirstID:  {{body: digestT69Success}},
		digestT69SecondID: {{body: digestT69Success}},
	}
	cache := &digestT69Cache{t69StickyCache: newT69StickyCache(), readErr: errors.New("redis: connection reset by peer")}
	h, store := newDigestT69Harness(t, []*service.Account{first, second}, steps, cache)
	t.Cleanup(h.cleanup)

	const seedUUID = "digest-t69-readerr-uuid"
	prefix, seedChain := digestT69Keys(t, digestT69Body(t, "digest t69 turn one"))
	store.Save(digestT69GroupID, prefix, seedChain, seedUUID, digestT69SecondID, "")

	body := digestT69Body(t, "digest t69 turn one", "digest t69 reply", "digest t69 turn two")
	rec := digestT69Serve(t, h, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "digest t69 success", gjson.Get(rec.Body.String(), "candidates.0.content.parts.0.text").String())
	require.Equal(t, []int64{digestT69FirstID}, digestT69ServedAccounts(h),
		"with sticky reads failing, selection degrades to priority order")

	_, newChain := digestT69Keys(t, body)
	_, accountID, _, found := store.Find(digestT69GroupID, prefix, newChain)
	require.True(t, found, "the digest save must still happen after a failed sticky read")
	require.Equal(t, digestT69FirstID, accountID, "the digest entry must track the account that actually served")
}

// TestGeminiV1BetaDigest_T69CacheWriteErrorDegrades proves a Redis write error
// while binding the sticky session is swallowed: the request still succeeds,
// selection degrades the same way as on a failed read (the binding never lands,
// so the scheduler cannot see it), and the digest save is unaffected.
func TestGeminiV1BetaDigest_T69CacheWriteErrorDegrades(t *testing.T) {
	first := digestT69Account(digestT69FirstID, 0, digestT69FirstModel)
	second := digestT69Account(digestT69SecondID, 1, digestT69SecondModel)
	steps := map[int64][]streamBillingUpstreamStep{
		digestT69FirstID:  {{body: digestT69Success}},
		digestT69SecondID: {{body: digestT69Success}},
	}
	cache := &digestT69Cache{t69StickyCache: newT69StickyCache(), setErr: errors.New("redis: connection reset by peer")}
	h, store := newDigestT69Harness(t, []*service.Account{first, second}, steps, cache)
	t.Cleanup(h.cleanup)

	const seedUUID = "digest-t69-writeerr-uuid"
	prefix, seedChain := digestT69Keys(t, digestT69Body(t, "digest t69 turn one"))
	store.Save(digestT69GroupID, prefix, seedChain, seedUUID, digestT69SecondID, "")

	body := digestT69Body(t, "digest t69 turn one", "digest t69 reply", "digest t69 turn two")
	rec := digestT69Serve(t, h, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{digestT69FirstID}, digestT69ServedAccounts(h),
		"the binding never persists, so selection falls back to priority order")

	_, newChain := digestT69Keys(t, body)
	_, accountID, _, found := store.Find(digestT69GroupID, prefix, newChain)
	require.True(t, found, "a failed sticky write must not prevent the digest save")
	require.Equal(t, digestT69FirstID, accountID, "the digest entry must track the account that actually served")
}
