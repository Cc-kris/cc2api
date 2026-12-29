package handler

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type v12RetrySlotCache struct {
	concurrencyCacheMock
	onReleaseUser    func(context.Context, int64, string) error
	onReleaseAccount func(context.Context, int64, string) error
}

func (c *v12RetrySlotCache) ReleaseUserSlot(ctx context.Context, userID int64, key string) error {
	if c.onReleaseUser != nil {
		return c.onReleaseUser(ctx, userID, key)
	}
	return c.concurrencyCacheMock.ReleaseUserSlot(ctx, userID, key)
}

func (c *v12RetrySlotCache) ReleaseAccountSlot(ctx context.Context, accountID int64, key string) error {
	if c.onReleaseAccount != nil {
		return c.onReleaseAccount(ctx, accountID, key)
	}
	return c.concurrencyCacheMock.ReleaseAccountSlot(ctx, accountID, key)
}

func TestOpenAIResponsesWebSocket_PassthroughSilentRetryRetainsUserSlotAndKeepsSocketOpen(t *testing.T) {
	runCase := func(t *testing.T, firstAccountBehavior func(conn *coderws.Conn)) {
		var (
			slotMu         sync.Mutex
			userActive     int
			userAcquires   int
			userReleases   int
			userHeldAtAcc2 bool
			accAcquires    []int64
			accReleases    []int64
		)
		cache := &v12RetrySlotCache{
			concurrencyCacheMock: concurrencyCacheMock{
				acquireUserSlotFn: func(_ context.Context, _ int64, _ int, _ string) (bool, error) {
					slotMu.Lock()
					userActive++
					userAcquires++
					slotMu.Unlock()
					return true, nil
				},
				acquireAccountSlotFn: func(_ context.Context, accountID int64, _ int, _ string) (bool, error) {
					slotMu.Lock()
					accAcquires = append(accAcquires, accountID)
					if accountID == 97012 {
						userHeldAtAcc2 = userActive == 1
					}
					slotMu.Unlock()
					return true, nil
				},
			},
			onReleaseUser: func(_ context.Context, _ int64, _ string) error {
				slotMu.Lock()
				userActive--
				userReleases++
				slotMu.Unlock()
				return nil
			},
			onReleaseAccount: func(_ context.Context, accountID int64, _ string) error {
				slotMu.Lock()
				accReleases = append(accReleases, accountID)
				slotMu.Unlock()
				return nil
			},
		}

		acc1 := newOpenAIWSSilentRetryAccount(97011, "retry-first", wsRetryFirstUpstreamURL, 0)
		acc2 := newOpenAIWSSilentRetryAccount(97012, "retry-second", wsRetrySecondUpstreamURL, 1)

		var firstHits, secondHits atomic.Int32
		firstUpstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			firstHits.Add(1)
			conn, err := coderws.Accept(w, r, nil)
			if !assert.NoError(t, err) {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			_, _, err = conn.Read(readCtx)
			if !assert.NoError(t, err) {
				return
			}
			firstAccountBehavior(conn)
		}))

		secondUpstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			secondHits.Add(1)
			conn, err := coderws.Accept(w, r, nil)
			if !assert.NoError(t, err) {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			_, _, err = conn.Read(readCtx)
			if !assert.NoError(t, err) {
				return
			}
			_ = conn.Write(readCtx, coderws.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_retry_acc2"}}`))
			_ = conn.Write(readCtx, coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_retry_acc2","usage":{"input_tokens":5,"output_tokens":3}}}`))
			_, _, _ = conn.Read(readCtx)
		}))

		upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, firstUpstream, secondUpstream)
		usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
		router := newOpenAIWSSilentRetryRouterWithConcurrency(t, []service.Account{acc1, acc2}, usageRepo, true, upstreamClient, cache)
		handlerDone := make(chan struct{})
		server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			router.ServeHTTP(w, r)
		}))

		clientConn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = clientConn.CloseNow() }()
		writeOpenAIWSTestPayload(t, clientConn, `{"type":"response.create","model":"gpt-5.4","input":"hello retry","stream":true}`)

		_, created, err := readOpenAIWSTestMessage(t, clientConn)
		require.NoError(t, err, "client socket must remain open and receive retry account's response.created")
		require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())
		require.Equal(t, "resp_retry_acc2", gjson.GetBytes(created, "response.id").String())

		_, completed, err := readOpenAIWSTestMessage(t, clientConn)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(completed, "type").String())

		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not complete after silent retry")
		}

		require.Equal(t, int32(1), firstHits.Load())
		require.Equal(t, int32(1), secondHits.Load())

		slotMu.Lock()
		defer slotMu.Unlock()
		require.True(t, userHeldAtAcc2, "user concurrency slot must remain held when silently retrying on account 2")
		require.Equal(t, 1, userAcquires, "first-turn logical user slot should be acquired once and retained across retry")
		require.Equal(t, 1, userReleases, "user slot must be released exactly once (no leak, no double-release)")
		require.Equal(t, 0, userActive)
		require.Equal(t, []int64{97011, 97012}, accAcquires)
		require.Equal(t, []int64{97011, 97012}, accReleases)
	}

	t.Run("uncommitted read_upstream abrupt close fails over cleanly", func(t *testing.T) {
		runCase(t, func(conn *coderws.Conn) {
			// Abrupt close before sending any downstream frame -> non-graceful read_upstream.
			_ = conn.Close(coderws.StatusInternalError, "upstream crash")
			_ = conn.CloseNow()
		})
	})

	t.Run("first-turn pre-output rate limit error fails over cleanly", func(t *testing.T) {
		runCase(t, func(conn *coderws.Conn) {
			resetAt := time.Now().Add(30 * time.Minute).Unix()
			wCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = conn.Write(wCtx, coderws.MessageText, []byte(fmt.Sprintf(
				`{"type":"error","error":{"code":"rate_limit_exceeded","type":"usage_limit_reached","message":"rate limited","resets_at":%d}}`,
				resetAt,
			)))
		})
	})
}

type mutableProfitSchedulerCache struct {
	service.SchedulerCache
	mu       sync.RWMutex
	accounts []*service.Account
}

func (c *mutableProfitSchedulerCache) GetSnapshot(_ context.Context, _ service.SchedulerBucket) ([]*service.Account, bool, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]*service.Account, 0, len(c.accounts))
	for _, a := range c.accounts {
		if a == nil {
			continue
		}
		cp := *a
		cp.UpstreamCostMultiplier = service.CloneDecimalSnapshot(a.UpstreamCostMultiplier)
		out = append(out, &cp)
	}
	return out, true, nil
}

func (c *mutableProfitSchedulerCache) GetAccount(_ context.Context, id int64) (*service.Account, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, a := range c.accounts {
		if a != nil && a.ID == id {
			cp := *a
			cp.UpstreamCostMultiplier = service.CloneDecimalSnapshot(a.UpstreamCostMultiplier)
			return &cp, nil
		}
	}
	return nil, nil
}

func (c *mutableProfitSchedulerCache) SetMultiplier(id int64, m decimal.Decimal, updatedAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, a := range c.accounts {
		if a != nil && a.ID == id {
			val := m
			a.UpstreamCostMultiplier = &val
			a.UpdatedAt = updatedAt
		}
	}
}

func TestOpenAIResponsesWebSocket_BeforeTurnRefreshedMultiplierPropagatesToRecordUsage(t *testing.T) {
	runCase := func(t *testing.T, asyncWorkerPool bool) {
		gin.SetMode(gin.TestMode)

		initialMult := decimal.RequireFromString("0.40")
		refreshedMult := decimal.RequireFromString("0.65")
		t0 := time.Now().Add(-time.Minute)

		account := newOpenAIWSSilentRetryAccount(98011, "profit-refresh", wsRetryFirstUpstreamURL, 0)
		account.UpstreamCostMultiplier = &initialMult
		account.UpdatedAt = t0
		groupID := int64(4801)
		account.GroupIDs = []int64{groupID}

		accountCopy := account
		schedCache := &mutableProfitSchedulerCache{accounts: []*service.Account{&accountCopy}}
		group := &service.Group{
			ID:                   groupID,
			Platform:             service.PlatformOpenAI,
			Status:               service.StatusActive,
			Hydrated:             true,
			RateMultiplier:       1.0,
			ProfitControlEnabled: true,
			ProfitMinMargin:      0.20, // admits up to U <= 0.80
		}
		schedulerSnapshot := service.NewSchedulerSnapshotService(schedCache, nil, nil, &streamBillingGroupRepo{group: group}, nil)

		turnCount := atomic.Int32{}
		upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if !assert.NoError(t, err) {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			for {
				readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
				_, _, err := conn.Read(readCtx)
				cancel()
				if err != nil {
					return
				}
				n := turnCount.Add(1)
				wCtx, cancelW := context.WithTimeout(r.Context(), 2*time.Second)
				respID := fmt.Sprintf("resp_profit_%d", n)
				_ = conn.Write(wCtx, coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":%q}}`, respID)))
				_ = conn.Write(wCtx, coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"usage":{"input_tokens":10,"output_tokens":5}}}`, respID)))
				cancelW()
			}
		}))

		upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
		usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}

		cfg := &config.Config{}
		cfg.RunMode = config.RunModeSimple
		cfg.Default.RateMultiplier = 1
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
		cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		cache := &concurrencyCacheMock{
			acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		}
		concurrency := service.NewConcurrencyService(cache)
		billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billingCacheSvc.Stop)

		gatewaySvc := service.NewOpenAIGatewayServiceWithWSHTTPClient(
			&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}},
			usageRepo,
			nil, nil, nil, nil, nil,
			cfg,
			schedulerSnapshot,
			concurrency,
			service.NewBillingService(cfg, nil),
			nil,
			billingCacheSvc,
			nil,
			&service.DeferredService{},
			nil, nil, nil, nil, nil, nil, nil,
			upstreamClient,
		)

		var workerPool *service.UsageRecordWorkerPool
		if asyncWorkerPool {
			workerPool = service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
				WorkerCount: 2,
				QueueSize:   16,
				TaskTimeout: 5 * time.Second,
			})
			t.Cleanup(workerPool.Stop)
		}

		h := &OpenAIGatewayHandler{
			gatewayService:        gatewaySvc,
			billingCacheService:   billingCacheSvc,
			apiKeyService:         &service.APIKeyService{},
			concurrencyHelper:     NewConcurrencyHelper(concurrency, SSEPingFormatNone, time.Second),
			usageRecordWorkerPool: workerPool,
		}
		apiKey := &service.APIKey{
			ID:      2901,
			GroupID: &groupID,
			Group:   group,
			User:    &service.User{ID: 2902, Status: service.StatusActive},
		}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 2})
			c.Next()
		})
		router.GET("/openai/v1/responses", h.ResponsesWebSocket)

		handlerDone := make(chan struct{})
		server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			router.ServeHTTP(w, r)
		}))

		clientConn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = clientConn.CloseNow() }()

		// Turn 1 uses initial account multiplier (0.40).
		writeOpenAIWSTestPayload(t, clientConn, `{"type":"response.create","model":"gpt-5.4","input":"turn 1","stream":true}`)
		_, _, err := readOpenAIWSTestMessage(t, clientConn)
		require.NoError(t, err)
		_, _, err = readOpenAIWSTestMessage(t, clientConn)
		require.NoError(t, err)

		var log1 *service.UsageLog
		select {
		case log1 = <-usageRepo.created:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for turn 1 usage log")
		}
		require.NotNil(t, log1.UpstreamCostMultiplier)
		require.True(t, log1.UpstreamCostMultiplier.Equal(initialMult), "turn 1 should use 0.40, got %s", log1.UpstreamCostMultiplier)

		// Refresh cached account multiplier to 0.65 before Turn 2 (still within profit threshold <= 0.80).
		schedCache.SetMultiplier(account.ID, refreshedMult, time.Now())

		// Turn 2 runs BeforeTurn -> ProfitControlVetoLatest returns refreshed account (0.65).
		writeOpenAIWSTestPayload(t, clientConn, `{"type":"response.create","model":"gpt-5.4","input":"turn 2","stream":true}`)
		_, _, err = readOpenAIWSTestMessage(t, clientConn)
		require.NoError(t, err)
		_, _, err = readOpenAIWSTestMessage(t, clientConn)
		require.NoError(t, err)

		var log2 *service.UsageLog
		select {
		case log2 = <-usageRepo.created:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for turn 2 usage log")
		}
		require.NotNil(t, log2.UpstreamCostMultiplier)
		require.True(t, log2.UpstreamCostMultiplier.Equal(refreshedMult), "turn 2 billing must use profit-admitted refreshed multiplier 0.65, got %s", log2.UpstreamCostMultiplier)

		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not complete")
		}
	}

	t.Run("sync usage recording", func(t *testing.T) { runCase(t, false) })
	t.Run("async worker pool usage recording", func(t *testing.T) { runCase(t, true) })
}
