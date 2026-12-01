package handler

import (
	"bytes"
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
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V06-T69 / AC153 — user-message serial queue lock on /v1/messages.
//
// These tests drive the real GatewayHandler.Messages → UserMsgQueueHelper →
// UserMessageQueueService path with an Anthropic OAuth account, a recording
// in-memory lock cache that models the Redis scripts' requestID matching, and
// a synthetic upstream whose SSE body can be held open. They cover the three
// lock contracts that the handler wiring is responsible for:
//
//  1. the lock is released when the upstream accepts (not when the stream ends);
//  2. a failover attempt releases its lock before the next attempt acquires one;
//  3. cancelling a client releases exactly once, and a stale release from the
//     cancelled request cannot clear a later request's lock.

const umqSuccessSSE = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"msg_umq","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}` + "\n\n" +
	"event: content_block_start\n" +
	`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
	"event: content_block_delta\n" +
	`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"umq"}}` + "\n\n" +
	"event: content_block_stop\n" +
	`data: {"type":"content_block_stop","index":0}` + "\n\n" +
	"event: message_delta\n" +
	`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}` + "\n\n" +
	"event: message_stop\n" +
	`data: {"type":"message_stop"}` + "\n\n"

const umqMessagesBody = `{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`

const (
	umqOpAcquire      = "acquire"
	umqOpAcquireBusy  = "acquire-busy"
	umqOpRelease      = "release"
	umqOpReleaseStale = "release-stale"
)

// umqRecordingCache models the Redis lock scripts in memory:
// acquire only succeeds when the account slot is empty, and release only
// deletes a slot whose requestID matches. Every call is recorded for ordering
// assertions.
type umqRecordingCache struct {
	mu           sync.Mutex
	held         map[int64]string
	lastMs       map[int64]int64
	events       []umqLockEvent
	releaseCalls map[int64]int
	now          func() time.Time
}

type umqLockEvent struct {
	op        string
	accountID int64
	requestID string
}

func newUMQRecordingCache() *umqRecordingCache {
	return &umqRecordingCache{
		held:         map[int64]string{},
		lastMs:       map[int64]int64{},
		releaseCalls: map[int64]int{},
		now:          time.Now,
	}
}

func (c *umqRecordingCache) AcquireLock(_ context.Context, accountID int64, requestID string, _ int) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok := c.held[accountID]; ok && cur != requestID {
		c.events = append(c.events, umqLockEvent{op: umqOpAcquireBusy, accountID: accountID, requestID: requestID})
		return false, nil
	}
	c.held[accountID] = requestID // same requestID re-acquire keeps ownership (PX refresh)
	c.events = append(c.events, umqLockEvent{op: umqOpAcquire, accountID: accountID, requestID: requestID})
	return true, nil
}

func (c *umqRecordingCache) ReleaseLock(_ context.Context, accountID int64, requestID string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseCalls[accountID]++
	cur, ok := c.held[accountID]
	if !ok || cur != requestID {
		c.events = append(c.events, umqLockEvent{op: umqOpReleaseStale, accountID: accountID, requestID: requestID})
		return false, nil
	}
	delete(c.held, accountID)
	c.lastMs[accountID] = c.now().UnixMilli()
	c.events = append(c.events, umqLockEvent{op: umqOpRelease, accountID: accountID, requestID: requestID})
	return true, nil
}

func (c *umqRecordingCache) GetLastCompletedMs(_ context.Context, accountID int64) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastMs[accountID], nil
}

func (c *umqRecordingCache) GetCurrentTimeMs(context.Context) (int64, error) {
	return c.now().UnixMilli(), nil
}

func (c *umqRecordingCache) ForceReleaseLock(_ context.Context, accountID int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.held, accountID)
	return nil
}

func (c *umqRecordingCache) ScanLockKeys(context.Context, int) ([]int64, error) {
	return nil, nil
}

func (c *umqRecordingCache) snapshotEvents() []umqLockEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]umqLockEvent(nil), c.events...)
}

func (c *umqRecordingCache) releaseCallsFor(accountID int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.releaseCalls[accountID]
}

func (c *umqRecordingCache) heldRequestID(accountID int64) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	requestID, ok := c.held[accountID]
	return requestID, ok
}

func (c *umqRecordingCache) countOp(op string, accountID int64) int {
	count := 0
	for _, event := range c.snapshotEvents() {
		if event.op == op && event.accountID == accountID {
			count++
		}
	}
	return count
}

func (c *umqRecordingCache) firstRequestIDFor(op string, accountID int64) string {
	for _, event := range c.snapshotEvents() {
		if event.op == op && event.accountID == accountID {
			return event.requestID
		}
	}
	return ""
}

// umqUpstreamStep describes one synthetic upstream response. gate non-nil makes
// the body block before its first byte until the channel is closed (or the
// upstream request context is cancelled), which is how the tests observe the
// lock state while a stream is still open.
type umqUpstreamStep struct {
	status int
	body   string
	gate   <-chan struct{}
}

type umqUpstream struct {
	mu       sync.Mutex
	steps    map[int64][]umqUpstreamStep
	calls    map[int64]int
	requests []int64
}

func newUMQUpstream(steps map[int64][]umqUpstreamStep) *umqUpstream {
	return &umqUpstream{steps: steps, calls: map[int64]int{}}
}

func (u *umqUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	return u.respond(req, accountID)
}

func (u *umqUpstream) DoWithTLS(req *http.Request, _ string, accountID int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.respond(req, accountID)
}

func (u *umqUpstream) respond(req *http.Request, accountID int64) (*http.Response, error) {
	u.mu.Lock()
	idx := u.calls[accountID]
	u.calls[accountID] = idx + 1
	u.requests = append(u.requests, accountID)
	steps := u.steps[accountID]
	if len(steps) == 0 {
		u.mu.Unlock()
		return nil, io.ErrUnexpectedEOF
	}
	if idx >= len(steps) {
		idx = len(steps) - 1
	}
	step := steps[idx]
	u.mu.Unlock()

	status := step.status
	if status == 0 {
		status = http.StatusOK
	}
	header := http.Header{"Content-Type": []string{"text/event-stream"}}
	if status != http.StatusOK {
		header.Set("Content-Type", "application/json")
	}
	header.Set("X-Request-Id", "umq-upstream")
	return &http.Response{
		StatusCode: status,
		Header:     header,
		Body: &umqGatedBody{
			ctx:     req.Context(),
			payload: strings.NewReader(step.body),
			gate:    step.gate,
		},
	}, nil
}

func (u *umqUpstream) callCount(accountID int64) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[accountID]
}

type umqGatedBody struct {
	ctx     context.Context
	payload *strings.Reader
	gate    <-chan struct{}
	waited  bool
}

func (b *umqGatedBody) Read(p []byte) (int, error) {
	if !b.waited && b.gate != nil {
		b.waited = true
		select {
		case <-b.gate:
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	}
	select {
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	default:
	}
	return b.payload.Read(p)
}

func (b *umqGatedBody) Close() error { return nil }

type umqHarness struct {
	handler  *GatewayHandler
	queue    *service.UserMessageQueueService
	cache    *umqRecordingCache
	upstream *umqUpstream
	group    *service.Group
	apiKey   *service.APIKey
	accounts []*service.Account
	cleanup  func()
}

// umqOAuthAccount builds a synthetic Anthropic OAuth account: no real token,
// no custom base URL, so the forward path never refreshes or dials anything.
func umqOAuthAccount(id int64, priority int) *service.Account {
	account := newStreamBillingAccount(id, 0, priority)
	account.Name = "anthropic-oauth-umq"
	account.Type = service.AccountTypeOAuth
	account.Credentials = map[string]any{
		"access_token":  "sk-ant-oat-umq-fixture-only",
		"refresh_token": "sk-ant-ort-umq-fixture-only",
	}
	return account
}

func newUMQHarness(t *testing.T, accounts []*service.Account, steps map[int64][]umqUpstreamStep, opts ...func(*config.Config)) *umqHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	groupID := int64(7001)
	for _, account := range accounts {
		account.AccountGroups = []service.AccountGroup{{AccountID: account.ID, GroupID: groupID}}
	}
	group := &service.Group{
		ID:             groupID,
		Hydrated:       true,
		Platform:       service.PlatformAnthropic,
		Status:         service.StatusActive,
		RateMultiplier: 1,
	}

	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxLineSize = 1 << 20
	cfg.Gateway.FailoverSameAccountRetries = 0
	cfg.Gateway.UserMessageQueue = config.UserMessageQueueConfig{
		Mode:          config.UMQModeSerialize,
		LockTTLMs:     5000,
		WaitTimeoutMs: 2000,
		MinDelayMs:    1,
		MaxDelayMs:    1,
	}
	for _, opt := range opts {
		opt(cfg)
	}

	upstream := newUMQUpstream(steps)
	billingRepo := newStreamBillingRepo()
	usageRepo := &streamBillingUsageLogRepo{}
	schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: accounts}, nil, nil, nil, nil)
	eligibilityCfg := &config.Config{RunMode: config.RunModeSimple}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, eligibilityCfg, nil)
	gwSvc := service.NewGatewayService(
		nil, &streamBillingGroupRepo{group: group}, usageRepo, billingRepo,
		nil, nil, nil, nil, cfg, schedulerSnapshot, nil,
		service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
		nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)

	cache := newUMQRecordingCache()
	queue := service.NewUserMessageQueueService(cache, nil, &cfg.Gateway.UserMessageQueue)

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
		userMsgQueueHelper:       NewUserMsgQueueHelper(queue, SSEPingFormatClaude, 0),
	}

	apiKey := &service.APIKey{
		ID:      8001,
		UserID:  9001,
		GroupID: &groupID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 9001, Concurrency: 10, Balance: 10, Status: service.StatusActive},
		Group:   group,
	}
	return &umqHarness{
		handler:  h,
		queue:    queue,
		cache:    cache,
		upstream: upstream,
		group:    group,
		apiKey:   apiKey,
		accounts: accounts,
		cleanup:  billingCacheSvc.Stop,
	}
}

func (h *umqHarness) serveInto(rec *httptest.ResponseRecorder, ctx context.Context) {
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", bytes.NewReader([]byte(umqMessagesBody)))
	req.Header.Set("Content-Type", "application/json")
	reqCtx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	reqCtx = context.WithValue(reqCtx, ctxkey.RequestID, "umq-client-req")
	c.Request = req.WithContext(reqCtx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.Messages(c)
}

func (h *umqHarness) serve(ctx context.Context) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.serveInto(rec, ctx)
	return rec
}

func (h *umqHarness) serveAsync(ctx context.Context) (*httptest.ResponseRecorder, <-chan struct{}) {
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.serveInto(rec, ctx)
	}()
	return rec, done
}

func umqWaitFor(t *testing.T, timeout time.Duration, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	require.FailNow(t, message)
}

// TestGatewayMessages_AC153T69UMQ_ReleasesLockOnUpstreamAccepted pins the early
// release: the serial lock must be free while the upstream SSE body is still
// open, because OnUpstreamAccepted runs right after the response headers.
func TestGatewayMessages_AC153T69UMQ_ReleasesLockOnUpstreamAccepted(t *testing.T) {
	account := umqOAuthAccount(81501, 1)
	gate := make(chan struct{})
	var gateOnce sync.Once
	openGate := func() { gateOnce.Do(func() { close(gate) }) }
	t.Cleanup(openGate)

	h := newUMQHarness(t, []*service.Account{account}, map[int64][]umqUpstreamStep{
		account.ID: {{status: http.StatusOK, body: umqSuccessSSE, gate: gate}},
	})
	t.Cleanup(h.cleanup)

	rec, done := h.serveAsync(context.Background())

	umqWaitFor(t, 2*time.Second, func() bool {
		return h.cache.countOp(umqOpAcquire, account.ID) == 1
	}, "the Messages handler must acquire the account serial lock")
	umqWaitFor(t, 2*time.Second, func() bool {
		return h.upstream.callCount(account.ID) == 1
	}, "the request must reach the synthetic upstream")

	umqWaitFor(t, 2*time.Second, func() bool {
		return h.cache.countOp(umqOpRelease, account.ID) == 1
	}, "the serial lock must be released once the upstream accepts, before the stream is drained")

	_, held := h.cache.heldRequestID(account.ID)
	require.False(t, held, "the lock must not be held while the upstream stream is still open")
	select {
	case <-done:
		t.Fatal("request finished before the gated upstream body was opened; early release was not observed")
	default:
	}

	openGate()
	<-done
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, 1, h.cache.releaseCallsFor(account.ID), "release must reach the cache exactly once")
	_, held = h.cache.heldRequestID(account.ID)
	require.False(t, held)
}

// TestGatewayMessages_AC153T69UMQ_ReleasesOldLockBeforeAccountSwitch pins the
// failover ordering: when an attempt fails over, its lock is released before
// the next attempt acquires the next account's lock, so the two accounts are
// never held at once and each is released exactly once.
func TestGatewayMessages_AC153T69UMQ_ReleasesOldLockBeforeAccountSwitch(t *testing.T) {
	failed := umqOAuthAccount(81511, 1)
	served := umqOAuthAccount(81512, 2)
	h := newUMQHarness(t, []*service.Account{failed, served}, map[int64][]umqUpstreamStep{
		failed.ID: {{status: http.StatusServiceUnavailable, body: `{"type":"error","error":{"type":"api_error","message":"umq fixture failover"}}`}},
		served.ID: {{status: http.StatusOK, body: umqSuccessSSE}},
	})
	t.Cleanup(h.cleanup)

	rec := h.serve(context.Background())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, 1, h.upstream.callCount(failed.ID), "a 503 must fail over without retrying the same OAuth account")
	require.Equal(t, 1, h.upstream.callCount(served.ID))

	events := h.cache.snapshotEvents()
	var acquireFailed, releaseFailed, acquireServed, releaseServed = -1, -1, -1, -1
	for i, event := range events {
		switch {
		case event.op == umqOpAcquire && event.accountID == failed.ID:
			acquireFailed = i
		case event.op == umqOpRelease && event.accountID == failed.ID:
			releaseFailed = i
		case event.op == umqOpAcquire && event.accountID == served.ID:
			acquireServed = i
		case event.op == umqOpRelease && event.accountID == served.ID:
			releaseServed = i
		}
	}
	require.NotEqual(t, -1, acquireFailed, "first attempt must take its account lock: %+v", events)
	require.NotEqual(t, -1, releaseFailed, "first attempt must release its account lock: %+v", events)
	require.NotEqual(t, -1, acquireServed, "second attempt must take its account lock: %+v", events)
	require.NotEqual(t, -1, releaseServed, "second attempt must release its account lock: %+v", events)
	require.Less(t, releaseFailed, acquireServed, "the failed attempt's lock must be released before the next acquire: %+v", events)
	require.Less(t, acquireServed, releaseServed)

	require.Equal(t, 0, h.cache.countOp(umqOpAcquireBusy, failed.ID))
	require.Equal(t, 0, h.cache.countOp(umqOpAcquireBusy, served.ID))
	require.Equal(t, 1, h.cache.releaseCallsFor(failed.ID), "the failed attempt releases exactly once")
	require.Equal(t, 1, h.cache.releaseCallsFor(served.ID), "the served attempt releases exactly once")
	_, heldFailed := h.cache.heldRequestID(failed.ID)
	_, heldServed := h.cache.heldRequestID(served.ID)
	require.False(t, heldFailed)
	require.False(t, heldServed)
	require.NotEqual(t, h.cache.firstRequestIDFor(umqOpAcquire, failed.ID), h.cache.firstRequestIDFor(umqOpAcquire, served.ID),
		"each attempt must use its own requestID")
}

// TestGatewayMessages_AC153T69UMQ_SecondRequestWaitsForSerialLock pins the
// serialization itself: a second request for the same account must be refused
// the lock, wait (never reach the upstream), and only proceed after the first
// request released it. Without this the queue's whole purpose is unverified.
func TestGatewayMessages_AC153T69UMQ_SecondRequestWaitsForSerialLock(t *testing.T) {
	account := umqOAuthAccount(81531, 1)

	// The only window in which the handler owns the lock is acquire → upstream
	// accept. The pre-upstream RPM delay sits inside that window, but it only
	// applies once the account has a recorded completion time — so warm the
	// queue up with one ordinary request (warmup) before observing.
	h := newUMQHarness(t, []*service.Account{account}, map[int64][]umqUpstreamStep{
		account.ID: {
			{status: http.StatusOK, body: umqSuccessSSE},
			{status: http.StatusOK, body: umqSuccessSSE},
			{status: http.StatusOK, body: umqSuccessSSE},
		},
	}, func(cfg *config.Config) {
		cfg.Gateway.UserMessageQueue.MinDelayMs = 400
		cfg.Gateway.UserMessageQueue.MaxDelayMs = 400
	})
	t.Cleanup(h.cleanup)

	warmup := h.serve(context.Background())
	require.Equal(t, http.StatusOK, warmup.Code, warmup.Body.String())
	require.Equal(t, 1, h.upstream.callCount(account.ID))

	rec1, done1 := h.serveAsync(context.Background())
	umqWaitFor(t, 2*time.Second, func() bool {
		return h.cache.countOp(umqOpAcquire, account.ID) == 2
	}, "the first observed request must acquire its lock")
	requestID1, held := h.cache.heldRequestID(account.ID)
	require.True(t, held, "the first observed request must still own the lock during the pre-upstream delay")
	require.Equal(t, 1, h.upstream.callCount(account.ID), "the lock owner has not reached the upstream yet")

	rec2, done2 := h.serveAsync(context.Background())
	umqWaitFor(t, 3*time.Second, func() bool {
		return h.cache.countOp(umqOpAcquireBusy, account.ID) >= 1
	}, "the second request must be refused the held lock and start waiting")

	require.Equal(t, 1, h.upstream.callCount(account.ID),
		"neither request may reach the upstream while the first owns the lock")
	select {
	case <-done2:
		t.Fatal("the second request returned without ever acquiring the lock")
	default:
	}
	stillHeld, held := h.cache.heldRequestID(account.ID)
	require.True(t, held, "the first request must keep the lock until it is released")
	require.Equal(t, requestID1, stillHeld)

	select {
	case <-done1:
	case <-time.After(3 * time.Second):
		t.Fatal("the first Messages request did not return")
	}
	require.Equal(t, http.StatusOK, rec1.Code, rec1.Body.String())

	umqWaitFor(t, 3*time.Second, func() bool {
		return h.cache.countOp(umqOpAcquire, account.ID) == 3
	}, "the waiter must acquire the lock once the first request released it")
	requestID2, held := h.cache.heldRequestID(account.ID)
	require.True(t, held, "the waiter must own the lock for its own pre-upstream delay")
	require.NotEqual(t, requestID1, requestID2, "the waiter must use its own requestID")
	require.Equal(t, 2, h.upstream.callCount(account.ID), "the waiter has not reached the upstream yet")
	select {
	case <-done2:
		t.Fatal("the second request returned before reaching the upstream")
	default:
	}

	select {
	case <-done2:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting Messages request was never unblocked")
	}
	require.Equal(t, http.StatusOK, rec2.Code, rec2.Body.String())
	require.Equal(t, 3, h.upstream.callCount(account.ID))
	require.Equal(t, 3, h.cache.countOp(umqOpRelease, account.ID))
	require.Equal(t, 3, h.cache.releaseCallsFor(account.ID), "each live request releases exactly once")
	_, held = h.cache.heldRequestID(account.ID)
	require.False(t, held)

	events := h.cache.snapshotEvents()
	release1, acquire2 := -1, -1
	for i, event := range events {
		if event.accountID != account.ID {
			continue
		}
		if event.op == umqOpRelease && event.requestID == requestID1 {
			release1 = i
		}
		if event.op == umqOpAcquire && event.requestID == requestID2 {
			acquire2 = i
		}
	}
	require.NotEqual(t, -1, release1, "the lock owner must release its own requestID: %+v", events)
	require.NotEqual(t, -1, acquire2, "the waiter must acquire with its own requestID: %+v", events)
	require.Less(t, release1, acquire2, "the waiter's acquire must follow the owner's release: %+v", events)
}

// TestGatewayMessages_AC153T69UMQ_CancelReleasesOnceAndCannotClearNextRequest
// pins the cancellation contract: cancelling the client releases the lock
// exactly once, and the released requestID stays stale — replaying it against a
// later request's lock is a no-op, because release matches by requestID.
func TestGatewayMessages_AC153T69UMQ_CancelReleasesOnceAndCannotClearNextRequest(t *testing.T) {
	account := umqOAuthAccount(81521, 1)
	gate1 := make(chan struct{})
	gate2 := make(chan struct{})
	var gate2Once sync.Once
	openGate2 := func() { gate2Once.Do(func() { close(gate2) }) }
	t.Cleanup(openGate2)

	// The RPM-aware delay runs *after* the lock is acquired and *before* the
	// request reaches the upstream, which is the only window in which the
	// handler holds a lock after acquisition. Widen it so the stale-release
	// probe can run while the second request owns the account lock.
	h := newUMQHarness(t, []*service.Account{account}, map[int64][]umqUpstreamStep{
		account.ID: {
			{status: http.StatusOK, body: umqSuccessSSE, gate: gate1},
			{status: http.StatusOK, body: umqSuccessSSE, gate: gate2},
		},
	}, func(cfg *config.Config) {
		cfg.Gateway.UserMessageQueue.MinDelayMs = 400
		cfg.Gateway.UserMessageQueue.MaxDelayMs = 400
	})
	t.Cleanup(h.cleanup)

	ctx1, cancel1 := context.WithCancel(context.Background())
	_, done1 := h.serveAsync(ctx1)
	umqWaitFor(t, 2*time.Second, func() bool {
		return h.cache.countOp(umqOpAcquire, account.ID) == 1 && h.upstream.callCount(account.ID) == 1
	}, "the first request must acquire its lock and reach the upstream")
	requestID1 := h.cache.firstRequestIDFor(umqOpAcquire, account.ID)
	require.NotEmpty(t, requestID1)

	cancel1()
	select {
	case <-done1:
	case <-time.After(3 * time.Second):
		t.Fatal("the cancelled Messages request did not return")
	}

	require.Equal(t, 1, h.cache.countOp(umqOpRelease, account.ID), "cancellation must release the lock exactly once")
	require.Equal(t, 1, h.cache.releaseCallsFor(account.ID), "no duplicate release may reach the cache after return")
	_, held := h.cache.heldRequestID(account.ID)
	require.False(t, held, "the cancelled request must leave no lock behind")

	rec2, done2 := h.serveAsync(context.Background())
	umqWaitFor(t, 2*time.Second, func() bool {
		return h.cache.countOp(umqOpAcquire, account.ID) == 2
	}, "the next request must acquire a fresh lock")
	requestID2, held := h.cache.heldRequestID(account.ID)
	require.True(t, held, "the next request must hold its own lock before the upstream accepts")
	require.Equal(t, 1, h.upstream.callCount(account.ID), "the lock must still be held during the pre-upstream delay")
	require.NotEqual(t, requestID1, requestID2, "each request must use its own lock requestID")

	// A late duplicate release carrying the cancelled request's ID must not
	// clear the live request's lock (Redis release script matches requestID).
	require.NoError(t, h.queue.Release(context.Background(), account.ID, requestID1))
	stillHeld, held := h.cache.heldRequestID(account.ID)
	require.True(t, held, "a stale requestID must not release the next request's lock")
	require.Equal(t, requestID2, stillHeld)
	require.Equal(t, 1, h.cache.countOp(umqOpReleaseStale, account.ID), "the stale release must be recorded as a miss")

	openGate2()
	select {
	case <-done2:
	case <-time.After(3 * time.Second):
		t.Fatal("the second Messages request did not return")
	}
	require.Equal(t, http.StatusOK, rec2.Code, rec2.Body.String())
	require.Equal(t, 2, h.cache.countOp(umqOpRelease, account.ID), "both live requests must release their own locks")
	require.Equal(t, 3, h.cache.releaseCallsFor(account.ID), "two live releases plus one stale no-op")
	_, held = h.cache.heldRequestID(account.ID)
	require.False(t, held)
}
