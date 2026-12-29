package handler

import (
	"bytes"
	"context"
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
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// ---------------------------------------------------------------------------
// P1-4: Lease loss outside normal WS relay (e.g. user slot acquire / HTTP bridge)
// sends bounded response.failed via clientLifecycleCtx before single 1013 close,
// with zero scheduler failure penalty.
// ---------------------------------------------------------------------------

func TestV12Fix_P1_4_HandlerLeaseLossDuringUserSlotAcquireSendsFailedAnd1013ZeroPenalty(t *testing.T) {
	t.Cleanup(service.SetWSIngressLeaseTimingForTest(200*time.Millisecond, 20*time.Millisecond, 500*time.Millisecond))

	var enteredUserSlot atomic.Bool
	leaseCache := &v12IngressLeaseMockCache{
		v12RetrySlotCache: v12RetrySlotCache{
			concurrencyCacheMock: concurrencyCacheMock{
				acquireUserSlotFn: func(ctx context.Context, _ int64, _ int, _ string) (bool, error) {
					enteredUserSlot.Store(true)
					// Block until the real lease renewal goroutine cancels leaseCtx with ErrOpenAIWSIngressLeaseLost,
					// returning plain context.Canceled while r.Context() (clientLifecycleCtx) remains LIVE.
					<-ctx.Done()
					return false, ctx.Err()
				},
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			},
		},
		refreshLeaseFn: func(int64, string) (bool, error) {
			if enteredUserSlot.Load() {
				// Simulate Redis lease eviction / expiry during user slot wait.
				return false, nil
			}
			return true, nil
		},
	}

	acc := newOpenAIWSSilentRetryAccount(94001, "p14-acc", wsRetryFirstUpstreamURL, 0)
	router, gatewaySvc, _ := newV12WSHarness(t, []service.Account{acc}, leaseCache, nil, nil, nil, func(cfg *config.Config) {
		cfg.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey = 4
	})

	handlerDone := make(chan struct{})
	server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		router.ServeHTTP(w, r)
	}))

	client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer func() { _ = client.CloseNow() }()
	writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"lease loss during user slot","stream":true}`)

	// Because clientLifecycleCtx (r.Context()) stays live when leaseCtx loses its lease,
	// the handler MUST send a bounded terminal response.failed frame BEFORE closing with 1013.
	readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sawFailed := false
	for {
		_, data, err := client.Read(readCtx)
		if err != nil {
			var closeErr coderws.CloseError
			require.ErrorAs(t, err, &closeErr)
			require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
			require.Contains(t, closeErr.Reason, "lease lost")
			break
		}
		require.Equal(t, "response.failed", gjson.GetBytes(data, "type").String())
		sawFailed = true
	}
	require.True(t, sawFailed, "client must receive bounded response.failed event before 1013 close")

	select {
	case <-handlerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not exit")
	}

	snap := gatewaySvc.SnapshotOpenAIAccountSchedulerMetrics()
	require.Equal(t, int64(0), snap.AccountSwitchTotal, "lease loss must never trigger account switch")
}

// ---------------------------------------------------------------------------
// P1-5 + P1-10 + P2-3: Native ctx_pool Turn 2 model switch + pre-output failure
// switches silently to Account B with Account B's own mapping (NOT Account A's)
// and attributes Account A's scheduler failure to Turn 2's model!
// ---------------------------------------------------------------------------

func TestV12Fix_P1_5_P1_10_P2_3_NativeTurn2FailoverDistinctMappingsAndAttemptDescriptor(t *testing.T) {
	var (
		mu             sync.Mutex
		accAReceived   []string
		accBReceived   []string
		accATurnsCount atomic.Int32
	)

	upstreamA := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			mu.Lock()
			accAReceived = append(accAReceived, string(data))
			mu.Unlock()
			turn := accATurnsCount.Add(1)
			if turn == 1 {
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"call_t1","name":"search","arguments":"{}"}}`))
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_a_t1","model":"gpt-5.4-acct-a","status":"completed","usage":{"input_tokens":10,"output_tokens":4}}}`))
				continue
			}
			// Turn 2 fails pre-output on Account A!
			_ = conn.Close(coderws.StatusInternalError, "acc-a turn2 failure")
			_ = conn.CloseNow()
			return
		}
	}))

	upstreamB := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			mu.Lock()
			accBReceived = append(accBReceived, string(data))
			mu.Unlock()
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_b_t2","model":"gpt-5.5-acct-b","status":"completed","usage":{"input_tokens":20,"output_tokens":8}}}`))
		}
	}))

	accA := newOpenAIWSSilentRetryAccount(95001, "acc-a", wsRetryFirstUpstreamURL, 1)
	accA.Credentials["model_mapping"] = map[string]any{
		"gpt-5.4-pub": "gpt-5.4-acct-a",
		"gpt-5.5-pub": "gpt-5.5-acct-a",
	}
	accA.Extra = map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModeCtxPool}

	accB := newOpenAIWSSilentRetryAccount(95002, "acc-b", wsRetrySecondUpstreamURL, 2)
	accB.Credentials["model_mapping"] = map[string]any{
		"gpt-5.4-pub": "gpt-5.4-acct-b",
		"gpt-5.5-pub": "gpt-5.5-acct-b",
	}
	accB.Extra = map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModeCtxPool}

	upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstreamA, upstreamB)
	router, _, _ := newV12WSHarness(t, []service.Account{accA, accB}, nil, upstreamClient, nil, nil, nil)
	server := newInMemoryHTTPServerHandle(t, router)

	client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer func() { _ = client.CloseNow() }()

	// Turn 1 uses public model gpt-5.4-pub -> routed to Account A as gpt-5.4-acct-a.
	writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4-pub","input":[{"type":"input_text","text":"turn1"}],"stream":true}`)
	for {
		_, ev, err := readOpenAIWSTestMessage(t, client)
		require.NoError(t, err)
		if gjson.GetBytes(ev, "type").String() == "response.completed" {
			require.Equal(t, "gpt-5.4-pub", gjson.GetBytes(ev, "response.model").String())
			break
		}
	}

	// Turn 2 switches to public model gpt-5.5-pub with previous_response_id + function_call_output.
	// Account A fails pre-output -> handler switches silently to Account B!
	writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.5-pub","previous_response_id":"resp_a_t1","input":[{"type":"function_call_output","call_id":"call_t1","output":"ok"}],"stream":true}`)
	_, ev2, err := readOpenAIWSTestMessage(t, client)
	require.NoError(t, err, "Turn 2 must succeed transparently on Account B after Account A fails pre-output")
	require.Equal(t, "response.completed", gjson.GetBytes(ev2, "type").String())
	require.Equal(t, "resp_b_t2", gjson.GetBytes(ev2, "response.id").String())
	require.Equal(t, "gpt-5.5-pub", gjson.GetBytes(ev2, "response.model").String(), "response model must be restored to client-requested gpt-5.5-pub")

	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))

	mu.Lock()
	defer mu.Unlock()
	require.GreaterOrEqual(t, len(accAReceived), 2, "Account A should receive Turn 1 and failing Turn 2")
	require.Equal(t, "gpt-5.4-acct-a", gjson.Get(accAReceived[0], "model").String())
	require.Equal(t, "gpt-5.5-acct-a", gjson.Get(accAReceived[1], "model").String())

	require.Len(t, accBReceived, 1, "Account B must receive replayed Turn 2 exactly once")
	require.Equal(t, "gpt-5.5-acct-b", gjson.Get(accBReceived[0], "model").String(),
		"Account B MUST resolve its own mapping from restored client-requested gpt-5.5-pub (NOT gpt-5.5-acct-a)")
	require.False(t, gjson.Get(accBReceived[0], "previous_response_id").Exists(), "stale previous_response_id must be stripped for Account B")
	require.Len(t, gjson.Get(accBReceived[0], "input").Array(), 3, "Account B must receive complete replayed history")
}

// ---------------------------------------------------------------------------
// P1-7: Handler proxy-sensitive logs sanitize raw error & peer close_reason
// ---------------------------------------------------------------------------

func TestV12Fix_P1_7_HandlerRedactsProxyErrorAndPeerCloseReason(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	obsLogger := zap.New(core)

	proxyID := int64(778)
	upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, _, _ = conn.Read(r.Context())
		// Peer-supplied close_reason tries to echo credentials/URLs/tokens.
		_ = conn.Close(coderws.StatusInternalError, "err http://alice:top-secret-pw@proxy.corp:8080/p?api_key=sk-leak9999999999")
		_ = conn.CloseNow()
	}))

	acc := newOpenAIWSSilentRetryAccount(94399, "p17-acc", wsRetryFirstUpstreamURL, 0)
	acc.ProxyID = &proxyID
	acc.Proxy = &service.Proxy{
		ID:       proxyID,
		Protocol: "http",
		Name:     "clean-proxy",
		Host:     "10.20.30.40",
		Port:     8080,
		Username: "alice",
		Password: "top-secret-pw",
	}

	upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
	router, _, _ := newV12WSHarness(t, []service.Account{acc}, nil, upstreamClient, nil, obsLogger, nil)

	handlerDone := make(chan struct{})
	server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		router.ServeHTTP(w, r)
	}))

	client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer func() { _ = client.CloseNow() }()
	writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"trigger secret close","stream":true}`)

	readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, _ = client.Read(readCtx)
	select {
	case <-handlerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not finish")
	}

	entries := logs.FilterMessage("openai.websocket_proxy_failed").All()
	require.NotEmpty(t, entries)
	for _, entry := range logs.All() {
		serialized := fmt.Sprintf("%s %v", entry.Message, entry.ContextMap())
		require.NotContains(t, serialized, "top-secret-pw", "proxy password must never leak into logs")
		require.NotContains(t, serialized, "sk-leak9999999999", "API key in close_reason must never leak into logs")
		require.NotContains(t, serialized, "proxy.corp:8080", "raw proxy URL in close_reason/error must be stripped")
	}
}

// ---------------------------------------------------------------------------
// P1-6 + P2-1 + P2-4: Handler scheduling outcomes:
// - Chained mapping A->B->C clears only B when A succeeds
// - Images deterministic client 4xx is NEUTRAL (neither success nor failure)
// - Images billable partial failure (err != nil with ImageCount > 0) is NEUTRAL
// ---------------------------------------------------------------------------

func TestV12Fix_P1_6_P2_1_P2_4_HandlerSchedulerOutcomesAndChainedMapping(t *testing.T) {
	t.Run("chained model mapping A->B and B->C clears only B on A success", func(t *testing.T) {
		account := service.Account{
			ID: 96101, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4,
			Credentials: map[string]any{
				"api_key":  "sk-chain",
				"base_url": "https://chain.invalid",
				"model_mapping": map[string]any{
					"model-a": "model-b",
					"model-b": "model-c",
				},
			},
			Extra: map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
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
					Body:       io.NopCloser(strings.NewReader(`{"id":"resp_chain","object":"response","status":"completed","model":"model-b","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":4,"output_tokens":2}}`)),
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

		// Block model-b (2 strikes on canonical key model-c) and put 1 strike on model-a (canonical key model-b).
		mode = "fail"
		require.Equal(t, http.StatusBadGateway, callResponses("model-b").Code)
		require.Equal(t, http.StatusBadGateway, callResponses("model-b").Code)
		require.Equal(t, http.StatusBadGateway, callResponses("model-a").Code)

		// Succeed on model-a -> MUST clear ONLY model-a's key (model-b), NOT model-b's key (model-c)!
		mode = "ok"
		require.Equal(t, http.StatusOK, callResponses("model-a").Code)

		// model-b must STILL be blocked (503 no available accounts)!
		require.Equal(t, http.StatusServiceUnavailable, callResponses("model-b").Code,
			"success on model-a must NOT double-canonicalize model-b -> model-c and clear model-c's block")
	})

	t.Run("images deterministic client 4xx does NOT clear existing transient streak", func(t *testing.T) {
		account := service.Account{
			ID: 96102, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4,
			Credentials: map[string]any{
				"api_key":  "sk-img",
				"base_url": "https://img.invalid",
			},
		}
		var mode string
		upstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				_, _ = io.ReadAll(req.Body)
				_ = req.Body.Close()
				switch mode {
				case "500":
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"transient 500"}}`)),
					}, nil
				case "400":
					return &http.Response{
						StatusCode: http.StatusBadRequest,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","code":"moderation_blocked","message":"safety rejected"}}`)),
					}, nil
				default:
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"created":1,"data":[{"b64_json":"iVBORw0KGgo="}]}`)),
					}, nil
				}
			},
		}
		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{account}, upstream)
		// Enable image generation permission on the group.
		key.Group.AllowImageGeneration = true

		callImages := func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-1","prompt":"a cat"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), subject)
			h.Images(c)
			return rec
		}

		// Strike 1: transient 500 (streak = 1).
		mode = "500"
		require.Equal(t, http.StatusBadGateway, callImages().Code)

		// Deterministic client 400 rejection: MUST be neutral (neither clear streak to 0 nor increment to 2).
		mode = "400"
		require.Equal(t, http.StatusBadRequest, callImages().Code)

		// Strike 2: second transient 500 MUST now reach streak = 2 and block the account!
		// (If 400 had falsely reported success=true, streak would have been reset to 0 and this would only be strike 1!)
		mode = "500"
		require.Equal(t, http.StatusBadGateway, callImages().Code)

		mode = "ok"
		require.Equal(t, http.StatusServiceUnavailable, callImages().Code,
			"deterministic client 4xx must be neutral and must NOT reset transient failure streak")
	})

	t.Run("streamed Responses client disconnect or truncated SSE does NOT clear transient failure streak", func(t *testing.T) {
		account := service.Account{
			ID: 96103, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4,
			Credentials: map[string]any{
				"api_key":  "sk-stream",
				"base_url": "https://stream.invalid",
			},
			Extra: map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
		}
		var mode string
		upstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				_, _ = io.ReadAll(req.Body)
				_ = req.Body.Close()
				switch mode {
				case "500":
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"transient 500"}}`)),
					}, nil
				case "truncated_sse":
					// Stream flushes partial output (200 OK) then ends without response.completed / response.done.
					sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_trunc\",\"model\":\"gpt-5.4\"}}\n\n" +
						"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(sse)),
					}, nil
				default:
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ok","object":"response","status":"completed","model":"gpt-5.4","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
					}, nil
				}
			},
		}
		h, _, key, subject := newV12HTTPHandlerHarness(t, []service.Account{account}, upstream)
		callResponses := func(stream bool) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body := fmt.Sprintf(`{"model":"gpt-5.4","stream":%v,"input":"hi"}`, stream)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(body)))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), subject)
			h.Responses(c)
			return rec
		}

		// Strike 1: transient 500 (streak = 1).
		mode = "500"
		require.Equal(t, http.StatusBadGateway, callResponses(false).Code)

		// Truncated SSE with no positive terminal event must NOT clear failure streak!
		mode = "truncated_sse"
		require.Equal(t, http.StatusOK, callResponses(true).Code)

		// Strike 2: second transient 500 reaches streak = 2 and blocks account!
		mode = "500"
		require.Equal(t, http.StatusBadGateway, callResponses(false).Code)

		mode = "ok"
		require.Equal(t, http.StatusServiceUnavailable, callResponses(false).Code,
			"streamed response without positive terminal completion must NOT clear transient failure streak")
	})
}

// ---------------------------------------------------------------------------
// P2-8: Handler client cancellation exemption strictly matches genuine 1000
// or canceled clientLifecycleCtx (NOT 1001 StatusGoingAway)
// ---------------------------------------------------------------------------

func TestV12Fix_P2_8_HandlerClientCancellationExemptionExact(t *testing.T) {
	liveCtx := context.Background()
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	goingAway := coderws.CloseError{Code: coderws.StatusGoingAway, Reason: "navigating"}
	normalClose := coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "bye"}

	require.False(t, isOpenAIWSClientCancellation(liveCtx, goingAway),
		"1001 StatusGoingAway with live clientLifecycleCtx must NOT receive normal-cancellation exemption")
	require.True(t, isOpenAIWSClientCancellation(liveCtx, normalClose),
		"genuine client 1000 StatusNormalClosure must receive normal-cancellation exemption")
	require.True(t, isOpenAIWSClientCancellation(canceledCtx, context.Canceled),
		"actual canceled clientLifecycleCtx must receive normal-cancellation exemption")
}
