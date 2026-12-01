package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T69 / AC153 — sticky session on the Messages→Gemini bridge.
//
// The /v1/messages handler on a Gemini group derives the session hash with
// GatewayService.GenerateSessionHash (metadata.user_id wins), prefixes it for
// the Gemini platform as "gemini:"+hash, then:
//   - reads the binding through GatewayService.GetCachedSessionAccountID
//     (prefetch) and again inside selectAccountWithMixedScheduling;
//   - excludes already-failed accounts via FailoverState.FailedAccountIDs, so a
//     rate-limited sticky account is skipped;
//   - writes the binding for the account that actually served the request.
//
// Digest-chain fallback (GatewayService.FindGeminiSession / SaveGeminiSession)
// is NOT on this route: it lives in gemini_v1beta_handler.go for native
// /v1beta/models/<model>:generateContent. These tests therefore only exercise
// the generic "gemini:"+sessionHash sticky key, never the digest store.

const (
	t69StickyDeviceID       = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	t69StickyAccountUUID    = "b1530000-0000-4000-8000-000000000069"
	t69StickySessionID      = "a1530000-0000-4000-8000-000000000069"
	t69StickyMetadataUserID = "user_" + t69StickyDeviceID + "_account_" + t69StickyAccountUUID + "_session_" + t69StickySessionID
	t69StickySessionKey     = "gemini:" + t69StickySessionID
	t69StickyGroupID        = int64(7001)
	// t69UnprefixedSessionKey is the hash before the Gemini prefix. Seeding
	// here must have no effect, which pins the production cache key.
	t69UnprefixedSessionKey = t69StickySessionID
)

type t69StickyCacheKey struct {
	groupID int64
	hash    string
}

// t69StickyCache is an in-memory GatewayCache. Only the four sticky-session
// methods are implemented; the rest fall through to the embedded interface.
// It records every read, write, refresh and delete so the test can pin the
// exact key the handler uses.
type t69StickyCache struct {
	service.GatewayCache
	mu        sync.Mutex
	entries   map[t69StickyCacheKey]int64
	reads     []t69StickyCacheKey
	writes    []t69StickyCacheKey
	refreshes []t69StickyCacheKey
	deletes   []t69StickyCacheKey
}

func newT69StickyCache() *t69StickyCache {
	return &t69StickyCache{entries: map[t69StickyCacheKey]int64{}}
}

func (c *t69StickyCache) GetSessionAccountID(_ context.Context, groupID int64, hash string) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := t69StickyCacheKey{groupID: groupID, hash: hash}
	c.reads = append(c.reads, key)
	return c.entries[key], nil
}

func (c *t69StickyCache) SetSessionAccountID(_ context.Context, groupID int64, hash string, accountID int64, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := t69StickyCacheKey{groupID: groupID, hash: hash}
	c.entries[key] = accountID
	c.writes = append(c.writes, key)
	return nil
}

func (c *t69StickyCache) RefreshSessionTTL(_ context.Context, groupID int64, hash string, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshes = append(c.refreshes, t69StickyCacheKey{groupID: groupID, hash: hash})
	return nil
}

func (c *t69StickyCache) DeleteSessionAccountID(_ context.Context, groupID int64, hash string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := t69StickyCacheKey{groupID: groupID, hash: hash}
	delete(c.entries, key)
	c.deletes = append(c.deletes, key)
	return nil
}

func (c *t69StickyCache) seed(groupID int64, hash string, accountID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[t69StickyCacheKey{groupID: groupID, hash: hash}] = accountID
}

func (c *t69StickyCache) binding(groupID int64, hash string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[t69StickyCacheKey{groupID: groupID, hash: hash}]
}

func (c *t69StickyCache) writeKeys() []t69StickyCacheKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]t69StickyCacheKey(nil), c.writes...)
}

func (c *t69StickyCache) readKeys() []t69StickyCacheKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]t69StickyCacheKey(nil), c.reads...)
}

// newT69StickyHarness builds the same handler wiring as newStreamBillingHarness
// but supplies a real (in-memory) GatewayCache so sticky bindings persist
// across requests, and marks the group as Gemini from the start.
func newT69StickyHarness(t *testing.T, accounts []*service.Account, steps map[int64][]streamBillingUpstreamStep, cache service.GatewayCache) *streamBillingHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	for _, account := range accounts {
		account.AccountGroups = []service.AccountGroup{{AccountID: account.ID, GroupID: t69StickyGroupID}}
	}
	group := &service.Group{
		ID:                 t69StickyGroupID,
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

	// Admission/billing stay in simple mode; GatewayService keeps the standard
	// config so RecordUsage takes the real applyUsageBilling path.
	eligibilityCfg := &config.Config{RunMode: config.RunModeSimple}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, eligibilityCfg, nil)

	usageRepo := &streamBillingUsageLogRepo{}
	billingRepo := newStreamBillingRepo()

	gwSvc := service.NewGatewayService(
		nil, &streamBillingGroupRepo{group: group}, usageRepo, billingRepo,
		nil, nil, nil, cache, cfg, schedulerSnapshot, nil,
		service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
		nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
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
	}
}

// t69StickyMessagesBody carries a legacy metadata.user_id whose session id is
// t69StickySessionID, so GenerateSessionHash returns it verbatim.
func t69StickyMessagesBody() []byte {
	return []byte(`{"model":"` + t69GeminiClientModel + `","max_tokens":64,"stream":false,` +
		`"system":"t69 sticky 粘性会话",` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"` + strings.Repeat("粘", 64) + `"}]}],` +
		`"metadata":{"user_id":"` + t69StickyMetadataUserID + `"}}`)
}

// t69StickyServe runs one Messages request through the real handler on the
// harness's Gemini group.
func t69StickyServe(t *testing.T, h *streamBillingHarness, body []byte) (*httptest.ResponseRecorder, *t69GeminiRateLimitRepo) {
	t.Helper()

	accounts := &t69GeminiRateLimitRepo{}
	limiter := service.NewRateLimitService(accounts, nil, h.handler.cfg, nil, nil)
	h.handler.geminiCompatService = service.NewGeminiMessagesCompatService(accounts, nil, nil, nil, nil, limiter, h.upstream, nil, h.handler.cfg)

	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 4})
	t.Cleanup(pool.Stop)
	h.handler.usageRecordWorkerPool = pool

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx := context.WithValue(t.Context(), ctxkey.Group, h.group)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.Messages(c)

	pool.Stop()
	return rec, accounts
}

func t69StickyRequireServed(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "t69 fixture success", gjson.Get(rec.Body.String(), "content.0.text").String(), rec.Body.String())
}

// TestGatewayMessagesGemini_AC153T69StickyExistingBindingHonored proves an
// existing binding wins over priority order: the bound account is served even
// though the other account has better priority and has never been used.
func TestGatewayMessagesGemini_AC153T69StickyExistingBindingHonored(t *testing.T) {
	body := t69StickyMessagesBody()
	first := t69GeminiAccount(t69GeminiFirstAccountID, 0, map[string]any{t69GeminiClientModel: t69GeminiMappedFirstModel})
	second := t69GeminiAccount(t69GeminiSecondAccountID, 1, map[string]any{t69GeminiClientModel: t69GeminiMappedLastModel})

	cache := newT69StickyCache()
	cache.seed(t69StickyGroupID, t69StickySessionKey, t69GeminiSecondAccountID)

	h := newT69StickyHarness(t, []*service.Account{first, second}, map[int64][]streamBillingUpstreamStep{
		t69GeminiFirstAccountID:  {{body: t69GeminiSuccessBody}},
		t69GeminiSecondAccountID: {{body: t69GeminiSuccessBody}},
	}, cache)
	t.Cleanup(h.cleanup)

	rec, _ := t69StickyServe(t, h, body)
	t69StickyRequireServed(t, rec)

	require.Len(t, h.upstream.requests, 1)
	require.Equal(t, t69GeminiSecondAccountID, h.upstream.requests[0].accountID,
		"existing sticky binding must win over the priority-0 account")
	require.Equal(t, t69GeminiPath(t69GeminiMappedLastModel), h.upstream.requests[0].path)
	require.Zero(t, h.upstream.callCount(t69GeminiFirstAccountID),
		"the non-bound account must not be dialed on a sticky hit")

	// Reads must target the gemini-prefixed key in the request's group.
	require.Contains(t, cache.readKeys(), t69StickyCacheKey{groupID: t69StickyGroupID, hash: t69StickySessionKey})
	require.Equal(t, t69GeminiSecondAccountID, cache.binding(t69StickyGroupID, t69StickySessionKey))
	require.Empty(t, cache.deletes)

	usage := h.waitBilling(t, 1)
	require.Len(t, usage, 1)
	require.Equal(t, t69GeminiSecondAccountID, usage[0].AccountID)
	require.Equal(t, t69GeminiClientModel, usage[0].RequestedModel)
	require.NotNil(t, usage[0].UpstreamModel)
	require.Equal(t, t69GeminiMappedLastModel, *usage[0].UpstreamModel)
	require.Equal(t, 17, usage[0].InputTokens)
	require.Equal(t, 5, usage[0].OutputTokens)
}

// TestGatewayMessagesGemini_AC153T69StickyNewBindingAfterSuccess proves a
// successful request writes the binding for the serving account under the
// exact "gemini:"+hash key, and a later request honors it after priorities
// flip so priority alone could not explain the choice.
func TestGatewayMessagesGemini_AC153T69StickyNewBindingAfterSuccess(t *testing.T) {
	body := t69StickyMessagesBody()
	first := t69GeminiAccount(t69GeminiFirstAccountID, 0, map[string]any{t69GeminiClientModel: t69GeminiMappedFirstModel})
	second := t69GeminiAccount(t69GeminiSecondAccountID, 1, map[string]any{t69GeminiClientModel: t69GeminiMappedLastModel})

	cache := newT69StickyCache()
	h := newT69StickyHarness(t, []*service.Account{first, second}, map[int64][]streamBillingUpstreamStep{
		t69GeminiFirstAccountID:  {{body: t69GeminiSuccessBody}},
		t69GeminiSecondAccountID: {{body: t69GeminiSuccessBody}},
	}, cache)
	t.Cleanup(h.cleanup)
	require.Zero(t, cache.binding(t69StickyGroupID, t69StickySessionKey), "no binding before the first request")

	rec, _ := t69StickyServe(t, h, body)
	t69StickyRequireServed(t, rec)
	require.Len(t, h.upstream.requests, 1)
	require.Equal(t, t69GeminiFirstAccountID, h.upstream.requests[0].accountID, "priority 0 serves the first request")

	require.Equal(t, []t69StickyCacheKey{{groupID: t69StickyGroupID, hash: t69StickySessionKey}}, cache.writeKeys(),
		"the handler must bind the serving account under gemini:<session hash>")
	require.Equal(t, t69GeminiFirstAccountID, cache.binding(t69StickyGroupID, t69StickySessionKey))

	// Make the unbound account strictly preferable by priority; only the
	// binding can route the second request back to the first account.
	first.Priority = 9
	second.Priority = 0

	rec, _ = t69StickyServe(t, h, body)
	t69StickyRequireServed(t, rec)

	require.Len(t, h.upstream.requests, 2)
	require.Equal(t, t69GeminiFirstAccountID, h.upstream.requests[1].accountID,
		"the binding written by the first request must be reused")
	require.Zero(t, h.upstream.callCount(t69GeminiSecondAccountID))
	require.Len(t, cache.writeKeys(), 1, "a sticky hit must not rewrite the binding")
	require.Equal(t, t69GeminiFirstAccountID, cache.binding(t69StickyGroupID, t69StickySessionKey))
}

// TestGatewayMessagesGemini_AC153T69StickyBindingRewrittenOnFailover proves the
// bound account is tried first, excluded after a 429, and the successful
// account replaces the binding — while every attempt still rebuilds the same
// Gemini body from the original Messages body.
func TestGatewayMessagesGemini_AC153T69StickyBindingRewrittenOnFailover(t *testing.T) {
	body := t69StickyMessagesBody()
	// The bound account has the worse priority so the test cannot pass by
	// priority order alone.
	first := t69GeminiAccount(t69GeminiFirstAccountID, 1, map[string]any{t69GeminiClientModel: t69GeminiMappedFirstModel})
	second := t69GeminiAccount(t69GeminiSecondAccountID, 0, map[string]any{t69GeminiClientModel: t69GeminiMappedLastModel})

	cache := newT69StickyCache()
	cache.seed(t69StickyGroupID, t69StickySessionKey, t69GeminiFirstAccountID)

	h := newT69StickyHarness(t, []*service.Account{first, second}, t69GeminiSteps(), cache)
	t.Cleanup(h.cleanup)

	rec, rateLimitRepo := t69StickyServe(t, h, body)
	t69StickyRequireServed(t, rec)
	require.NotContains(t, rec.Body.String(), "t69 fixture rejection")

	require.Len(t, h.upstream.requests, 2)
	require.Equal(t, t69GeminiFirstAccountID, h.upstream.requests[0].accountID, "bound account is tried first")
	require.Equal(t, t69GeminiPath(t69GeminiMappedFirstModel), h.upstream.requests[0].path)
	require.Equal(t, t69GeminiSecondAccountID, h.upstream.requests[1].accountID, "failed bound account is excluded")
	require.Equal(t, t69GeminiPath(t69GeminiMappedLastModel), h.upstream.requests[1].path)
	require.True(t, bytes.Equal(h.upstream.requests[0].body, h.upstream.requests[1].body),
		"each attempt must rebuild from the original Messages body")

	// Only the rejected account may be rate limited, and the surviving account
	// must own the binding afterwards.
	require.NotEmpty(t, rateLimitRepo.rateLimited)
	for _, id := range rateLimitRepo.rateLimited {
		require.Equal(t, t69GeminiFirstAccountID, id)
	}
	require.Contains(t, cache.readKeys(), t69StickyCacheKey{groupID: t69StickyGroupID, hash: t69StickySessionKey})
	require.Equal(t, t69GeminiSecondAccountID, cache.binding(t69StickyGroupID, t69StickySessionKey),
		"the successful account replaces the failed binding")
	require.Equal(t, t69StickyCacheKey{groupID: t69StickyGroupID, hash: t69StickySessionKey}, cache.writeKeys()[len(cache.writeKeys())-1])

	usage := h.waitBilling(t, 1)
	require.Len(t, usage, 1)
	require.Equal(t, t69GeminiSecondAccountID, usage[0].AccountID)
	require.Equal(t, t69GeminiClientModel, usage[0].RequestedModel)
	require.NotNil(t, usage[0].UpstreamModel)
	require.Equal(t, t69GeminiMappedLastModel, *usage[0].UpstreamModel)
	// A sticky-bound session that switches accounts sets ForceCacheBilling, so
	// recordUsageCore reclassifies the 17 prompt tokens as cache-read (the new
	// account has no prompt cache) instead of billable input tokens. Financial
	// totals stay on the same attempt; only the bucket changes.
	require.Equal(t, 0, usage[0].InputTokens)
	require.Equal(t, 17, usage[0].CacheReadTokens)
	require.Equal(t, 5, usage[0].OutputTokens)

	applied, calls := h.billing.snapshot()
	require.Equal(t, 1, calls)
	require.Len(t, applied, 1)
	require.Equal(t, t69GeminiSecondAccountID, applied[0].AccountID)
	require.Equal(t, service.HashUsageRequestPayload(body), applied[0].RequestPayloadHash,
		"payload hash stays on the original client body across the switch")
}

// TestGatewayMessagesGemini_AC153T69StickyKeyRequiresGeminiPrefix is the
// negative control for the cache key: a binding stored under the unprefixed
// session hash must not be honored.
func TestGatewayMessagesGemini_AC153T69StickyKeyRequiresGeminiPrefix(t *testing.T) {
	body := t69StickyMessagesBody()
	first := t69GeminiAccount(t69GeminiFirstAccountID, 0, map[string]any{t69GeminiClientModel: t69GeminiMappedFirstModel})
	second := t69GeminiAccount(t69GeminiSecondAccountID, 1, map[string]any{t69GeminiClientModel: t69GeminiMappedLastModel})

	cache := newT69StickyCache()
	cache.seed(t69StickyGroupID, t69UnprefixedSessionKey, t69GeminiSecondAccountID)

	h := newT69StickyHarness(t, []*service.Account{first, second}, map[int64][]streamBillingUpstreamStep{
		t69GeminiFirstAccountID:  {{body: t69GeminiSuccessBody}},
		t69GeminiSecondAccountID: {{body: t69GeminiSuccessBody}},
	}, cache)
	t.Cleanup(h.cleanup)

	rec, _ := t69StickyServe(t, h, body)
	t69StickyRequireServed(t, rec)

	require.Len(t, h.upstream.requests, 1)
	require.Equal(t, t69GeminiFirstAccountID, h.upstream.requests[0].accountID,
		"the unprefixed hash must not be treated as a Gemini sticky binding")
	require.Equal(t, t69GeminiFirstAccountID, cache.binding(t69StickyGroupID, t69StickySessionKey))
	require.Equal(t, t69GeminiSecondAccountID, cache.binding(t69StickyGroupID, t69UnprefixedSessionKey),
		"the seeded unprefixed entry is untouched")
}

// TestGatewayMessagesGemini_AC153T69StickyStaleBindingDoesNotBlock proves a
// binding pointing at an account that is no longer schedulable is not honored:
// the request still succeeds on a schedulable account (no 5xx, no dial to the
// stale account) and the binding is rewritten to the account that served it.
// selectAccountWithMixedScheduling gates the sticky hit on
// isAccountSchedulableForSelection, so this is the edge of the adoption rule
// rather than a different route.
func TestGatewayMessagesGemini_AC153T69StickyStaleBindingDoesNotBlock(t *testing.T) {
	body := t69StickyMessagesBody()
	first := t69GeminiAccount(t69GeminiFirstAccountID, 1, map[string]any{t69GeminiClientModel: t69GeminiMappedFirstModel})
	second := t69GeminiAccount(t69GeminiSecondAccountID, 0, map[string]any{t69GeminiClientModel: t69GeminiMappedLastModel})
	// The bound account is the preferred priority but can no longer be scheduled.
	second.Schedulable = false

	cache := newT69StickyCache()
	cache.seed(t69StickyGroupID, t69StickySessionKey, t69GeminiSecondAccountID)

	h := newT69StickyHarness(t, []*service.Account{first, second}, map[int64][]streamBillingUpstreamStep{
		t69GeminiFirstAccountID:  {{body: t69GeminiSuccessBody}},
		t69GeminiSecondAccountID: {{body: t69GeminiSuccessBody}},
	}, cache)
	t.Cleanup(h.cleanup)

	rec, _ := t69StickyServe(t, h, body)
	t69StickyRequireServed(t, rec)

	require.Len(t, h.upstream.requests, 1)
	require.Equal(t, t69GeminiFirstAccountID, h.upstream.requests[0].accountID,
		"an unschedulable bound account must not be dialed")
	require.Equal(t, t69GeminiPath(t69GeminiMappedFirstModel), h.upstream.requests[0].path)
	require.Zero(t, h.upstream.callCount(t69GeminiSecondAccountID),
		"the stale account must not receive the request")

	require.Equal(t, t69GeminiFirstAccountID, cache.binding(t69StickyGroupID, t69StickySessionKey),
		"the scheduler serves the request and replaces the stale binding")
	require.Contains(t, cache.writeKeys(), t69StickyCacheKey{groupID: t69StickyGroupID, hash: t69StickySessionKey})

	usage := h.waitBilling(t, 1)
	require.Len(t, usage, 1)
	require.Equal(t, t69GeminiFirstAccountID, usage[0].AccountID)
	require.Equal(t, t69GeminiMappedFirstModel, *usage[0].UpstreamModel)
	// No account switch happened: the stale binding is not an adopted session,
	// so the prompt tokens stay billable input rather than cache-read.
	require.Equal(t, 17, usage[0].InputTokens)
	require.Equal(t, 0, usage[0].CacheReadTokens)
	require.Equal(t, 5, usage[0].OutputTokens)
}
