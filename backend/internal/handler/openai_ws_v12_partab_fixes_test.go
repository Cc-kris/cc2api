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

// ---------------------------------------------------------------------------
// Polish #1: Control-plane aborts in HTTP fallback, selection fallback, and
// nil-error capacity rejection branches
// ---------------------------------------------------------------------------

type polish1SelectionLeaseLossRepo struct {
	openAIWSSilentRetryAccountRepoStub
	calls atomic.Int32
}

func (r *polish1SelectionLeaseLossRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]service.Account, error) {
	if r.calls.Add(1) == 1 {
		return nil, fmt.Errorf("selection interrupted: %w", service.ErrOpenAIWSIngressLeaseLost)
	}
	return r.openAIWSSilentRetryAccountRepoStub.ListSchedulableByGroupIDAndPlatform(ctx, groupID, platform)
}

func (r *polish1SelectionLeaseLossRepo) ListSchedulableByPlatform(ctx context.Context, platform string) ([]service.Account, error) {
	if r.calls.Add(1) == 1 {
		return nil, fmt.Errorf("selection interrupted: %w", service.ErrOpenAIWSIngressLeaseLost)
	}
	return r.openAIWSSilentRetryAccountRepoStub.ListSchedulableByPlatform(ctx, platform)
}

func TestV12Fix_Polish1_ControlAbortInHTTPFallbackSelectionAndCapacityRejection(t *testing.T) {
	t.Run("image_http_fallback_lease_loss_emits_single_failed_event_and_1013_not_1011", func(t *testing.T) {
		t.Cleanup(service.SetWSIngressLeaseTimingForTest(200*time.Millisecond, 20*time.Millisecond, 500*time.Millisecond))

		var inHTTPForward atomic.Bool
		leaseCache := &v12IngressLeaseMockCache{
			v12RetrySlotCache: v12RetrySlotCache{
				concurrencyCacheMock: concurrencyCacheMock{
					acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
					acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				},
			},
			refreshLeaseFn: func(int64, string) (bool, error) {
				if inHTTPForward.Load() {
					return false, nil
				}
				return true, nil
			},
		}

		// Force HTTP upstream during image fallback: wait for lease loss then return
		// an HTTP 500 JSON error body so the old code would have relayed an error
		// event AND/OR turned lease loss into 1011 or written a duplicate terminal event.
		httpUpstream := &v12FuncHTTPUpstream{
			doFn: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				inHTTPForward.Store(true)
				<-req.Context().Done()
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"upstream 500 after lease loss"}}`)),
				}, nil
			},
		}

		acc := newOpenAIWSSilentRetryAccount(97101, "polish1-img-acc", wsRetryFirstUpstreamURL, 0)
		acc.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)}

		cfg := &config.Config{}
		cfg.RunMode = config.RunModeSimple
		cfg.Default.RateMultiplier = 1
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey = 4
		cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		concurrency := service.NewConcurrencyService(leaseCache)
		billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billingCacheSvc.Stop)
		rateLimitSvc := service.NewRateLimitService(nil, nil, cfg, nil, nil)
		gatewaySvc := service.NewOpenAIGatewayService(
			&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{acc}},
			nil, nil, nil, nil, nil, nil, cfg, nil, concurrency,
			service.NewBillingService(cfg, nil), rateLimitSvc, billingCacheSvc, httpUpstream,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gatewaySvc, concurrency, billingCacheSvc, &service.APIKeyService{}, nil, nil, nil, cfg)
		groupID := int64(4401)
		apiKey := &service.APIKey{
			ID: 2901, UserID: 2902, GroupID: &groupID, Status: service.StatusActive,
			Group: &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1, AllowImageGeneration: true},
			User:  &service.User{ID: 2902, Status: service.StatusActive, Concurrency: 4, Balance: 100},
		}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 4})
			c.Next()
		})
		router.GET("/openai/v1/responses", h.ResponsesWebSocket)

		handlerDone := make(chan struct{})
		server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			router.ServeHTTP(w, r)
		}))

		client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = client.CloseNow() }()
		// Explicit image_generation tool triggers ordinaryNativeImage -> image HTTP fallback.
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"draw a star","tools":[{"type":"image_generation"}],"stream":true}`)

		readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		failedCount := 0
		for {
			_, data, err := client.Read(readCtx)
			if err != nil {
				var closeErr coderws.CloseError
				require.ErrorAs(t, err, &closeErr)
				require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code, "image HTTP fallback lease loss must close with 1013, never 1011")
				require.Contains(t, closeErr.Reason, "lease lost")
				break
			}
			require.Equal(t, "response.failed", gjson.GetBytes(data, "type").String())
			failedCount++
		}
		require.Equal(t, 1, failedCount, "must emit exactly ONE bounded response.failed event (single close/terminal owner)")

		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not exit")
		}
		snap := gatewaySvc.SnapshotOpenAIAccountSchedulerMetrics()
		require.Equal(t, int64(0), snap.AccountSwitchTotal)
	})

	t.Run("http_fallback_helper_checks_error_only_lease_loss_before_relaying_error_body", func(t *testing.T) {
		httpUpstream := &v12FuncHTTPUpstream{
			doFn: func(*http.Request, string, int64, int) (*http.Response, error) {
				return nil, fmt.Errorf("upstream aborted: %w", service.ErrOpenAIWSIngressLeaseLost)
			},
		}
		acc := newOpenAIWSSilentRetryAccount(97102, "polish1-direct-fb", wsRetryFirstUpstreamURL, 0)
		acc.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)}
		h, _, key, _ := newV12HTTPHandlerHarness(t, []service.Account{acc}, httpUpstream)

		serverDone := make(chan openAIWSHTTPFallbackResult, 1)
		srv := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = r
			fb := h.tryFallbackOpenAIWebSocketIngressToHTTP(
				r.Context(), c, conn, zap.NewNop(), key, &acc, "gpt-5.4",
				[]byte(`{"type":"response.create","model":"gpt-5.4","input":"hi","stream":false}`),
				service.ChannelMappingResult{},
			)
			serverDone <- fb
			_ = conn.Close(coderws.StatusTryAgainLater, "owner-close")
		}))

		client := dialOpenAIWSTestClientWithHTTP(t, srv.URL, srv.Client)
		defer func() { _ = client.CloseNow() }()

		readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _, err := client.Read(readCtx)
		var closeErr coderws.CloseError
		require.ErrorAs(t, err, &closeErr)
		require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code, "helper must NOT relay error body frame before returning control abort")

		fb := <-serverDone
		require.False(t, fb.handled)
		require.False(t, fb.terminalWritten)
		require.True(t, service.IsOpenAIWSIngressLeaseLost(context.Background(), fb.abortErr), "helper must propagate error-only lease loss")
	})

	t.Run("selection_error_only_lease_loss_aborts_before_transport_agnostic_retry", func(t *testing.T) {
		acc := newOpenAIWSSilentRetryAccount(97103, "polish1-sel-acc", wsRetryFirstUpstreamURL, 0)
		repo := &polish1SelectionLeaseLossRepo{
			openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{acc}},
		}
		cfg := &config.Config{}
		cfg.RunMode = config.RunModeSimple
		cfg.Default.RateMultiplier = 1
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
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
		gatewaySvc := service.NewOpenAIGatewayService(
			repo, nil, nil, nil, nil, nil, nil, cfg, nil, concurrency,
			service.NewBillingService(cfg, nil), service.NewRateLimitService(nil, nil, cfg, nil, nil),
			billingCacheSvc, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gatewaySvc, concurrency, billingCacheSvc, &service.APIKeyService{}, nil, nil, nil, cfg)
		groupID := int64(4401)
		apiKey := &service.APIKey{
			ID: 2901, UserID: 2902, GroupID: &groupID, Status: service.StatusActive,
			Group: &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1},
			User:  &service.User{ID: 2902, Status: service.StatusActive, Concurrency: 4, Balance: 100},
		}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 4})
			c.Next()
		})
		router.GET("/openai/v1/responses", h.ResponsesWebSocket)

		handlerDone := make(chan struct{})
		server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			router.ServeHTTP(w, r)
		}))

		client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = client.CloseNow() }()
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"selection abort","stream":true}`)

		readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		failedCount := 0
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
			failedCount++
		}
		require.Equal(t, 1, failedCount)
		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not exit")
		}
		require.Equal(t, int32(1), repo.calls.Load(), "selection must abort immediately without retrying transport-agnostic selection")
	})

	t.Run("nil_error_capacity_rejection_after_lease_loss_classifies_as_lease_loss_and_releases_slots", func(t *testing.T) {
		t.Cleanup(service.SetWSIngressLeaseTimingForTest(200*time.Millisecond, 20*time.Millisecond, 500*time.Millisecond))

		var enteredUserSlot atomic.Bool
		leaseCache := &v12IngressLeaseMockCache{
			v12RetrySlotCache: v12RetrySlotCache{
				concurrencyCacheMock: concurrencyCacheMock{
					acquireUserSlotFn: func(ctx context.Context, _ int64, _ int, _ string) (bool, error) {
						enteredUserSlot.Store(true)
						<-ctx.Done()
						// Return nil-error capacity rejection after lease loss!
						return false, nil
					},
					acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				},
			},
			refreshLeaseFn: func(int64, string) (bool, error) {
				if enteredUserSlot.Load() {
					return false, nil
				}
				return true, nil
			},
		}

		acc := newOpenAIWSSilentRetryAccount(97104, "polish1-cap-acc", wsRetryFirstUpstreamURL, 0)
		router, _, _ := newV12WSHarness(t, []service.Account{acc}, leaseCache, nil, nil, nil, func(cfg *config.Config) {
			cfg.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey = 4
		})

		handlerDone := make(chan struct{})
		server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			router.ServeHTTP(w, r)
		}))

		client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = client.CloseNow() }()
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"nil-err cap","stream":true}`)

		readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		failedCount := 0
		for {
			_, data, err := client.Read(readCtx)
			if err != nil {
				var closeErr coderws.CloseError
				require.ErrorAs(t, err, &closeErr)
				require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
				require.Contains(t, closeErr.Reason, "lease lost", "nil-error capacity rejection during lease loss must not report generic busy")
				break
			}
			require.Equal(t, "response.failed", gjson.GetBytes(data, "type").String())
			failedCount++
		}
		require.Equal(t, 1, failedCount)
		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not exit")
		}

		// Also verify account-slot acquisition observing lease loss releases the newly acquired slot.
		var enteredAccSlot atomic.Bool
		var releasedAccSlot atomic.Int32
		leaseCache2 := &v12IngressLeaseMockCache{
			v12RetrySlotCache: v12RetrySlotCache{
				concurrencyCacheMock: concurrencyCacheMock{
					acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
					acquireAccountSlotFn: func(ctx context.Context, _ int64, _ int, _ string) (bool, error) {
						enteredAccSlot.Store(true)
						<-ctx.Done()
						return true, nil
					},
				},
			},
			refreshLeaseFn: func(int64, string) (bool, error) {
				if enteredAccSlot.Load() {
					return false, nil
				}
				return true, nil
			},
		}
		leaseCache2.v12RetrySlotCache.onReleaseAccount = func(context.Context, int64, string) error {
			releasedAccSlot.Add(1)
			return nil
		}

		acc2 := newOpenAIWSSilentRetryAccount(97105, "polish1-cap-acc2", wsRetryFirstUpstreamURL, 0)
		router2, _, _ := newV12WSHarness(t, []service.Account{acc2}, leaseCache2, nil, nil, nil, func(cfg *config.Config) {
			cfg.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey = 4
		})
		handlerDone2 := make(chan struct{})
		server2 := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone2)
			router2.ServeHTTP(w, r)
		}))
		client2 := dialOpenAIWSTestClientWithHTTP(t, server2.URL, server2.Client)
		defer func() { _ = client2.CloseNow() }()
		writeOpenAIWSTestPayload(t, client2, `{"type":"response.create","model":"gpt-5.4","input":"acc-slot release on abort","stream":true}`)

		readCtx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel2()
		for {
			_, _, err := client2.Read(readCtx2)
			if err != nil {
				var closeErr coderws.CloseError
				require.ErrorAs(t, err, &closeErr)
				require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
				require.Contains(t, closeErr.Reason, "lease lost")
				break
			}
		}
		select {
		case <-handlerDone2:
		case <-time.After(3 * time.Second):
			t.Fatal("handler 2 did not exit")
		}
		require.GreaterOrEqual(t, releasedAccSlot.Load(), int32(1), "newly acquired account slot must be released on lease-loss abort")
	})
}

// ---------------------------------------------------------------------------
// Polish #2: Billable partial-turn proxy error sanitization & unsafe proxy name
// scrubbing in free text
// ---------------------------------------------------------------------------

func TestV12Fix_Polish2_PartialTurnAndUnsafeProxyNameRedaction(t *testing.T) {
	t.Run("unsafe_proxy_name_scrubbed_from_error_and_ws_close_reason_free_text", func(t *testing.T) {
		unsafeName := "edge-gw-corp auth=secretNameCred99"
		accUnsafe := &service.Account{
			ID: 97201,
			Proxy: &service.Proxy{
				ID:       11,
				Protocol: "http",
				Name:     unsafeName,
				Host:     "10.0.0.10",
				Port:     8080,
				Username: "u1",
				Password: "other-password",
			},
		}
		errText := sanitizeProxyErrorForLog(errors.New("dial failed via "+unsafeName+" upstream down"), accUnsafe)
		require.NotContains(t, errText, "edge-gw-corp")
		require.NotContains(t, errText, "secretNameCred99")
		require.Contains(t, errText, redactedProxyNameValue)

		reasonText := sanitizeWSCloseReasonForLog("closed via "+unsafeName+" by peer", accUnsafe)
		require.NotContains(t, reasonText, "edge-gw-corp")
		require.NotContains(t, reasonText, "secretNameCred99")
		require.Contains(t, reasonText, redactedProxyNameValue)

		accSafe := &service.Account{
			ID: 97202,
			Proxy: &service.Proxy{
				ID:   12,
				Name: "tokyo-edge-01",
				Host: "10.0.0.11",
				Port: 8080,
			},
		}
		require.Contains(t, sanitizeProxyErrorForLog(errors.New("dial via tokyo-edge-01 timeout"), accSafe), "tokyo-edge-01")
	})

	t.Run("billable_partial_turn_error_log_sanitizes_proxy_url_password_and_unsafe_name", func(t *testing.T) {
		core, logs := observer.New(zap.DebugLevel)
		obsLogger := zap.New(core)

		unsafeProxyName := "secret-edge-node pass=NameSecret777"
		proxyID := int64(779)
		deltaDelivered := make(chan struct{})
		upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, _, _ = conn.Read(r.Context())
			// Emit progressive usage so AfterTurn sees billable tokens alongside turnErr.
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.in_progress","response":{"id":"resp_partial_p2","model":"gpt-5.4","usage":{"input_tokens":15,"output_tokens":7}}}`))
			select {
			case <-deltaDelivered:
			case <-time.After(2 * time.Second):
			}
			_ = conn.Close(coderws.StatusInternalError, "broken "+unsafeProxyName+" http://bob:partialPw888@proxy.internal:8080/p?api_key=sk-partial999999")
		}))

		acc := newOpenAIWSSilentRetryAccount(97203, "polish2-partial-acc", wsRetryFirstUpstreamURL, 0)
		// Keep Proxy populated (including Protocol/URL/Password/Name) while leaving
		// ProxyID nil so the in-memory WS dialer connects directly to the test upstream
		// while sanitizeProxyErrorForLog scrubs account.Proxy fields on partial-turn errors.
		acc.Proxy = &service.Proxy{
			ID:       proxyID,
			Protocol: "http",
			Name:     unsafeProxyName,
			Host:     "10.20.30.50",
			Port:     8080,
			Username: "bob",
			Password: "partialPw888",
		}
		acc.Extra = map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModePassthrough}

		upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
		router, _, _ := newV12WSHarness(t, []service.Account{acc}, nil, upstreamClient, nil, obsLogger, nil)

		handlerDone := make(chan struct{})
		server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			router.ServeHTTP(w, r)
		}))

		client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		defer func() { _ = client.CloseNow() }()
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4","input":"trigger partial error","stream":true}`)

		readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		signaledDelta := false
		for {
			_, data, err := client.Read(readCtx)
			if err != nil {
				break
			}
			if !signaledDelta && gjson.GetBytes(data, "type").String() == "response.in_progress" {
				signaledDelta = true
				close(deltaDelivered)
			}
		}
		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Fatal("handler did not finish")
		}

		partialEntries := logs.FilterMessage("openai.websocket_partial_error_with_usage_result").All()
		require.NotEmpty(t, partialEntries, "expected openai.websocket_partial_error_with_usage_result log entry")
		for _, entry := range logs.All() {
			serialized := fmt.Sprintf("%s %v", entry.Message, entry.ContextMap())
			require.NotContains(t, serialized, "partialPw888", "proxy password must never leak in partial-turn error log")
			require.NotContains(t, serialized, "NameSecret777", "unsafe proxy name must never leak in partial-turn error log")
			require.NotContains(t, serialized, "secret-edge-node", "unsafe proxy name prefix must be scrubbed")
			require.NotContains(t, serialized, "sk-partial999999", "embedded API key must never leak")
			require.NotContains(t, serialized, "proxy.internal:8080", "embedded proxy URL must be stripped")
		}
	})
}

// ---------------------------------------------------------------------------
// Polish #4: Subsequent-turn nil-result failure retains Turn 2's captured model
// instead of overwriting back to attemptDesc.publicModel in AfterTurn
// ---------------------------------------------------------------------------

func TestV12Fix_Polish4_SubsequentTurnNilResultRetainsTurn2ModelAttribution(t *testing.T) {
	upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			model := gjson.GetBytes(data, "model").String()
			if model == "gpt-5.5-up" {
				// Fail Turn 2 immediately before any Turn 2 response events so
				// AfterTurn(2, nil, turnErr) receives a nil turnResult.
				_ = conn.Close(coderws.StatusInternalError, "turn2 model failure")
				_ = conn.CloseNow()
				return
			}
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_p4_t1","model":"gpt-5.4-up","status":"completed","usage":{"input_tokens":5,"output_tokens":2}}}`))
		}
	}))

	acc := newOpenAIWSSilentRetryAccount(97401, "polish4-acc", wsRetryFirstUpstreamURL, 0)
	acc.Credentials["model_mapping"] = map[string]any{
		"gpt-5.4-pub": "gpt-5.4-up",
		"gpt-5.5-pub": "gpt-5.5-up",
	}
	acc.Extra = map[string]any{"openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModeCtxPool}

	upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
	router, _, _ := newV12WSHarness(t, []service.Account{acc}, nil, upstreamClient, nil, nil, nil)
	server := newInMemoryHTTPServerHandle(t, router)

	// Run 2 sessions where Turn 1 succeeds on gpt-5.4-pub and Turn 2 switches to
	// gpt-5.5-pub (with previous_response_id) and fails with nil result.
	// Model transient cooldown triggers after 2 consecutive strikes on the failing model.
	for i := 0; i < 2; i++ {
		client := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.4-pub","input":"t1","stream":true}`)
		_, ev1, err := readOpenAIWSTestMessage(t, client)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(ev1, "type").String())

		writeOpenAIWSTestPayload(t, client, `{"type":"response.create","model":"gpt-5.5-pub","previous_response_id":"resp_p4_t1","input":"t2","stream":true}`)
		readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _, err = client.Read(readCtx)
		cancel()
		require.Error(t, err, "Turn 2 on gpt-5.5-pub must fail")
		_ = client.CloseNow()
	}

	// gpt-5.5-pub MUST now be cooled down (no available account -> 1013).
	clientBlocked := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer func() { _ = clientBlocked.CloseNow() }()
	writeOpenAIWSTestPayload(t, clientBlocked, `{"type":"response.create","model":"gpt-5.5-pub","input":"should be cooled down","stream":true}`)
	readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, err := clientBlocked.Read(readCtx)
	var closeErr coderws.CloseError
	require.ErrorAs(t, err, &closeErr)
	require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
	require.Contains(t, closeErr.Reason, "no available account", "Turn 2 nil-result failures must be attributed to gpt-5.5-pub")

	// gpt-5.4-pub MUST remain schedulable and succeed (NOT poisoned by Turn 2's failures)!
	clientOK := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer func() { _ = clientOK.CloseNow() }()
	writeOpenAIWSTestPayload(t, clientOK, `{"type":"response.create","model":"gpt-5.4-pub","input":"still healthy","stream":true}`)
	_, evOK, err := readOpenAIWSTestMessage(t, clientOK)
	require.NoError(t, err, "Turn 1 model gpt-5.4-pub must NOT be cooled down by Turn 2's gpt-5.5-pub nil-result failures")
	require.Equal(t, "response.completed", gjson.GetBytes(evOK, "type").String())
}
