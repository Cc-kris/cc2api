//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
	"github.com/stretchr/testify/require"
)

type grokRealtimeConcurrencyCacheStub struct {
	concurrencyCacheMock
	mu              sync.Mutex
	busyAccounts    map[int64]bool
	acquiredCounts  map[int64]int
	releasedCounts  map[int64]int
	waitQueueReject map[int64]bool
}

func (c *grokRealtimeConcurrencyCacheStub) AcquireAccountSlot(ctx context.Context, accountID int64, maxConcurrency int, requestID string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.busyAccounts[accountID] {
		return false, nil
	}
	if c.acquiredCounts == nil {
		c.acquiredCounts = map[int64]int{}
	}
	c.acquiredCounts[accountID]++
	return true, nil
}

func (c *grokRealtimeConcurrencyCacheStub) ReleaseAccountSlot(ctx context.Context, accountID int64, requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.releasedCounts == nil {
		c.releasedCounts = map[int64]int{}
	}
	c.releasedCounts[accountID]++
	return nil
}

func (c *grokRealtimeConcurrencyCacheStub) IncrementAccountWaitCount(ctx context.Context, accountID int64, maxWait int) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waitQueueReject[accountID] {
		return false, nil
	}
	return true, nil
}

type grokRealtimeAccountRepoStub struct {
	openAIWSSilentRetryAccountRepoStub
	mu               sync.Mutex
	rateLimitedIDs   map[int64]time.Time
	tempUnschedIDs   map[int64]string
	errorMarkedIDs   map[int64]string
}

func (r *grokRealtimeAccountRepoStub) SetRateLimited(ctx context.Context, id int64, resetAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rateLimitedIDs == nil {
		r.rateLimitedIDs = map[int64]time.Time{}
	}
	r.rateLimitedIDs[id] = resetAt
	return nil
}

func (r *grokRealtimeAccountRepoStub) SetTempUnschedulable(ctx context.Context, id int64, until time.Time, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tempUnschedIDs == nil {
		r.tempUnschedIDs = map[int64]string{}
	}
	r.tempUnschedIDs[id] = reason
	return nil
}

func (r *grokRealtimeAccountRepoStub) SetError(ctx context.Context, id int64, errorMsg string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.errorMarkedIDs == nil {
		r.errorMarkedIDs = map[int64]string{}
	}
	r.errorMarkedIDs[id] = errorMsg
	return nil
}

func (r *grokRealtimeAccountRepoStub) UpdateExtra(ctx context.Context, id int64, updates map[string]any) error {
	return nil
}

func (r *grokRealtimeAccountRepoStub) SetOverload(ctx context.Context, id int64, until time.Time) error {
	return nil
}

func TestGrokRealtime_NonUpgradeAndNonGrok(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &OpenAIGatewayHandler{}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
	h.GrokRealtime(c)
	require.Equal(t, http.StatusUpgradeRequired, rec.Code)

	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
	c.Request.Header.Set("Connection", "Upgrade")
	c.Request.Header.Set("Upgrade", "websocket")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		Group: &service.Group{Platform: service.PlatformOpenAI},
		User:  &service.User{ID: 1},
	})
	h.GrokRealtime(c)
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestGrokRealtime_NoCandidate503AndAllFailed502Max4Attempts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)

	t.Run("no available candidate returns 503", func(t *testing.T) {
		accounts := &grokRealtimeAccountRepoStub{}
		gateway := service.NewOpenAIGatewayService(
			accounts, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
			service.NewBillingService(cfg, nil), nil, billing, nil,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
		groupID := int64(9700)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
		c.Request.Header.Set("Connection", "Upgrade")
		c.Request.Header.Set("Upgrade", "websocket")
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 1, GroupID: &groupID,
			Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive},
			User:  &service.User{ID: 2, Status: service.StatusActive},
		})
		h.GrokRealtime(c)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	})

	t.Run("all attempted candidates fail returns 502 and caps at 4 attempts", func(t *testing.T) {
		var dialAttempts atomic.Int32
		rejectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dialAttempts.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer rejectSrv.Close()

		groupID := int64(9701)
		accs := make([]service.Account, 6)
		for i := range accs {
			accs[i] = service.Account{
				ID: int64(9710 + i), Name: "grok-fail", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: i + 1,
				GroupIDs:    []int64{groupID},
				Credentials: map[string]any{"api_key": "k", "base_url": rejectSrv.URL + "/v1"},
			}
		}
		accounts := &grokRealtimeAccountRepoStub{openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{accounts: accs}}
		rateLimiter := service.NewRateLimitService(accounts, nil, cfg, nil, nil)
		concCache := &grokRealtimeConcurrencyCacheStub{}
		concSvc := service.NewConcurrencyService(concCache)
		gateway := service.NewOpenAIGatewayService(
			accounts, nil, nil, nil, nil, nil, nil, cfg, nil, concSvc,
			service.NewBillingService(cfg, nil), rateLimiter, billing, nil,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, concSvc, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
		c.Request.Header.Set("Connection", "Upgrade")
		c.Request.Header.Set("Upgrade", "websocket")
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 1, GroupID: &groupID,
			Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive},
			User:  &service.User{ID: 2, Status: service.StatusActive},
		})
		h.GrokRealtime(c)
		require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
		require.Equal(t, int32(4), dialAttempts.Load(), "must attempt at most 4 candidates")
		// Every acquired slot must be released.
		concCache.mu.Lock()
		for accID, acq := range concCache.acquiredCounts {
			require.Equal(t, acq, concCache.releasedCounts[accID], "slot leaked for account %d", accID)
		}
		concCache.mu.Unlock()
	})
}

func TestGrokRealtime_PreAcceptFailoverReuseCooldownAndAudioObservedBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)

	var (
		preUpgrade429Hits atomic.Int32
		goodUpstreamHits  atomic.Int32
		capturedQuery     url.Values
		queryMu           sync.Mutex
		sendAudio         atomic.Bool
	)
	sendAudio.Store(true)

	// Candidate 3 upstream returns 429 before WS upgrade (triggers Grok cooldown).
	upstream429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		preUpgrade429Hits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limited"}`))
	}))
	defer upstream429.Close()

	// Candidate 4 upstream succeeds WS upgrade and sends either audio delta or transcript only.
	upstreamOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodUpstreamHits.Add(1)
		queryMu.Lock()
		capturedQuery = r.URL.Query()
		queryMu.Unlock()
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ctx := r.Context()
		if sendAudio.Load() {
			_ = conn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.audio.delta","delta":"AQID"}`))
		} else {
			_ = conn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.audio_transcript.delta","delta":"only transcript"}`))
		}
		// Keep open until client closes cleanly.
		_, _, _ = conn.Read(ctx)
	}))
	defer upstreamOK.Close()

	groupID := int64(9800)
	mult := decimal.RequireFromString("0.8000")
	rtPrice := 0.60
	accs := []service.Account{
		// Priority 1: slot busy + wait queue full -> excluded without committing response
		{
			ID: 9801, Name: "cand-slot-busy", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, GroupIDs: []int64{groupID},
			Credentials: map[string]any{"api_key": "k1", "base_url": upstreamOK.URL + "/v1"},
		},
		// Priority 2: missing credential -> slot released, excluded
		{
			ID: 9802, Name: "cand-bad-cred", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 2, GroupIDs: []int64{groupID},
			Credentials: map[string]any{"base_url": upstreamOK.URL + "/v1"},
		},
		// Priority 3: pre-upgrade HTTP 429 -> cooldown applied with status 429, slot released, excluded
		{
			ID: 9803, Name: "cand-preupgrade-429", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 3, GroupIDs: []int64{groupID},
			Credentials: map[string]any{"api_key": "k3", "base_url": upstream429.URL + "/v1"},
		},
		// Priority 4: healthy upstream -> pre-handshake connection reused!
		{
			ID: 9804, Name: "cand-healthy", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 4, GroupIDs: []int64{groupID},
			UpstreamCostMultiplier: &mult,
			Credentials:            map[string]any{"api_key": "k4", "base_url": upstreamOK.URL + "/v1"},
		},
	}

	accounts := &grokRealtimeAccountRepoStub{openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{accounts: accs}}
	records := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
	rateLimiter := service.NewRateLimitService(accounts, nil, cfg, nil, nil)
	concCache := &grokRealtimeConcurrencyCacheStub{
		busyAccounts:    map[int64]bool{9801: true},
		waitQueueReject: map[int64]bool{9801: true},
	}
	concSvc := service.NewConcurrencyService(concCache)
	gateway := service.NewOpenAIGatewayService(
		accounts, records, nil, nil, nil, nil, nil, cfg, nil, concSvc,
		service.NewBillingService(cfg, nil), rateLimiter, billing, nil,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, concSvc, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	router := gin.New()
	router.GET("/v1/realtime", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 9850, GroupID: &groupID,
			User: &service.User{ID: 9851, Status: service.StatusActive},
			Group: &service.Group{
				ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive,
				RateMultiplier: 1.0, AudioRealtimePricePerMin: &rtPrice,
			},
		})
		h.GrokRealtime(c)
	})
	gwSrv := httptest.NewServer(router)
	defer gwSrv.Close()

	// Session 1: observes real audio -> bills once, reuses pre-handshake WS (only 1 upstream hit!),
	// preserves non-model query params, cools down 9803, releases all slots.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/v1/realtime?model=grok-voice-2&voice=Ara"
	client, resp, err := coderws.Dial(ctx, wsURL, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	require.NotEqual(t, "text/event-stream", resp.Header.Get("Content-Type"), "non-stream slot wait must not flush SSE headers")

	_, msg, err := client.Read(ctx)
	require.NoError(t, err)
	require.Contains(t, string(msg), "response.audio.delta")
	time.Sleep(15 * time.Millisecond)
	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))

	select {
	case usageLog := <-records.created:
		require.True(t, strings.HasPrefix(usageLog.RequestID, "grok_realtime:"))
		require.Equal(t, "grok-voice-2", usageLog.Model)
		require.Greater(t, usageLog.TotalCost, 0.0)
		require.Greater(t, usageLog.ActualCost, 0.0)
		require.NotNil(t, usageLog.UpstreamCostMultiplier)
		require.True(t, usageLog.UpstreamCostMultiplier.Equal(mult))
	case <-time.After(3 * time.Second):
		t.Fatal("expected usage log after observed audio realtime session")
	}

	require.Equal(t, int32(1), preUpgrade429Hits.Load())
	require.Equal(t, int32(1), goodUpstreamHits.Load(), "pre-handshake WS connection must be reused, not redialed")
	queryMu.Lock()
	require.Equal(t, "grok-voice-2", capturedQuery.Get("model"))
	require.Equal(t, "Ara", capturedQuery.Get("voice"))
	queryMu.Unlock()

	accounts.mu.Lock()
	_, cooledDown := accounts.rateLimitedIDs[9803]
	accounts.mu.Unlock()
	require.True(t, cooledDown, "pre-upgrade 429 must trigger Grok account rate-limit cooldown")

	// Wait briefly for deferred slot release on server goroutine.
	require.Eventually(t, func() bool {
		concCache.mu.Lock()
		defer concCache.mu.Unlock()
		return concCache.acquiredCounts[9802] == concCache.releasedCounts[9802] &&
			concCache.acquiredCounts[9803] == concCache.releasedCounts[9803] &&
			concCache.acquiredCounts[9804] == concCache.releasedCounts[9804]
	}, 2*time.Second, 10*time.Millisecond, "all acquired slots must be released")

	// Session 2: transcript-only (no audio observed) -> MUST NOT bill.
	sendAudio.Store(false)
	client2, _, err := coderws.Dial(ctx, wsURL, nil)
	require.NoError(t, err)
	_, msg2, err := client2.Read(ctx)
	require.NoError(t, err)
	require.Contains(t, string(msg2), "audio_transcript")
	require.NoError(t, client2.Close(coderws.StatusNormalClosure, "done"))

	select {
	case unexpected := <-records.created:
		t.Fatalf("transcript-only realtime session must not be billed, got usage log: %+v", unexpected)
	case <-time.After(200 * time.Millisecond):
	}
}
