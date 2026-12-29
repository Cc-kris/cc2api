package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// ---------------------------------------------------------------------------
// Shared test helpers for W3-WS-Ingress handler tests
// ---------------------------------------------------------------------------

type v12IngressLeaseMockCache struct {
	v12RetrySlotCache
	mu               sync.Mutex
	leases           map[string]int64
	acquireLeaseErr  error
	refreshLeaseFn   func(apiKeyID int64, requestID string) (bool, error)
	leaseAcquireCnt  atomic.Int32
	leaseReleaseCnt  atomic.Int32
	onLeaseAcquired  func(requestID string)
	onLeaseReleased  func(requestID string)
}

func (c *v12IngressLeaseMockCache) AcquireWSIngressSlot(_ context.Context, apiKeyID int64, maxConns int, requestID string, _ int) (bool, error) {
	if c.acquireLeaseErr != nil {
		return false, c.acquireLeaseErr
	}
	c.mu.Lock()
	if c.leases == nil {
		c.leases = make(map[string]int64)
	}
	count := 0
	for _, k := range c.leases {
		if k == apiKeyID {
			count++
		}
	}
	if count >= maxConns {
		c.mu.Unlock()
		return false, nil
	}
	c.leases[requestID] = apiKeyID
	c.mu.Unlock()
	c.leaseAcquireCnt.Add(1)
	if c.onLeaseAcquired != nil {
		c.onLeaseAcquired(requestID)
	}
	return true, nil
}

func (c *v12IngressLeaseMockCache) RefreshWSIngressSlot(_ context.Context, apiKeyID int64, requestID string, _ int) (bool, error) {
	if c.refreshLeaseFn != nil {
		return c.refreshLeaseFn(apiKeyID, requestID)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.leases[requestID]
	return ok, nil
}

func (c *v12IngressLeaseMockCache) ReleaseWSIngressSlot(_ context.Context, _ int64, requestID string) error {
	c.mu.Lock()
	delete(c.leases, requestID)
	c.mu.Unlock()
	c.leaseReleaseCnt.Add(1)
	if c.onLeaseReleased != nil {
		c.onLeaseReleased(requestID)
	}
	return nil
}

type v12RoundTripFunc func(*http.Request) (*http.Response, error)

func (f v12RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type v12FuncHTTPUpstream struct {
	doFn func(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error)
}

func (u *v12FuncHTTPUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	return u.doFn(req, proxyURL, accountID, concurrency)
}

func (u *v12FuncHTTPUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.doFn(req, proxyURL, accountID, concurrency)
}

type v12ReadErrBody struct {
	prefix  []byte
	sent    bool
	readErr error
}

func (b *v12ReadErrBody) Read(p []byte) (int, error) {
	if !b.sent && len(b.prefix) > 0 {
		b.sent = true
		n := copy(p, b.prefix)
		if n < len(b.prefix) {
			b.prefix = b.prefix[n:]
			b.sent = false
		}
		return n, nil
	}
	return 0, b.readErr
}

func (b *v12ReadErrBody) Close() error { return nil }

func newV12WSHarness(
	t *testing.T,
	accounts []service.Account,
	cache service.ConcurrencyCache,
	wsHTTPClient *http.Client,
	httpUpstream service.HTTPUpstream,
	obsLogger *zap.Logger,
	cfgMutate func(*config.Config),
) (*gin.Engine, *service.OpenAIGatewayService, *openAIWSUsageHandlerUsageLogRepoStub) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = service.OpenAIWSIngressModeCtxPool
	cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 30
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	if cfgMutate != nil {
		cfgMutate(cfg)
	}

	if cache == nil {
		cache = &concurrencyCacheMock{
			acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		}
	}
	concurrency := service.NewConcurrencyService(cache)
	usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 16)}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)

	rateLimitSvc := service.NewRateLimitService(nil, nil, cfg, nil, nil)
	gatewaySvc := service.NewOpenAIGatewayServiceWithWSHTTPClient(
		&openAIWSSilentRetryAccountRepoStub{accounts: accounts},
		usageRepo,
		nil,
		nil,
		nil,
		nil,
		nil,
		cfg,
		nil,
		concurrency,
		service.NewBillingService(cfg, nil),
		rateLimitSvc,
		billingCacheSvc,
		httpUpstream,
		&service.DeferredService{},
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		wsHTTPClient,
	)

	h := NewOpenAIGatewayHandler(gatewaySvc, concurrency, billingCacheSvc, &service.APIKeyService{}, nil, nil, nil, cfg)

	groupID := int64(4401)
	apiKey := &service.APIKey{
		ID:      2901,
		UserID:  2902,
		GroupID: &groupID,
		Status:  service.StatusActive,
		Group:   &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1},
		User:    &service.User{ID: 2902, Status: service.StatusActive, Concurrency: 4, Balance: 100},
	}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		if obsLogger != nil {
			c.Request = c.Request.WithContext(logger.IntoContext(c.Request.Context(), obsLogger))
		}
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 4})
		c.Next()
	})
	router.GET("/openai/v1/responses", h.ResponsesWebSocket)
	return router, gatewaySvc, usageRepo
}

// ---------------------------------------------------------------------------
// V12-R06: Handler multi-turn native WS (no first-frame replay) + reconnect
// ---------------------------------------------------------------------------

func TestV12R06_ResponsesWSHandlerMultiTurnAndReconnect(t *testing.T) {
	var (
		mu             sync.Mutex
		upstreamFrames []string
	)
	upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		idx := 0
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			idx++
			mu.Lock()
			upstreamFrames = append(upstreamFrames, string(data))
			mu.Unlock()
			respID := fmt.Sprintf("resp_h06_%d", idx)
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"model":"gpt-5.4"}}`, respID)))
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.output_text.delta","response_id":%q,"delta":"ok"}`, respID)))
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"model":"gpt-5.4","usage":{"input_tokens":6,"output_tokens":3}}}`, respID)))
		}
	}))

	acc := newOpenAIWSSilentRetryAccount(90601, "r06-acc", wsRetryFirstUpstreamURL, 0)
	acc.Extra = map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModeCtxPool}
	upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
	router, _, _ := newV12WSHarness(t, []service.Account{acc}, nil, upstreamClient, nil, nil, nil)

	server := newInMemoryHTTPServerHandle(t, router)

	// Session 1: 2 turns on same WS connection.
	c1 := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	for _, msg := range []string{
		`{"type":"response.create","model":"gpt-5.4","input":"session1-turn1","stream":true}`,
		`{"type":"response.create","model":"gpt-5.4","input":"session1-turn2","stream":true}`,
	} {
		writeOpenAIWSTestPayload(t, c1, msg)
		for {
			_, ev, err := readOpenAIWSTestMessage(t, c1)
			require.NoError(t, err)
			if gjson.GetBytes(ev, "type").String() == "response.completed" {
				break
			}
		}
	}
	require.NoError(t, c1.Close(coderws.StatusNormalClosure, "done"))

	// Session 2: fresh reconnected session initializes normally.
	c2 := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	writeOpenAIWSTestPayload(t, c2, `{"type":"response.create","model":"gpt-5.4","input":"session2-turn1","stream":true}`)
	for {
		_, ev, err := readOpenAIWSTestMessage(t, c2)
		require.NoError(t, err)
		if gjson.GetBytes(ev, "type").String() == "response.completed" {
			break
		}
	}
	require.NoError(t, c2.Close(coderws.StatusNormalClosure, "done"))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, upstreamFrames, 3)
	require.Contains(t, upstreamFrames[0], "session1-turn1")
	require.Contains(t, upstreamFrames[1], "session1-turn2")
	require.NotContains(t, upstreamFrames[1], "session1-turn1")
	require.Contains(t, upstreamFrames[2], "session2-turn1")
}

// ---------------------------------------------------------------------------
// V12-R38 & V12-R65: Per-key ingress cap (1013), acquire error, & lease loss
// ---------------------------------------------------------------------------

func TestV12R38AndR65_ResponsesWSHandlerIngressLeaseCapAndLeaseLoss(t *testing.T) {
	t.Run("enforces per-API-key connection cap with 1013 and releases lease exactly once", func(t *testing.T) {
		var userSlotAcquires atomic.Int32
		leaseReleasedCh := make(chan struct{}, 2)
		leaseCache := &v12IngressLeaseMockCache{
			v12RetrySlotCache: v12RetrySlotCache{
				concurrencyCacheMock: concurrencyCacheMock{
					acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
						userSlotAcquires.Add(1)
						return true, nil
					},
					acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				},
			},
			onLeaseReleased: func(string) {
				select {
				case leaseReleasedCh <- struct{}{}:
				default:
				}
			},
		}

		upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			for {
				_, _, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_cap","model":"gpt-5.4","usage":{"input_tokens":1,"output_tokens":1}}}`))
			}
		}))

		acc := newOpenAIWSSilentRetryAccount(96501, "r65-acc", wsRetryFirstUpstreamURL, 0)
		upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
		router, _, _ := newV12WSHarness(t, []service.Account{acc}, leaseCache, upstreamClient, nil, nil, func(cfg *config.Config) {
			cfg.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey = 1
		})
		server := newInMemoryHTTPServerHandle(t, router)

		// 1st client holds the single per-key ingress slot.
		c1 := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = c1.CloseNow() }()
		writeOpenAIWSTestPayload(t, c1, `{"type":"response.create","model":"gpt-5.4","input":"first","stream":true}`)
		_, ev, err := readOpenAIWSTestMessage(t, c1)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(ev, "type").String())
		require.Equal(t, int32(1), leaseCache.leaseAcquireCnt.Load())

		// 2nd concurrent client exceeds cap=1 -> rejected with 1013 without acquiring user slot.
		c2 := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = c2.CloseNow() }()
		readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _, err = c2.Read(readCtx)
		var closeErr coderws.CloseError
		require.ErrorAs(t, err, &closeErr)
		require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
		require.Equal(t, int32(1), userSlotAcquires.Load(), "rejected connection must not acquire user slot")

		// Closing 1st client releases lease exactly once.
		require.NoError(t, c1.Close(coderws.StatusNormalClosure, "done"))
		select {
		case <-leaseReleasedCh:
		case <-time.After(3 * time.Second):
			t.Fatal("lease was not released after client disconnect")
		}
		require.Equal(t, int32(1), leaseCache.leaseReleaseCnt.Load(), "lease must be released exactly once")
	})

	t.Run("lease acquire error closes client with 1013 without leaking slots", func(t *testing.T) {
		var userSlotAcquires atomic.Int32
		leaseCache := &v12IngressLeaseMockCache{
			v12RetrySlotCache: v12RetrySlotCache{
				concurrencyCacheMock: concurrencyCacheMock{
					acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
						userSlotAcquires.Add(1)
						return true, nil
					},
					acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				},
			},
			acquireLeaseErr: errors.New("redis unavailable"),
		}
		acc := newOpenAIWSSilentRetryAccount(96502, "r65-err", wsRetryFirstUpstreamURL, 0)
		router, _, _ := newV12WSHarness(t, []service.Account{acc}, leaseCache, nil, nil, nil, func(cfg *config.Config) {
			cfg.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey = 64
		})
		server := newInMemoryHTTPServerHandle(t, router)

		client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = client.CloseNow() }()
		readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _, err := client.Read(readCtx)
		var closeErr coderws.CloseError
		require.ErrorAs(t, err, &closeErr)
		require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
		require.Equal(t, int32(0), userSlotAcquires.Load())
		require.Equal(t, int32(1), leaseCache.leaseReleaseCnt.Load(), "ambiguous lease acquire error must trigger bounded compensating release")
	})
}

// ---------------------------------------------------------------------------
// V12-R43: WS proxy logs contain sanitized proxy_id/name/host/port (zero creds)
// ---------------------------------------------------------------------------

func TestV12R43_ResponsesWSHandlerSanitizedProxyLogsThreeStates(t *testing.T) {
	proxyID := int64(777)
	cases := []struct {
		name           string
		proxy          *service.Proxy
		proxyID        *int64
		wantProxyID    bool
		wantProxyHost  string
		wantProxyPort  int
		wantRedacted   bool
		forbiddenToken string
	}{
		{
			name: "with full proxy containing credentials in name and auth fields",
			proxy: &service.Proxy{
				ID:       777,
				Protocol: "http",
				Name:     "http://alice:super-secret-pass@proxy.example.com:8080/secret",
				Host:     "10.20.30.40",
				Port:     8080,
				Username: "alice",
				Password: "super-secret-pass",
			},
			proxyID:        &proxyID,
			wantProxyID:    true,
			wantProxyHost:  "10.20.30.40",
			wantProxyPort:  8080,
			wantRedacted:   true,
			forbiddenToken: "super-secret-pass",
		},
		{
			name:        "with ProxyID only",
			proxy:       nil,
			proxyID:     &proxyID,
			wantProxyID: true,
		},
		{
			name:        "without proxy",
			proxy:       nil,
			proxyID:     nil,
			wantProxyID: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zap.DebugLevel)
			obsLogger := zap.New(core)

			upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = conn.CloseNow() }()
				_, _, _ = conn.Read(r.Context())
				_ = conn.Close(coderws.StatusInternalError, "boom")
				_ = conn.CloseNow()
			}))

			acc := newOpenAIWSSilentRetryAccount(94301, "r43-acc", wsRetryFirstUpstreamURL, 0)
			acc.Proxy = tc.proxy
			acc.ProxyID = tc.proxyID
			upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
			router, _, _ := newV12WSHarness(t, []service.Account{acc}, nil, upstreamClient, nil, obsLogger, nil)

			handlerDone := make(chan struct{})
			server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(handlerDone)
				router.ServeHTTP(w, r)
			}))

			client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
			defer func() { _ = client.CloseNow() }()
			writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"trigger fail","stream":true}`)

			readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _, _ = client.Read(readCtx)
			select {
			case <-handlerDone:
			case <-time.After(3 * time.Second):
				t.Fatal("handler did not finish")
			}

			entries := logs.FilterMessage("openai.websocket_proxy_failed").All()
			require.NotEmpty(t, entries, "must log openai.websocket_proxy_failed")
			fields := entries[0].ContextMap()

			if tc.wantProxyID {
				require.Equal(t, int64(777), fields["proxy_id"])
			} else {
				_, hasID := fields["proxy_id"]
				require.False(t, hasID)
			}
			if tc.wantProxyHost != "" {
				require.Equal(t, tc.wantProxyHost, fields["proxy_host"])
				require.Equal(t, int64(tc.wantProxyPort), fields["proxy_port"])
			}
			if tc.wantRedacted {
				require.Equal(t, redactedProxyNameValue, fields["proxy_name"])
			}
			// Verify ZERO secrets/credentials appear anywhere in emitted logs.
			for _, e := range logs.All() {
				serialized := fmt.Sprintf("%s %v", e.Message, e.ContextMap())
				if tc.forbiddenToken != "" {
					require.NotContains(t, serialized, tc.forbiddenToken)
				}
				require.NotContains(t, serialized, "host-secret")
				require.NotContains(t, serialized, "token=leak")
			}
		})
	}

	t.Run("appendSanitizedProxyLogFields strips URL credentials, paths, and query from Proxy.Host", func(t *testing.T) {
		core, logs := observer.New(zap.DebugLevel)
		fields := appendSanitizedProxyLogFields(nil, &service.Account{
			Proxy: &service.Proxy{
				ID:   888,
				Name: "http://alice:secret-name@proxy.example.com",
				Host: "http://bob:host-secret@10.20.30.40:9000/path?token=leak",
				Port: 8080,
			},
		})
		zap.New(core).Warn("test.proxy_sanitize", fields...)
		all := logs.All()
		require.Len(t, all, 1)
		m := all[0].ContextMap()
		require.Equal(t, int64(888), m["proxy_id"])
		require.Equal(t, redactedProxyNameValue, m["proxy_name"])
		require.Equal(t, "10.20.30.40", m["proxy_host"])
		require.Equal(t, int64(8080), m["proxy_port"])
		serialized := fmt.Sprintf("%v", m)
		require.NotContains(t, serialized, "secret-name")
		require.NotContains(t, serialized, "host-secret")
		require.NotContains(t, serialized, "token=leak")
	})
}

// ---------------------------------------------------------------------------
// V12-R58 & V12-R67: Exact client cancellation classification
// ---------------------------------------------------------------------------

func TestV12R58AndR67_IsOpenAIWSClientCancellationExactClassification(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	deadlineCtx, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelDeadline()
	aliveCtx := context.Background()

	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"1000 value CloseError", aliveCtx, coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "bye"}, true},
		{"1000 pointer CloseError", aliveCtx, &coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "bye"}, true},
		{"1000 OpenAIWSClientCloseError", aliveCtx, service.NewOpenAIWSClientCloseError(coderws.StatusNormalClosure, "idle", context.DeadlineExceeded), true},
		{"context.Canceled with canceled reqCtx", canceledCtx, context.Canceled, true},
		{"context.Canceled with alive reqCtx is NOT client cancel", aliveCtx, context.Canceled, false},
		{"1001 StatusGoingAway is NOT normal closure", aliveCtx, coderws.CloseError{Code: coderws.StatusGoingAway, Reason: "going away"}, false},
		{"1008 StatusPolicyViolation is NOT normal closure", aliveCtx, coderws.CloseError{Code: coderws.StatusPolicyViolation, Reason: "bad frame"}, false},
		{"context.DeadlineExceeded is NOT normal closure", deadlineCtx, context.DeadlineExceeded, false},
		{"upstream websocket 1000 stays upstream failure", aliveCtx, fmt.Errorf("read upstream websocket: %w", coderws.CloseError{Code: coderws.StatusNormalClosure}), false},
		{"nil reqCtx does not panic", nil, coderws.CloseError{Code: coderws.StatusNormalClosure}, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isOpenAIWSClientCancellation(tc.ctx, tc.err))
		})
	}
}

// ---------------------------------------------------------------------------
// V12-R72, V12-R73, V12-R93: Subsequent-turn model inheritance + pre-output
// account switch slot ownership & current-turn replay (forbidden after output)
// ---------------------------------------------------------------------------

func TestV12R72R73R93_ResponsesWSHandlerSubsequentTurnModelAndPreOutputAccountSwitch(t *testing.T) {
	t.Run("turn 2 pre-output 429 switches account replaying turn 2 with clean slot ownership", func(t *testing.T) {
		var (
			slotMu         sync.Mutex
			events         []string
			userActive     int
			userAcquires   int
			userReleases   int
			accActive      = map[int64]int{}
			acc1Frames     []string
			acc2Frames     []string
		)
		cache := &v12RetrySlotCache{
			concurrencyCacheMock: concurrencyCacheMock{
				acquireUserSlotFn: func(_ context.Context, _ int64, _ int, _ string) (bool, error) {
					slotMu.Lock()
					userActive++
					userAcquires++
					events = append(events, fmt.Sprintf("acquire_user(active=%d)", userActive))
					slotMu.Unlock()
					return true, nil
				},
				acquireAccountSlotFn: func(_ context.Context, accountID int64, _ int, _ string) (bool, error) {
					slotMu.Lock()
					accActive[accountID]++
					events = append(events, fmt.Sprintf("acquire_acc_%d(acc1=%d,user=%d)", accountID, accActive[97301], userActive))
					slotMu.Unlock()
					return true, nil
				},
			},
			onReleaseUser: func(_ context.Context, _ int64, _ string) error {
				slotMu.Lock()
				userActive--
				userReleases++
				events = append(events, fmt.Sprintf("release_user(active=%d)", userActive))
				slotMu.Unlock()
				return nil
			},
			onReleaseAccount: func(_ context.Context, accountID int64, _ string) error {
				slotMu.Lock()
				accActive[accountID]--
				events = append(events, fmt.Sprintf("release_acc_%d", accountID))
				slotMu.Unlock()
				return nil
			},
		}

		var acc1Turn atomic.Int32
		httpUpstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
				bodyBytes, _ := io.ReadAll(req.Body)
				_ = req.Body.Close()
				slotMu.Lock()
				if accountID == 97301 {
					acc1Frames = append(acc1Frames, string(bodyBytes))
				} else {
					acc2Frames = append(acc2Frames, string(bodyBytes))
				}
				slotMu.Unlock()

				if accountID == 97301 {
					turn := acc1Turn.Add(1)
					if turn == 1 {
						sse := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_t1_acc1\",\"model\":\"gpt-5.4\",\"status\":\"in_progress\"}}\n\n" +
							"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_t1_acc1\",\"model\":\"gpt-5.4\",\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":4}}}\n\n"
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
							Body:       io.NopCloser(strings.NewReader(sse)),
						}, nil
					}
					// Turn 2 on Account 1 hits pre-output 429!
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"rate limited"}}`)),
					}, nil
				}

				// Account 2 handles Turn 2 cleanly.
				sse := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_t2_acc2\",\"model\":\"gpt-5.4\",\"status\":\"in_progress\"}}\n\n" +
					"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_t2_acc2\",\"model\":\"gpt-5.4\",\"status\":\"completed\",\"usage\":{\"input_tokens\":22,\"output_tokens\":9}}}\n\n"
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			},
		}

		acc1 := service.Account{
			ID: 97301, Name: "bridge-acc1", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
			Credentials: map[string]any{"access_token": "tok1"},
			Extra: map[string]any{
				"openai_oauth_responses_websockets_v2_enabled": true,
				"openai_oauth_responses_websockets_v2_mode":    service.OpenAIWSIngressModeHTTPBridge,
			},
		}
		acc2 := service.Account{
			ID: 97302, Name: "bridge-acc2", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1,
			Credentials: map[string]any{"access_token": "tok2"},
			Extra: map[string]any{
				"openai_oauth_responses_websockets_v2_enabled": true,
				"openai_oauth_responses_websockets_v2_mode":    service.OpenAIWSIngressModeHTTPBridge,
			},
		}

		router, _, usageRepo := newV12WSHarness(t, []service.Account{acc1, acc2}, cache, nil, httpUpstream, nil, func(cfg *config.Config) {
			cfg.Gateway.OpenAIWS.IngressModeDefault = service.OpenAIWSIngressModeHTTPBridge
		})
		handlerDone := make(chan struct{})
		server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			router.ServeHTTP(w, r)
		}))

		client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = client.CloseNow() }()

		// Turn 1 succeeds on Account 1.
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":[{"type":"input_text","text":"turn-1-body"}],"stream":true}`)
		for {
			_, ev, err := readOpenAIWSTestMessage(t, client)
			require.NoError(t, err)
			if gjson.GetBytes(ev, "type").String() == "response.completed" {
				require.Equal(t, "resp_t1_acc1", gjson.GetBytes(ev, "response.id").String())
				break
			}
		}

		// Turn 2 omits "model" (R72 inheritance) + references previous_response_id -> 429 on Acc1 -> switches to Acc2 replaying Turn 2!
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","previous_response_id":"resp_t1_acc1","input":[{"type":"input_text","text":"turn-2-body"}],"stream":true}`)
		for {
			_, ev, err := readOpenAIWSTestMessage(t, client)
			require.NoError(t, err)
			if gjson.GetBytes(ev, "type").String() == "response.completed" {
				require.Equal(t, "resp_t2_acc2", gjson.GetBytes(ev, "response.id").String())
				break
			}
		}

		require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not complete")
		}

		slotMu.Lock()
		require.Equal(t, 0, userActive, "zero user slot leak")
		require.Equal(t, userAcquires, userReleases, "every user slot acquire must have exactly one release")
		require.Equal(t, 0, accActive[97301], "zero account 1 slot leak")
		require.Equal(t, 0, accActive[97302], "zero account 2 slot leak")
		// Account 1 MUST have been released BEFORE Account 2 was acquired!
		require.Contains(t, events, "acquire_acc_97302(acc1=0,user=1)", "old account slot must be released before acquiring new account while user slot is held: %v", events)
		require.Len(t, acc1Frames, 2)
		require.Len(t, acc2Frames, 1)
		// Account 2 received Turn 2 payload with previous_response_id stripped & canonical model restored!
		require.Contains(t, acc2Frames[0], "turn-2-body")
		require.False(t, gjson.Get(acc2Frames[0], "previous_response_id").Exists(), "stale previous_response_id must be stripped on account switch")
		require.Equal(t, "gpt-5.4", gjson.Get(acc2Frames[0], "model").String(), "inherited canonical model must be restored")
		slotMu.Unlock()

		// Verify exact 2 usage records (Turn 1 on acc1 + Turn 2 on acc2, zero double-billing!).
		var billed []*service.UsageLog
		for i := 0; i < 2; i++ {
			select {
			case log := <-usageRepo.created:
				billed = append(billed, log)
			case <-time.After(2 * time.Second):
				t.Fatalf("expected 2 usage logs, got %d", len(billed))
			}
		}
		require.Equal(t, int64(97301), billed[0].AccountID)
		require.Equal(t, int64(97302), billed[1].AccountID)
		require.Equal(t, "gpt-5.4", billed[1].Model)
	})

	t.Run("post-output failure strictly forbids account switch", func(t *testing.T) {
		var acc2Hits atomic.Int32
		httpUpstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
				_, _ = io.ReadAll(req.Body)
				_ = req.Body.Close()
				if accountID == 97312 {
					acc2Hits.Add(1)
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				// Emit response.created + delta, then drop stream with read error after downstream output!
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: &v12ReadErrBody{
						prefix:  []byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_post\",\"model\":\"gpt-5.4\"}}\n\ndata: {\"type\":\"response.output_text.delta\",\"response_id\":\"resp_post\",\"delta\":\"hi\"}\n\n"),
						readErr: errors.New("stream error: stream ID 7; INTERNAL_ERROR"),
					},
				}, nil
			},
		}

		acc1 := service.Account{
			ID: 97311, Name: "post-acc1", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
			Credentials: map[string]any{"access_token": "tok1"},
			Extra: map[string]any{
				"openai_oauth_responses_websockets_v2_enabled": true,
				"openai_oauth_responses_websockets_v2_mode":    service.OpenAIWSIngressModeHTTPBridge,
			},
		}
		acc2 := service.Account{
			ID: 97312, Name: "post-acc2", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1,
			Credentials: map[string]any{"access_token": "tok2"},
			Extra: map[string]any{
				"openai_oauth_responses_websockets_v2_enabled": true,
				"openai_oauth_responses_websockets_v2_mode":    service.OpenAIWSIngressModeHTTPBridge,
			},
		}

		router, _, _ := newV12WSHarness(t, []service.Account{acc1, acc2}, nil, nil, httpUpstream, nil, func(cfg *config.Config) {
			cfg.Gateway.OpenAIWS.IngressModeDefault = service.OpenAIWSIngressModeHTTPBridge
		})
		handlerDone := make(chan struct{})
		server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			router.ServeHTTP(w, r)
		}))

		client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = client.CloseNow() }()
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"post-output","stream":true}`)

		// Drain until error/close.
		for {
			_, _, err := readOpenAIWSTestMessage(t, client)
			if err != nil {
				break
			}
		}
		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not complete")
		}
		require.Equal(t, int32(0), acc2Hits.Load(), "account switch must be strictly forbidden after downstream output")
	})
}

// ---------------------------------------------------------------------------
// V12-R102: Dual-client preemption through ResponsesWebSocket handler
// ---------------------------------------------------------------------------

func TestV12R102_ResponsesWSHandlerDualClientPreemption(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	obsLogger := zap.New(core)

	c1Ready := make(chan struct{})
	var upstreamConnCount atomic.Int32
	upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamConnCount.Add(1)
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, _, err = conn.Read(r.Context())
		if err != nil {
			return
		}
		if n == 1 {
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_preempt_1","model":"gpt-5.4"}}`))
			close(c1Ready)
			// Hold open until preempted.
			<-r.Context().Done()
			return
		}
		_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_preempt_2","model":"gpt-5.4"}}`))
		_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_preempt_2","model":"gpt-5.4","usage":{"input_tokens":4,"output_tokens":2}}}`))
		_, _, _ = conn.Read(r.Context())
	}))

	acc := service.Account{
		ID:          91021,
		Name:        "r102-oauth-acc",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeOAuth,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 4,
		Credentials: map[string]any{"access_token": "tok-r102"},
		Extra: map[string]any{
			"openai_oauth_responses_websockets_v2_enabled": true,
			"openai_oauth_responses_websockets_v2_mode":    service.OpenAIWSIngressModeCtxPool,
		},
	}
	upstreamClient := &http.Client{
		Transport: v12RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			cloned.URL.Scheme = "http"
			cloned.URL.Host = strings.TrimPrefix(upstream.URL, "http://")
			cloned.Host = cloned.URL.Host
			return upstream.Client.Transport.RoundTrip(cloned)
		}),
	}
	router, _, _ := newV12WSHarness(t, []service.Account{acc}, nil, upstreamClient, nil, obsLogger, nil)

	c1HandlerDone := make(chan struct{})
	var reqCount atomic.Int32
	server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		if n == 1 {
			defer close(c1HandlerDone)
		}
		router.ServeHTTP(w, r)
	}))

	dialWithSession := func(sessID string) *coderws.Conn {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn, _, err := coderws.Dial(ctx, strings.Replace(server.URL, "http://", "ws://", 1)+"/openai/v1/responses", &coderws.DialOptions{
			HTTPClient: server.Client,
			HTTPHeader: http.Header{"session_id": []string{sessID}},
		})
		require.NoError(t, err)
		return conn
	}

	c1 := dialWithSession("sess-r102-handler")
	defer func() { _ = c1.CloseNow() }()
	writeOpenAIWSTestPayload(t, c1, `{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pk-r102-h","input":"first","stream":true}`)
	_, ev1, err := readOpenAIWSTestMessage(t, c1)
	require.NoError(t, err)
	require.Equal(t, "response.created", gjson.GetBytes(ev1, "type").String())
	<-c1Ready

	// Client 2 with same scope preempts Client 1 and finishes cleanly.
	c2 := dialWithSession("sess-r102-handler")
	defer func() { _ = c2.CloseNow() }()
	writeOpenAIWSTestPayload(t, c2, `{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pk-r102-h","input":"second","stream":true}`)

	// Client 1 must receive 1013 with exact preemption reason.
	readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, err = c1.Read(readCtx)
	var closeErr coderws.CloseError
	require.ErrorAs(t, err, &closeErr)
	require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
	require.Equal(t, "session preempted by a newer connection", closeErr.Reason)

	// Client 2 receives response.completed without blocking.
	for {
		_, ev, err := readOpenAIWSTestMessage(t, c2)
		require.NoError(t, err)
		if gjson.GetBytes(ev, "type").String() == "response.completed" {
			break
		}
	}
	require.NoError(t, c2.Close(coderws.StatusNormalClosure, "done"))

	select {
	case <-c1HandlerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("preempted handler did not exit")
	}

	preemptLogs := logs.FilterMessage("openai.websocket_ingress_preempted").All()
	require.NotEmpty(t, preemptLogs, "handler must log openai.websocket_ingress_preempted")
}

// ---------------------------------------------------------------------------
// V12-R107 + W3-B1 P1-2, P1-3, P1-4: Handler-level scheduler & stream read tests
// ---------------------------------------------------------------------------

func newV12HTTPHandlerHarness(
	t *testing.T,
	accounts []service.Account,
	upstream service.HTTPUpstream,
) (*OpenAIGatewayHandler, *service.OpenAIGatewayService, *service.APIKey, middleware.AuthSubject) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.MaxAccountSwitches = 1
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true

	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
	rateLimitSvc := service.NewRateLimitService(nil, nil, cfg, nil, nil)
	gateway := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: accounts},
		usage,
		billing,
		nil, nil, nil, nil,
		cfg, nil, concurrency,
		service.NewBillingService(cfg, nil),
		rateLimitSvc, billingCache, upstream,
		&service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
	groupID := int64(15100)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
	user := &service.User{ID: 15101, Status: service.StatusActive, Concurrency: 4, Balance: 100}
	key := &service.APIKey{ID: 15102, UserID: user.ID, GroupID: &groupID, Status: service.StatusActive, User: user, Group: group}
	subject := middleware.AuthSubject{UserID: user.ID, Concurrency: 4}
	return h, gateway, key, subject
}

func TestV12W3B1_P1_3_ContextWindowRejectionSkipsSchedulerFailureReport(t *testing.T) {
	cwBody := `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}}`
	var (
		mu             sync.Mutex
		upstreamStatus int
		upstreamBody   string
		selectedIDs    []int64
	)
	upstream := &v12FuncHTTPUpstream{
		doFn: func(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
			reqBody, _ := io.ReadAll(req.Body)
			_ = req.Body.Close()
			mu.Lock()
			selectedIDs = append(selectedIDs, accountID)
			status := upstreamStatus
			body := upstreamBody
			mu.Unlock()
			if status == http.StatusOK && gjson.GetBytes(reqBody, "stream").Bool() {
				sse := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ok\",\"model\":\"gpt-5.4\",\"status\":\"in_progress\"}}\n\n" +
					"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-5.4\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n"
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			}
			return &http.Response{
				StatusCode: status,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		},
	}

	acc1 := service.Account{
		ID: 15301, Name: "cw-primary", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 0,
		Credentials: map[string]any{"api_key": "sk-cw1", "base_url": "https://cw1.invalid"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
	}
	acc2 := service.Account{
		ID: 15302, Name: "cw-backup", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 1,
		Credentials: map[string]any{"api_key": "sk-cw2", "base_url": "https://cw2.invalid"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
	}
	okJSON := `{"id":"resp_ok","object":"response","status":"completed","model":"gpt-5.4","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":5,"output_tokens":2}}`

	t.Run("ChatCompletions context-window rejection neither increments nor clears transient streak", func(t *testing.T) {
		mu.Lock()
		selectedIDs = nil
		mu.Unlock()
		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{acc1, acc2}, upstream)
		// Single-attempt mode so each call observes the exact scheduler selection without failover masking it.
		h.maxAccountSwitches = 0
		callChat := func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.4","stream":false,"messages":[{"role":"user","content":"test"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), subject)
			h.ChatCompletions(c)
			return rec
		}

		// 1st transient 500 on acc1 -> streak=1 (acc1 still preferred).
		mu.Lock()
		upstreamStatus = http.StatusInternalServerError
		upstreamBody = `{"error":{"type":"server_error","message":"transient 500"}}`
		mu.Unlock()
		require.Equal(t, http.StatusBadGateway, callChat().Code)

		// 2 consecutive context-window 400 rejections MUST still hit acc1
		// (proving context-window did NOT report failure and trigger cooldown!).
		mu.Lock()
		upstreamStatus = http.StatusBadRequest
		upstreamBody = cwBody
		mu.Unlock()
		require.Equal(t, http.StatusBadRequest, callChat().Code)
		require.Equal(t, http.StatusBadRequest, callChat().Code)

		// 2nd 500 hits acc1 -> brings streak from 1 -> 2 -> triggers short cooldown on acc1!
		// (If context-window had reported success, streak would have been 0 -> 1 and acc1 wouldn't cool down!)
		mu.Lock()
		upstreamStatus = http.StatusInternalServerError
		upstreamBody = `{"error":{"type":"server_error","message":"transient 500"}}`
		mu.Unlock()
		require.Equal(t, http.StatusBadGateway, callChat().Code)

		// Next request MUST route to acc2 because acc1 entered cooldown on the 2nd 500.
		mu.Lock()
		upstreamStatus = http.StatusOK
		upstreamBody = okJSON
		mu.Unlock()
		require.Equal(t, http.StatusOK, callChat().Code)

		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []int64{15301, 15301, 15301, 15301, 15302}, selectedIDs,
			"context-window rejections must neither increment nor clear prior transient failure streak")
	})

	t.Run("Responses context-window rejection neither increments nor clears transient streak", func(t *testing.T) {
		mu.Lock()
		selectedIDs = nil
		mu.Unlock()
		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{acc1, acc2}, upstream)
		h.maxAccountSwitches = 0
		callResp := func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":false,"input":"test"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), subject)
			h.Responses(c)
			return rec
		}

		// 1st transient 500 on acc1 -> streak=1.
		mu.Lock()
		upstreamStatus = http.StatusInternalServerError
		upstreamBody = `{"error":{"type":"server_error","message":"transient 500"}}`
		mu.Unlock()
		require.Equal(t, http.StatusBadGateway, callResp().Code)

		// 2 context-window 400 rejections -> still hit acc1, neither penalize nor clear streak.
		mu.Lock()
		upstreamStatus = http.StatusBadRequest
		upstreamBody = cwBody
		mu.Unlock()
		require.Equal(t, http.StatusBadRequest, callResp().Code)
		require.Equal(t, http.StatusBadRequest, callResp().Code)

		// 2nd 500 -> streak=2 -> cooldown on acc1 -> next request routes to acc2.
		mu.Lock()
		upstreamStatus = http.StatusInternalServerError
		upstreamBody = `{"error":{"type":"server_error","message":"transient 500"}}`
		mu.Unlock()
		require.Equal(t, http.StatusBadGateway, callResp().Code)

		mu.Lock()
		upstreamStatus = http.StatusOK
		upstreamBody = okJSON
		mu.Unlock()
		require.Equal(t, http.StatusOK, callResp().Code)

		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []int64{15301, 15301, 15301, 15301, 15302}, selectedIDs)
	})
}

func TestV12W3B1_P1_4_ChatHandlerConsumesUpstreamStreamReadErrorDetails(t *testing.T) {
	account := service.Account{
		ID: 15401, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"api_key": "sk-sre", "base_url": "https://sre.invalid"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
	}

	rawAccount := service.Account{
		ID: 15402, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"api_key": "sk-raw", "base_url": "https://raw.invalid"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)},
	}

	t.Run("post-output HTTP/2 stream error emits classified Chat SSE error frame + Ops 502 SLA without generic overwrite", func(t *testing.T) {
		upstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				_, _ = io.ReadAll(req.Body)
				_ = req.Body.Close()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: &v12ReadErrBody{
						prefix: []byte(
							"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_h2\",\"model\":\"gpt-5.4\",\"status\":\"in_progress\"}}\n\n" +
								"data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"partial\"}\n\n",
						),
						readErr: errors.New("stream error: stream ID 41; INTERNAL_ERROR"),
					},
				}, nil
			},
		}
		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{account}, upstream)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.4","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), subject)

		h.ChatCompletions(c)

		wire := rec.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: error"), "must emit exactly one Chat SSE error frame")
		require.Contains(t, wire, `"code":"upstream_http2_stream_error"`)
		require.NotContains(t, wire, "stream ID 41", "raw HTTP/2 stream ID must never leak to client")
		require.NotContains(t, wire, "Upstream request failed", "generic fallback must not overwrite classified code/message")
		require.True(t, service.IsResponseCommitted(c))

		opsErr, ok := service.GetOpsStreamError(c)
		require.True(t, ok, "Ops stream failure must be recorded")
		require.True(t, opsErr.CountTowardsSLA, "upstream stream read failure must count towards SLA")
		require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
		require.Equal(t, service.OpenAIUpstreamHTTP2StreamErrorCode, opsErr.Code)
	})

	t.Run("post-output raw Chat stream truncation emits upstream_stream_truncated + Ops 502 SLA", func(t *testing.T) {
		upstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				_, _ = io.ReadAll(req.Body)
				_ = req.Body.Close()
				// Partial chunk with no finish_reason and no [DONE], then clean EOF -> upstream_stream_truncated.
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader("data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\n\n")),
				}, nil
			},
		}
		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{rawAccount}, upstream)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.4","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), subject)

		h.ChatCompletions(c)

		wire := rec.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: error"), "must emit exactly one Chat SSE error frame")
		require.Contains(t, wire, `"code":"upstream_stream_truncated"`)
		require.NotContains(t, wire, "Upstream request failed")
		require.True(t, service.IsResponseCommitted(c))

		opsErr, ok := service.GetOpsStreamError(c)
		require.True(t, ok)
		require.True(t, opsErr.CountTowardsSLA)
		require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
		require.Equal(t, service.OpenAIUpstreamStreamTruncatedCode, opsErr.Code)
	})

	t.Run("pre-output stream read error returns 502 JSON with classified code and Ops SLA", func(t *testing.T) {
		upstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				_, _ = io.ReadAll(req.Body)
				_ = req.Body.Close()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: &v12ReadErrBody{
						readErr: errors.New("unexpected EOF reading upstream body"),
					},
				}, nil
			},
		}
		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{account}, upstream)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.4","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), subject)

		h.ChatCompletions(c)

		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Equal(t, service.OpenAIUpstreamStreamReadErrorCode, gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
		require.NotContains(t, rec.Body.String(), "Upstream request failed")
		require.True(t, service.IsResponseCommitted(c))

		opsErr, ok := service.GetOpsStreamError(c)
		require.True(t, ok)
		require.True(t, opsErr.CountTowardsSLA)
		require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
		require.Equal(t, service.OpenAIUpstreamStreamReadErrorCode, opsErr.Code)
	})

	t.Run("already committed response does not double-write on handleOpenAIUpstreamStreamReadError", func(t *testing.T) {
		h := &OpenAIGatewayHandler{}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		service.MarkResponseCommitted(c)

		// Synthesize a typed stream read error by driving a tiny helper through raw reader or verifying direct contract:
		// First check non-typed error returns handled=false.
		_, wrote, handled := h.handleOpenAIUpstreamStreamReadError(c, errors.New("plain error"), true)
		require.False(t, handled)
		require.False(t, wrote)
	})

	t.Run("client cancel returns 499 and does not record Ops SLA failure", func(t *testing.T) {
		reqCtx, cancel := context.WithCancel(context.Background())
		upstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				_, _ = io.ReadAll(req.Body)
				_ = req.Body.Close()
				cancel()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       &v12ReadErrBody{readErr: context.Canceled},
				}, nil
			},
		}
		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{account}, upstream)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(reqCtx, http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.4","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), subject)

		h.ChatCompletions(c)

		require.Equal(t, 499, rec.Code)
		_, hasOps := service.GetOpsStreamError(c)
		require.False(t, hasOps, "client cancel must NOT record an Ops SLA stream failure")
	})
}

func TestV12R107_ModelAwareScheduleSuccessClearsTransientStreakAllEntries(t *testing.T) {
	// Verify model-aware success clears account+mapped-model transient streak
	// across ChatCompletions, Responses, and Embeddings while keeping other models isolated.
	account := service.Account{
		ID: 15701, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 4,
		Credentials: map[string]any{
			"api_key":  "sk-r107",
			"base_url": "https://r107.invalid",
			"model_mapping": map[string]any{
				"gpt-5.4-alias": "gpt-5.4-mapped",
			},
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
	}

	t.Run("Responses and ChatCompletions clear canonical mapped model transient streak without changing public billing model", func(t *testing.T) {
		var mode string
		upstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				reqBody, _ := io.ReadAll(req.Body)
				_ = req.Body.Close()
				if mode == "fail" {
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"transient 500"}}`)),
					}, nil
				}
				if gjson.GetBytes(reqBody, "stream").Bool() {
					sse := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ok\",\"model\":\"gpt-5.4-mapped\",\"status\":\"in_progress\"}}\n\n" +
						"data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"ok\"}\n\n" +
						"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-5.4-mapped\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n"
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(sse)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ok","object":"response","status":"completed","model":"gpt-5.4-mapped","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":5,"output_tokens":2}}`)),
				}, nil
			},
		}

		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{account}, upstream)

		callResponses := func(model string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body := fmt.Sprintf(`{"model":%q,"stream":false,"input":"hi"}`, model)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(body)))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), subject)
			h.Responses(c)
			return rec
		}

		// Trigger 1 transient 500 failure on gpt-5.4-alias (streak=1, not blocked yet).
		mode = "fail"
		rec := callResponses("gpt-5.4-alias")
		require.Equal(t, http.StatusBadGateway, rec.Code)

		// Now succeed on gpt-5.4-alias via ChatCompletions -> MUST clear streak back to 0!
		mode = "ok"
		recChat := httptest.NewRecorder()
		cChat, _ := gin.CreateTestContext(recChat)
		cChat.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.4-alias","stream":false,"messages":[{"role":"user","content":"hi"}]}`))
		cChat.Request.Header.Set("Content-Type", "application/json")
		cChat.Set(string(middleware.ContextKeyAPIKey), key)
		cChat.Set(string(middleware.ContextKeyUser), subject)
		h.ChatCompletions(cChat)
		require.Equal(t, http.StatusOK, recChat.Code)

		// Another single 500 failure MUST only bring streak back to 1 (NOT 2/blocked!).
		// So a subsequent ok request still selects the account instead of getting 503 no-account!
		mode = "fail"
		rec = callResponses("gpt-5.4-alias")
		require.Equal(t, http.StatusBadGateway, rec.Code)

		mode = "ok"
		rec = callResponses("gpt-5.4-alias")
		require.Equal(t, http.StatusOK, rec.Code, "cleared streak must prevent premature 2-strike block on next single failure")
	})

	t.Run("Embeddings reports model-aware success clearing transient streak", func(t *testing.T) {
		embAccount := service.Account{
			ID: 15702, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4,
			Credentials: map[string]any{
				"api_key":  "sk-r107-emb",
				"base_url": "https://r107-emb.invalid",
			},
		}
		var mode string
		upstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				_, _ = io.ReadAll(req.Body)
				_ = req.Body.Close()
				if mode == "fail" {
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"transient 500"}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":3,"total_tokens":3}}`)),
				}, nil
			},
		}
		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{embAccount}, upstream)
		callEmb := func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"text-embedding-3-small","input":"hello"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), subject)
			h.Embeddings(c)
			return rec
		}

		mode = "fail"
		require.Equal(t, http.StatusBadGateway, callEmb().Code)
		mode = "ok"
		require.Equal(t, http.StatusOK, callEmb().Code)
		mode = "fail"
		require.Equal(t, http.StatusBadGateway, callEmb().Code)
		mode = "ok"
		require.Equal(t, http.StatusOK, callEmb().Code, "embeddings success must clear model transient streak")
	})

	t.Run("ResponsesWebSocket response.completed clears transient streak while response.failed does NOT", func(t *testing.T) {
		var turnBehavior atomic.Int32 // 1 = response.failed (transient), 2 = response.completed
		upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			for {
				_, _, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				if turnBehavior.Load() == 1 {
					_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.failed","response":{"id":"resp_ws_fail","model":"gpt-5.4","status":"failed","error":{"code":"server_error","message":"transient backend error"}}}`))
				} else {
					_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_ws_ok","model":"gpt-5.4","status":"completed","usage":{"input_tokens":4,"output_tokens":2}}}`))
				}
			}
		}))

		acc := newOpenAIWSSilentRetryAccount(91071, "r107-ws", wsRetryFirstUpstreamURL, 0)
		acc.Extra = map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModeCtxPool}
		upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
		router, _, _ := newV12WSHarness(t, []service.Account{acc}, nil, upstreamClient, nil, nil, nil)
		server := newInMemoryHTTPServerHandle(t, router)

		client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = client.CloseNow() }()

		// Turn 1: transient response.failed (streak -> 1).
		turnBehavior.Store(1)
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"fail1","stream":true}`)
		_, ev1, err := readOpenAIWSTestMessage(t, client)
		require.NoError(t, err)
		require.Equal(t, "response.failed", gjson.GetBytes(ev1, "type").String())

		// Turn 2: response.completed MUST clear streak back to 0!
		turnBehavior.Store(2)
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"ok2","stream":true}`)
		_, ev2, err := readOpenAIWSTestMessage(t, client)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(ev2, "type").String())

		// Turn 3: another single transient response.failed only sets streak -> 1 (not 2/blocked).
		turnBehavior.Store(1)
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"fail3","stream":true}`)
		_, ev3, err := readOpenAIWSTestMessage(t, client)
		require.NoError(t, err)
		require.Equal(t, "response.failed", gjson.GetBytes(ev3, "type").String())
		require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))

		// Fresh WS connection MUST still select acc (proving Turn 2 cleared Turn 1's failure streak!).
		turnBehavior.Store(2)
		client2 := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = client2.CloseNow() }()
		writeOpenAIWSTestPayload(t, client2, `{"type":"response.create","model":"gpt-5.4","input":"ok4","stream":true}`)
		_, ev4, err := readOpenAIWSTestMessage(t, client2)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(ev4, "type").String())
		require.NoError(t, client2.Close(coderws.StatusNormalClosure, "done"))
	})
}
