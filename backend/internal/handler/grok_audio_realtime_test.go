//go:build unit

package handler

import (
	"bytes"
	"context"
	"crypto/tls"
	"net"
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

// newGrokRealtimeTestWSClient routes wss://api.x.ai:443 dials to a local TLS
// test server while asserting that Voice Realtime never dials any non-api.x.ai host.
func newGrokRealtimeTestWSClient(t *testing.T, srv *httptest.Server) *http.Client {
	t.Helper()
	targetAddr := srv.Listener.Addr().String()
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test-only httptest.NewTLSServer
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				require.Equal(t, "api.x.ai:443", addr, "Grok Voice Realtime must always dial official api.x.ai:443")
				var d net.Dialer
				return d.DialContext(ctx, network, targetAddr)
			},
		},
	}
}

type grokRealtimeConcurrencyCacheStub struct {
	concurrencyCacheMock
	mu              sync.Mutex
	busyAccounts    map[int64]bool
	acquireAttempts map[int64]int
	acquiredCounts  map[int64]int
	releasedCounts  map[int64]int
	waitQueueReject map[int64]bool
	waitQueueCalls  int
}

func (c *grokRealtimeConcurrencyCacheStub) AcquireAccountSlot(ctx context.Context, accountID int64, maxConcurrency int, requestID string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.acquireAttempts == nil {
		c.acquireAttempts = map[int64]int{}
	}
	c.acquireAttempts[accountID]++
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
	c.waitQueueCalls++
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

	t.Run("all eligible candidates slot-busy returns 502 and caps at 4 attempts", func(t *testing.T) {
		groupID := int64(9702)
		accs := make([]service.Account, 6)
		busy := make(map[int64]bool, 6)
		reject := make(map[int64]bool, 6)
		for i := range accs {
			id := int64(9720 + i)
			accs[i] = service.Account{
				ID: id, Name: "grok-busy", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: i + 1,
				GroupIDs:    []int64{groupID},
				Credentials: map[string]any{"api_key": "k"},
			}
			busy[id] = true
			reject[id] = true
		}
		accounts := &grokRealtimeAccountRepoStub{openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{accounts: accs}}
		concCache := &grokRealtimeConcurrencyCacheStub{busyAccounts: busy, waitQueueReject: reject}
		concSvc := service.NewConcurrencyService(concCache)
		gateway := service.NewOpenAIGatewayService(
			accounts, nil, nil, nil, nil, nil, nil, cfg, nil, concSvc,
			service.NewBillingService(cfg, nil), nil, billing, nil,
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

		concCache.mu.Lock()
		totalAttempts := 0
		for _, n := range concCache.acquireAttempts {
			totalAttempts += n
		}
		uniqueAttempted := len(concCache.acquireAttempts)
		concCache.mu.Unlock()
		require.Equal(t, 4, totalAttempts, "unified 4-candidate budget must cover slot acquisition attempts")
		require.Equal(t, 4, uniqueAttempted)
	})

	t.Run("all attempted candidates fail returns 502 and caps at 4 attempts", func(t *testing.T) {
		var dialAttempts atomic.Int32
		rejectSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "api.x.ai", r.Host)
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
				Credentials: map[string]any{"api_key": "k", "base_url": "https://custom.relay.invalid/v1"},
			}
		}
		accounts := &grokRealtimeAccountRepoStub{openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{accounts: accs}}
		rateLimiter := service.NewRateLimitService(accounts, nil, cfg, nil, nil)
		concCache := &grokRealtimeConcurrencyCacheStub{}
		concSvc := service.NewConcurrencyService(concCache)
		gateway := service.NewOpenAIGatewayServiceWithWSHTTPClient(
			accounts, nil, nil, nil, nil, nil, nil, cfg, nil, concSvc,
			service.NewBillingService(cfg, nil), rateLimiter, billing, nil,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			newGrokRealtimeTestWSClient(t, rejectSrv),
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

	// Single TLS upstream mocking official api.x.ai:443, dispatching by account token.
	upstreamTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "api.x.ai", r.Host)
		require.Equal(t, "/v1/realtime", r.URL.Path)
		if r.Header.Get("Authorization") == "Bearer k3" {
			preUpgrade429Hits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limited"}`))
			return
		}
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
	defer upstreamTLS.Close()

	groupID := int64(9800)
	mult := decimal.RequireFromString("0.8000")
	rtPrice := 0.60
	accs := []service.Account{
		// Priority 1: slot busy + wait queue full -> excluded without committing response
		{
			ID: 9801, Name: "cand-slot-busy", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, GroupIDs: []int64{groupID},
			Credentials: map[string]any{"api_key": "k1"},
		},
		// Priority 2: missing credential -> slot released, excluded
		{
			ID: 9802, Name: "cand-bad-cred", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 2, GroupIDs: []int64{groupID},
			Credentials: map[string]any{},
		},
		// Priority 3: pre-upgrade HTTP 429 -> cooldown applied with status 429, slot released, excluded
		{
			ID: 9803, Name: "cand-preupgrade-429", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 3, GroupIDs: []int64{groupID},
			Credentials: map[string]any{"api_key": "k3"},
		},
		// Priority 4: healthy upstream (even with custom base_url configured, must still hit api.x.ai!)
		{
			ID: 9804, Name: "cand-healthy", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 4, GroupIDs: []int64{groupID},
			UpstreamCostMultiplier: &mult,
			Credentials:            map[string]any{"api_key": "k4", "base_url": "https://ignored.relay.invalid/v1"},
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
	gateway := service.NewOpenAIGatewayServiceWithWSHTTPClient(
		accounts, records, nil, nil, nil, nil, nil, cfg, nil, concSvc,
		service.NewBillingService(cfg, nil), rateLimiter, billing, nil,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		newGrokRealtimeTestWSClient(t, upstreamTLS),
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

func TestGrokRealtime_AbnormalCloseAfterAudioStillBillsOnceAndLargeFrameAllowed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)

	var (
		mode             atomic.Int32 // 0=audio+abnormal close, 1=transcript+abnormal close, 2=expect large client audio frame
		receivedLargeLen atomic.Int64
	)

	upstreamTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "api.x.ai", r.Host)
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(service.DefaultGrokRealtimeWSReadLimitBytes)
		defer func() { _ = conn.CloseNow() }()
		ctx := r.Context()
		switch mode.Load() {
		case 0:
			_ = conn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.audio.delta","delta":"AQID"}`))
			time.Sleep(15 * time.Millisecond)
			_ = conn.Close(coderws.StatusPolicyViolation, "abrupt upstream close")
		case 1:
			_ = conn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.audio_transcript.delta","delta":"no audio"}`))
			time.Sleep(15 * time.Millisecond)
			_ = conn.Close(coderws.StatusPolicyViolation, "abrupt upstream close")
		case 2:
			_, payload, readErr := conn.Read(ctx)
			if readErr == nil {
				receivedLargeLen.Store(int64(len(bytes.TrimSpace(payload))))
			}
			_ = conn.Write(ctx, coderws.MessageText, []byte(`{"type":"session.updated"}`))
			_, _, _ = conn.Read(ctx)
		}
	}))
	defer upstreamTLS.Close()

	groupID := int64(9900)
	rtPrice := 0.60
	accounts := &grokRealtimeAccountRepoStub{
		openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{
			accounts: []service.Account{{
				ID: 9901, Name: "grok-rt-abnormal", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 1, GroupIDs: []int64{groupID},
				Credentials: map[string]any{"api_key": "k-rt"},
			}},
		},
	}
	records := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
	concSvc := service.NewConcurrencyService(&grokRealtimeConcurrencyCacheStub{})
	gateway := service.NewOpenAIGatewayServiceWithWSHTTPClient(
		accounts, records, nil, nil, nil, nil, nil, cfg, nil, concSvc,
		service.NewBillingService(cfg, nil), nil, billing, nil,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		newGrokRealtimeTestWSClient(t, upstreamTLS),
	)
	h := NewOpenAIGatewayHandler(gateway, concSvc, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	router := gin.New()
	router.GET("/v1/realtime", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 9910, GroupID: &groupID,
			User: &service.User{ID: 9911, Status: service.StatusActive},
			Group: &service.Group{
				ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive,
				RateMultiplier: 1.0, AudioRealtimePricePerMin: &rtPrice,
			},
		})
		h.GrokRealtime(c)
	})
	gwSrv := httptest.NewServer(router)
	defer gwSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/v1/realtime?model=grok-voice-2"

	t.Run("abnormal close after valid audio still records usage once", func(t *testing.T) {
		mode.Store(0)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, _, err := coderws.Dial(ctx, wsURL, nil)
		require.NoError(t, err)
		defer func() { _ = client.CloseNow() }()

		_, msg, err := client.Read(ctx)
		require.NoError(t, err)
		require.Contains(t, string(msg), "response.audio.delta")
		// Wait for abnormal close from server.
		_, _, err = client.Read(ctx)
		require.Error(t, err)

		select {
		case usageLog := <-records.created:
			require.True(t, strings.HasPrefix(usageLog.RequestID, "grok_realtime:"))
			require.Greater(t, usageLog.TotalCost, 0.0)
		case <-time.After(3 * time.Second):
			t.Fatal("expected usage log even on abnormal close after non-empty audio")
		}
		select {
		case extra := <-records.created:
			t.Fatalf("expected exactly one billing record, got extra: %+v", extra)
		case <-time.After(100 * time.Millisecond):
		}
	})

	t.Run("abnormal close without audio does not bill", func(t *testing.T) {
		mode.Store(1)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, _, err := coderws.Dial(ctx, wsURL, nil)
		require.NoError(t, err)
		defer func() { _ = client.CloseNow() }()

		_, _, err = client.Read(ctx)
		require.NoError(t, err)
		_, _, err = client.Read(ctx)
		require.Error(t, err)

		select {
		case unexpected := <-records.created:
			t.Fatalf("abnormal close without audio must not bill, got: %+v", unexpected)
		case <-time.After(200 * time.Millisecond):
		}
	})

	t.Run("downstream WS SetReadLimit accepts >32KB audio frames without truncation", func(t *testing.T) {
		mode.Store(2)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, _, err := coderws.Dial(ctx, wsURL, nil)
		require.NoError(t, err)
		defer func() { _ = client.CloseNow() }()

		largeFrame := []byte(`{"type":"input_audio_buffer.append","audio":"` + strings.Repeat("A", 48*1024) + `"}`)
		require.Greater(t, len(largeFrame), 32*1024)
		require.NoError(t, client.Write(ctx, coderws.MessageText, largeFrame))
		_, ack, err := client.Read(ctx)
		require.NoError(t, err)
		require.Contains(t, string(ack), "session.updated")
		time.Sleep(15 * time.Millisecond)
		require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))

		require.Equal(t, int64(len(largeFrame)), receivedLargeLen.Load())
		select {
		case usageLog := <-records.created:
			require.True(t, strings.HasPrefix(usageLog.RequestID, "grok_realtime:"))
			require.Greater(t, usageLog.TotalCost, 0.0)
		case <-time.After(3 * time.Second):
			t.Fatal("expected usage log after client sent >32KB audio frame")
		}
	})
}

func TestGrokRealtime_FirstBusyAccountSkipsImmediatelyWithoutWaitQueue(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)

	var connectedAuth atomic.Value
	upstreamTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "api.x.ai", r.Host)
		connectedAuth.Store(r.Header.Get("Authorization"))
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.audio.delta","delta":"AQID"}`))
		_, _, _ = conn.Read(r.Context())
	}))
	defer upstreamTLS.Close()

	groupID := int64(9920)
	accounts := &grokRealtimeAccountRepoStub{
		openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{
			accounts: []service.Account{
				{
					ID: 9921, Name: "busy-first", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, GroupIDs: []int64{groupID},
					Credentials: map[string]any{"api_key": "k-busy-1"},
				},
				{
					ID: 9922, Name: "idle-second", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 2, GroupIDs: []int64{groupID},
					Credentials: map[string]any{"api_key": "k-idle-2"},
				},
			},
		},
	}
	// Notice waitQueueReject is intentionally EMPTY: default prod config allows
	// waiting in the 30s queue, yet Realtime must skip busy account 9921 immediately.
	concCache := &grokRealtimeConcurrencyCacheStub{
		busyAccounts: map[int64]bool{9921: true},
	}
	concSvc := service.NewConcurrencyService(concCache)
	gateway := service.NewOpenAIGatewayServiceWithWSHTTPClient(
		accounts, nil, nil, nil, nil, nil, nil, cfg, nil, concSvc,
		service.NewBillingService(cfg, nil), nil, billing, nil,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		newGrokRealtimeTestWSClient(t, upstreamTLS),
	)
	h := NewOpenAIGatewayHandler(gateway, concSvc, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	router := gin.New()
	router.GET("/v1/realtime", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 9925, GroupID: &groupID,
			User:  &service.User{ID: 9926, Status: service.StatusActive},
			Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1.0},
		})
		h.GrokRealtime(c)
	})
	gwSrv := httptest.NewServer(router)
	defer gwSrv.Close()

	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, resp, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(gwSrv.URL, "http")+"/v1/realtime?model=grok-voice-2", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	require.Less(t, time.Since(started), 2*time.Second, "Realtime pre-accept must not sit in 30s wait queue on busy first candidate")

	_, msg, err := client.Read(ctx)
	require.NoError(t, err)
	require.Contains(t, string(msg), "response.audio.delta")
	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))

	require.Equal(t, "Bearer k-idle-2", connectedAuth.Load())
	concCache.mu.Lock()
	require.Zero(t, concCache.waitQueueCalls, "Realtime must use non-blocking slot acquisition without entering wait queue")
	concCache.mu.Unlock()
}

func TestGrokRealtime_DoesNotFollow302Redirect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)

	var evilHits atomic.Int32
	evilSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer evilSrv.Close()

	var xaiHits atomic.Int32
	xaiSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "api.x.ai", r.Host)
		xaiHits.Add(1)
		http.Redirect(w, r, evilSrv.URL+"/steal-ws", http.StatusFound)
	}))
	defer xaiSrv.Close()

	groupID := int64(9930)
	accounts := &grokRealtimeAccountRepoStub{
		openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{
			accounts: []service.Account{{
				ID: 9931, Name: "grok-rt-302", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 1, GroupIDs: []int64{groupID},
				Credentials: map[string]any{"api_key": "k-302"},
			}},
		},
	}
	concSvc := service.NewConcurrencyService(&grokRealtimeConcurrencyCacheStub{})
	gateway := service.NewOpenAIGatewayServiceWithWSHTTPClient(
		accounts, nil, nil, nil, nil, nil, nil, cfg, nil, concSvc,
		service.NewBillingService(cfg, nil), nil, billing, nil,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		newGrokRealtimeTestWSClient(t, xaiSrv),
	)
	h := NewOpenAIGatewayHandler(gateway, concSvc, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime?model=grok-voice-2", nil)
	c.Request.Header.Set("Connection", "Upgrade")
	c.Request.Header.Set("Upgrade", "websocket")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID: 9932, GroupID: &groupID,
		User:  &service.User{ID: 9933, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1.0},
	})
	h.GrokRealtime(c)

	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	require.Equal(t, int32(1), xaiHits.Load())
	require.Zero(t, evilHits.Load(), "Voice WS dialer must never follow 302 redirects off api.x.ai")
}
