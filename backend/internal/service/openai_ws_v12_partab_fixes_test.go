package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/websearch"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ---------------------------------------------------------------------------
// P1-3: Ambiguous Redis acquire error triggers bounded compensating release
// ---------------------------------------------------------------------------

type p13AmbiguousLeaseCache struct {
	stubConcurrencyCacheForTest
	mu               sync.Mutex
	active           map[string]struct{}
	releaseCalled    int
	lastReleasedID   string
	releaseCtxAlive  bool
	releaseHasWindow bool
}

func (c *p13AmbiguousLeaseCache) AcquireWSIngressSlot(_ context.Context, _ int64, maxConns int, leaseID string, _ int) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == nil {
		c.active = make(map[string]struct{})
	}
	if len(c.active) >= maxConns {
		return false, nil
	}
	// Simulate ambiguous timeout AFTER Redis committed the lease.
	c.active[leaseID] = struct{}{}
	return false, context.DeadlineExceeded
}

func (c *p13AmbiguousLeaseCache) RefreshWSIngressSlot(_ context.Context, _ int64, _ string, _ int) (bool, error) {
	return true, nil
}

func (c *p13AmbiguousLeaseCache) ReleaseWSIngressSlot(ctx context.Context, _ int64, leaseID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseCalled++
	c.lastReleasedID = leaseID
	c.releaseCtxAlive = ctx.Err() == nil
	if dl, ok := ctx.Deadline(); ok {
		remaining := time.Until(dl)
		c.releaseHasWindow = remaining > 0 && remaining <= 2500*time.Millisecond
	}
	delete(c.active, leaseID)
	return nil
}

func TestV12Fix_P1_3_AmbiguousAcquireErrorCompensatingRelease(t *testing.T) {
	cache := &p13AmbiguousLeaseCache{}
	svc := NewConcurrencyService(cache)

	parentCtx, cancelParent := context.WithCancel(context.Background())
	cancelParent() // Even if caller context is already canceled, compensating release uses WithoutCancel.

	_, release, acquired, err := svc.AcquireWSIngressLease(parentCtx, 7701, 1)
	require.ErrorIs(t, err, context.DeadlineExceeded, "original acquisition error must be preserved")
	require.False(t, acquired)
	require.Nil(t, release)

	cache.mu.Lock()
	defer cache.mu.Unlock()
	require.Equal(t, 1, cache.releaseCalled, "compensating ReleaseWSIngressSlot must run exactly once")
	require.NotEmpty(t, cache.lastReleasedID)
	require.True(t, cache.releaseCtxAlive, "compensating release must use detached live context")
	require.True(t, cache.releaseHasWindow, "compensating release must use a bounded 1-2s timeout")
	require.Empty(t, cache.active, "committed lease must be cleaned up instead of leaking until TTL")
}

// ---------------------------------------------------------------------------
// P1-4 & P1-9: HTTP bridge cancellation after HTTP 200 headers (bounded drain,
// immediate lease-loss/preemption abort, deadline non-benign)
// ---------------------------------------------------------------------------

type p19StreamingHTTPUpstream struct {
	doFn func(req *http.Request) (*http.Response, error)
}

func (u *p19StreamingHTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.doFn(req)
}

func (u *p19StreamingHTTPUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.doFn(req)
}

func TestV12Fix_P1_4_And_P1_9_HTTPBridgeCancellationAfterHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	origDrain := openAIWSCancelDrainTimeout
	openAIWSCancelDrainTimeout = 150 * time.Millisecond
	t.Cleanup(func() { openAIWSCancelDrainTimeout = origDrain })

	makeBridgeService := func(upstream HTTPUpstream) (*OpenAIGatewayService, *Account) {
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
		cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeHTTPBridge
		cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
		cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			httpUpstream:       upstream,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          91091,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://bridge.invalid"},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeHTTPBridge},
			Concurrency: 2,
			Status:      StatusActive,
			Schedulable: true,
		}
		return svc, account
	}

	t.Run("plain client cancellation arms single bounded drain and stops stalled upstream", func(t *testing.T) {
		pr, pw := io.Pipe()
		t.Cleanup(func() { _ = pw.Close(); _ = pr.Close() })
		upstream := &p19StreamingHTTPUpstream{
			doFn: func(*http.Request) (*http.Response, error) {
				go func() {
					_, _ = pw.Write([]byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_p19_stall\",\"model\":\"gpt-5.4\"}}\n\n"))
					// Stay stalled forever until body is closed by bounded drain timer.
				}()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       pr,
				}, nil
			},
		}
		svc, account := makeBridgeService(upstream)

		reqCtx, cancelReq := context.WithCancel(context.Background())
		var afterRes *OpenAIForwardResult
		var afterErr error
		serverErr := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, firstMsg, err := ReadOpenAIWSClientMessage(r.Context(), conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
			if err != nil {
				serverErr <- err
				return
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = r.WithContext(reqCtx)
			hooks := &OpenAIWSIngressHooks{
				InitialRequestModel:    "gpt-5.4",
				ClientLifecycleContext: reqCtx,
				AfterTurn: func(_ int, res *OpenAIForwardResult, turnErr error) {
					afterRes = res
					afterErr = turnErr
				},
			}
			serverErr <- svc.ProxyResponsesWebSocketFromClient(reqCtx, c, conn, account, "sk-test", firstMsg, hooks)
		}))
		defer srv.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelDial()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"stall","stream":true}`)))
		_, created, err := clientConn.Read(dialCtx)
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())

		start := time.Now()
		cancelReq()
		select {
		case err := <-serverErr:
			require.Error(t, err)
			require.Less(t, time.Since(start), 900*time.Millisecond, "stalled HTTP bridge must terminate within bounded drain timeout")
			require.NotNil(t, afterRes)
			require.True(t, afterRes.ClientDisconnect)
			require.ErrorIs(t, afterErr, context.Canceled)
			require.False(t, IsOpenAIWSSilentRetrySafe(err))
		case <-time.After(3 * time.Second):
			t.Fatal("stalled HTTP bridge hung indefinitely after client cancellation")
		}
	})

	t.Run("lease loss aborts stalled HTTP bridge immediately and sends response.failed via ClientLifecycleContext", func(t *testing.T) {
		origDrainLong := openAIWSCancelDrainTimeout
		openAIWSCancelDrainTimeout = 5 * time.Second
		defer func() { openAIWSCancelDrainTimeout = origDrainLong }()

		pr, pw := io.Pipe()
		t.Cleanup(func() { _ = pw.Close(); _ = pr.Close() })
		upstream := &p19StreamingHTTPUpstream{
			doFn: func(*http.Request) (*http.Response, error) {
				go func() {
					_, _ = pw.Write([]byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_p19_lease\",\"model\":\"gpt-5.4\"}}\n\n"))
				}()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       pr,
				}, nil
			},
		}
		svc, account := makeBridgeService(upstream)

		clientLifecycleCtx, cancelClient := context.WithCancelCause(context.Background())
		defer cancelClient(nil)
		leaseCtx, cancelLease := context.WithCancelCause(clientLifecycleCtx)

		serverErr := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, firstMsg, err := ReadOpenAIWSClientMessage(leaseCtx, conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
			if err != nil {
				serverErr <- err
				return
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = r.WithContext(leaseCtx)
			hooks := &OpenAIWSIngressHooks{
				InitialRequestModel:    "gpt-5.4",
				ClientLifecycleContext: clientLifecycleCtx,
			}
			err = svc.ProxyResponsesWebSocketFromClient(leaseCtx, c, conn, account, "sk-test", firstMsg, hooks)
			if errors.Is(err, ErrOpenAIWSIngressLeaseLost) {
				_ = conn.Close(coderws.StatusTryAgainLater, "websocket ingress capacity lease lost; please reconnect")
			}
			serverErr <- err
		}))
		defer srv.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelDial()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"lease","stream":true}`)))
		_, created, err := clientConn.Read(dialCtx)
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())

		start := time.Now()
		cancelLease(ErrOpenAIWSIngressLeaseLost)

		_, failedEv, err := clientConn.Read(dialCtx)
		require.NoError(t, err)
		require.Equal(t, "response.failed", gjson.GetBytes(failedEv, "type").String())
		require.Less(t, time.Since(start), 1*time.Second, "lease loss must abort immediately without waiting 5s drain")

		// Read the 1013 close frame so server's close handshake completes cleanly.
		_, _, closeReadErr := clientConn.Read(dialCtx)
		var wsCloseErr coderws.CloseError
		require.ErrorAs(t, closeReadErr, &wsCloseErr)
		require.Equal(t, coderws.StatusTryAgainLater, wsCloseErr.Code)

		select {
		case err := <-serverErr:
			require.ErrorIs(t, err, ErrOpenAIWSIngressLeaseLost)
			require.True(t, OpenAIWSTerminalEventWritten(err))
			require.False(t, IsOpenAIWSSilentRetrySafe(err))
		case <-time.After(3 * time.Second):
			t.Fatal("HTTP bridge did not exit on lease loss")
		}
	})

	t.Run("preemption aborts stalled HTTP bridge immediately preserving preemption cause", func(t *testing.T) {
		origDrainLong := openAIWSCancelDrainTimeout
		openAIWSCancelDrainTimeout = 5 * time.Second
		defer func() { openAIWSCancelDrainTimeout = origDrainLong }()

		pr, pw := io.Pipe()
		t.Cleanup(func() { _ = pw.Close(); _ = pr.Close() })
		upstream := &p19StreamingHTTPUpstream{
			doFn: func(*http.Request) (*http.Response, error) {
				go func() {
					_, _ = pw.Write([]byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_p19_preempt\",\"model\":\"gpt-5.4\"}}\n\n"))
				}()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       pr,
				}, nil
			},
		}
		svc, account := makeBridgeService(upstream)

		reqCtx, cancelReq := context.WithCancelCause(context.Background())
		serverErr := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, firstMsg, err := ReadOpenAIWSClientMessage(reqCtx, conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
			if err != nil {
				serverErr <- err
				return
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = r.WithContext(reqCtx)
			serverErr <- svc.ProxyResponsesWebSocketFromClient(reqCtx, c, conn, account, "sk-test", firstMsg, nil)
		}))
		defer srv.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelDial()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"preempt","stream":true}`)))
		_, _, err = clientConn.Read(dialCtx)
		require.NoError(t, err)

		start := time.Now()
		cancelReq(errOpenAIWSSessionPreempted)
		select {
		case err := <-serverErr:
			require.True(t, IsOpenAIWSSessionPreemptedError(err))
			require.Less(t, time.Since(start), 1*time.Second)
		case <-time.After(3 * time.Second):
			t.Fatal("HTTP bridge did not exit on preemption")
		}
	})

	t.Run("deadline exceeded terminates HTTP bridge without benign client cancellation", func(t *testing.T) {
		pr, pw := io.Pipe()
		t.Cleanup(func() { _ = pw.Close(); _ = pr.Close() })
		upstream := &p19StreamingHTTPUpstream{
			doFn: func(*http.Request) (*http.Response, error) {
				go func() {
					_, _ = pw.Write([]byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_p19_dl\",\"model\":\"gpt-5.4\"}}\n\n"))
				}()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       pr,
				}, nil
			},
		}
		svc, account := makeBridgeService(upstream)

		reqCtx, cancelReq := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancelReq()
		var afterRes *OpenAIForwardResult
		serverErr := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, firstMsg, err := ReadOpenAIWSClientMessage(r.Context(), conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
			if err != nil {
				serverErr <- err
				return
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = r.WithContext(reqCtx)
			hooks := &OpenAIWSIngressHooks{
				InitialRequestModel: "gpt-5.4",
				AfterTurn: func(_ int, res *OpenAIForwardResult, _ error) {
					afterRes = res
				},
			}
			serverErr <- svc.ProxyResponsesWebSocketFromClient(reqCtx, c, conn, account, "sk-test", firstMsg, hooks)
		}))
		defer srv.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelDial()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"dl","stream":true}`)))
		_, _, _ = clientConn.Read(dialCtx)

		select {
		case err := <-serverErr:
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.NotNil(t, afterRes)
			require.False(t, afterRes.ClientDisconnect, "deadline exceeded must NOT be classified as benign client disconnect")
		case <-time.After(3 * time.Second):
			t.Fatal("HTTP bridge did not exit on deadline exceeded")
		}
	})
}

// ---------------------------------------------------------------------------
// P1-5 & P1-10: Native ctx_pool subsequent turn lazily attaches safe current-turn
// retry payload restoring client-requested model (NOT Account A mapped model)
// ---------------------------------------------------------------------------

func TestV12Fix_P1_5_And_P1_10_NativeCtxPoolSubsequentTurnRetryPayloadAndModel(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var upstreamTurns atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			turn := upstreamTurns.Add(1)
			if turn == 1 {
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"call_p15","name":"lookup","arguments":"{}"}}`))
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_p15_t1","model":"gpt-5.4-acct-a","status":"completed","usage":{"input_tokens":10,"output_tokens":5}}}`))
				continue
			}
			// Turn 2 fails pre-output on Account A (no downstream events written).
			_ = conn.Close(coderws.StatusInternalError, "upstream turn2 fail")
			_ = conn.CloseNow()
			return
		}
	}))
	defer upstream.Close()

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
	cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 30
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	svc := &OpenAIGatewayService{
		cfg:                cfg,
		openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
		openaiWSStateStore: NewOpenAIWSStateStore(nil),
	}
	accountA := &Account{
		ID:       91501,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "sk-a",
			"base_url": upstream.URL,
			"model_mapping": map[string]any{
				"gpt-5.4-public": "gpt-5.4-acct-a",
			},
		},
		Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
		Concurrency: 2,
		Status:      StatusActive,
		Schedulable: true,
	}

	firstFrame := []byte(`{"type":"response.create","model":"gpt-5.4-public","input":[{"type":"input_text","text":"turn1"}],"stream":true}`)
	serverErr := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			serverErr <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, firstMsg, err := ReadOpenAIWSClientMessage(r.Context(), conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
		if err != nil {
			serverErr <- err
			return
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = r
		hooks := &OpenAIWSIngressHooks{
			InitialRequestModel: "gpt-5.4-public",
			BeforeRequest: func(turn int, payload []byte, _ string) ([]byte, error) {
				// No channel mapping -> returns payload unchanged (still carrying Account A's mapped model).
				return payload, nil
			},
		}
		serverErr <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, accountA, "sk-a", firstMsg, hooks)
	}))
	defer srv.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDial()
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	// Turn 1 succeeds.
	require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, firstFrame))
	for {
		_, ev, err := clientConn.Read(dialCtx)
		require.NoError(t, err)
		if gjson.GetBytes(ev, "type").String() == "response.completed" {
			break
		}
	}

	// Turn 2 sends previous_response_id + function_call_output.
	turn2 := `{"type":"response.create","model":"gpt-5.4-public","previous_response_id":"resp_p15_t1","input":[{"type":"function_call_output","call_id":"call_p15","output":"42"}],"stream":true}`
	require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(turn2)))

	select {
	case proxyErr := <-serverErr:
		require.Error(t, proxyErr)
		require.False(t, OpenAIWSIngressTurnWroteDownstream(proxyErr))
		require.True(t, IsOpenAIWSSilentRetrySafe(proxyErr))
		require.True(t, OpenAIWSIngressHasSafeCurrentTurnReplay(proxyErr), "native ctx_pool Turn 2 failure must attach safe current-turn retry payload")

		nextMsg, ok := OpenAIWSNextAttemptMessage(firstFrame, proxyErr)
		require.True(t, ok)
		require.Equal(t, "gpt-5.4-public", gjson.GetBytes(nextMsg, "model").String(), "retry payload MUST restore client-requested model, NOT Account A mapped model")
		require.False(t, gjson.GetBytes(nextMsg, "previous_response_id").Exists(), "stale previous_response_id must be stripped")
		require.Len(t, gjson.GetBytes(nextMsg, "input").Array(), 3, "retry payload must include turn1 input + function_call + function_call_output")
	case <-time.After(5 * time.Second):
		t.Fatal("proxy did not return after Turn 2 failure")
	}
}

// ---------------------------------------------------------------------------
// P1-6: Positive SucceededForScheduling semantics + HTTP streaming propagation
// ---------------------------------------------------------------------------

func TestV12Fix_P1_6_SucceededForSchedulingPositiveSemantics(t *testing.T) {
	// nil -> false
	var nilRes *OpenAIForwardResult
	require.False(t, nilRes.SucceededForScheduling())

	// Non-streaming HTTP 2xx -> true unless ClientDisconnect or failed terminal
	require.True(t, (&OpenAIForwardResult{Stream: false}).SucceededForScheduling())
	require.False(t, (&OpenAIForwardResult{Stream: false, ClientDisconnect: true}).SucceededForScheduling())
	require.False(t, (&OpenAIForwardResult{Stream: false, UpstreamTerminalEvent: "response.failed"}).SucceededForScheduling())

	// Streaming (Stream=true or OpenAIWSMode=true) requires positive validated terminal!
	for _, emptyOrUnknown := range []string{"", "unknown_event", "response.created", "response.failed", "response.incomplete", "response.cancelled", "error"} {
		require.False(t, (&OpenAIForwardResult{Stream: true, UpstreamTerminalEvent: emptyOrUnknown}).SucceededForScheduling(), "stream terminal=%q must be false", emptyOrUnknown)
		require.False(t, (&OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: emptyOrUnknown}).SucceededForScheduling(), "ws terminal=%q must be false", emptyOrUnknown)
	}
	for _, validTerminal := range []string{"response.completed", "response.done", "[DONE]", "stop", "length", "tool_calls", "function_call", "content_filter", "message_stop", "image_generation.completed", "image_edit.completed"} {
		require.True(t, (&OpenAIForwardResult{Stream: true, UpstreamTerminalEvent: validTerminal}).SucceededForScheduling(), "stream terminal=%q must be true", validTerminal)
		require.False(t, (&OpenAIForwardResult{Stream: true, ClientDisconnect: true, UpstreamTerminalEvent: validTerminal}).SucceededForScheduling(), "ClientDisconnect=true must be false even with terminal=%q", validTerminal)
	}

	// Verify raw Chat Completions terminal state records finish_reason / [DONE] positively.
	var st openAIRawStreamTerminalState
	st.ObserveDataLine(`{"id":"c1","choices":[{"delta":{"content":"hi"},"finish_reason":null}]}`)
	require.Equal(t, "", st.TerminalEvent())
	st.ObserveDataLine(`{"id":"c1","choices":[{"delta":{},"finish_reason":"stop"}]}`)
	require.Equal(t, "stop", st.TerminalEvent())
	st.ObserveDataLine(`[DONE]`)
	require.Equal(t, "[DONE]", st.TerminalEvent())
}

// ---------------------------------------------------------------------------
// P1-7: Proxy URL parse error NEVER leaks credentials/URL
// ---------------------------------------------------------------------------

func TestV12Fix_P1_7_ProxyDialURLParseNeverLeaksCredentials(t *testing.T) {
	dialer := newDefaultOpenAIWSClientDialer()
	badProxy := "http://alice:super-secret-pass@proxy.internal.example:badport/secret?token=sk-leak1234567890"
	_, _, _, err := dialer.Dial(context.Background(), "wss://api.openai.com/v1/responses", http.Header{}, badProxy)
	require.Error(t, err)
	msg := err.Error()
	require.NotContains(t, msg, "alice")
	require.NotContains(t, msg, "super-secret-pass")
	require.NotContains(t, msg, "proxy.internal.example")
	require.NotContains(t, msg, "sk-leak")
	require.Contains(t, msg, "invalid proxy url")
}

// ---------------------------------------------------------------------------
// P1-8: Cancellation drain uses forced AbortAndMarkBroken (zero 5s polite close)
// ---------------------------------------------------------------------------

type p18SlowPoliteCloseConn struct {
	mu           sync.Mutex
	events       [][]byte
	idx          int
	gateSecondCh chan struct{}
	unblockCh    chan struct{}
	politeCalls  atomic.Int32
	abortCalls   atomic.Int32
	closedCh     chan struct{}
	closeOnce    sync.Once
}

func (c *p18SlowPoliteCloseConn) WriteJSON(context.Context, any) error { return nil }
func (c *p18SlowPoliteCloseConn) Ping(context.Context) error           { return nil }
func (c *p18SlowPoliteCloseConn) ReadMessage(ctx context.Context) ([]byte, error) {
	c.mu.Lock()
	idx := c.idx
	var ev []byte
	hasEv := idx < len(c.events)
	if hasEv {
		ev = c.events[idx]
	}
	gate := c.gateSecondCh
	c.mu.Unlock()

	if hasEv && idx == 1 && gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.closedCh:
			return nil, io.EOF
		case <-c.unblockCh:
			return nil, io.EOF
		}
	}
	if hasEv {
		c.mu.Lock()
		c.idx++
		c.mu.Unlock()
		return ev, nil
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closedCh:
		return nil, io.EOF
	case <-c.unblockCh:
		return nil, io.EOF
	}
}

func (c *p18SlowPoliteCloseConn) Close() error {
	c.politeCalls.Add(1)
	// Simulate 5-second polite close handshake on an unresponsive peer.
	time.Sleep(5 * time.Second)
	c.closeOnce.Do(func() { close(c.closedCh) })
	return nil
}

func (c *p18SlowPoliteCloseConn) CloseNow() error {
	c.abortCalls.Add(1)
	c.closeOnce.Do(func() { close(c.closedCh) })
	return nil
}

type p18Dialer struct {
	conn openAIWSClientConn
}

func (d *p18Dialer) Dial(context.Context, string, http.Header, string) (openAIWSClientConn, int, http.Header, error) {
	return d.conn, http.StatusSwitchingProtocols, http.Header{}, nil
}

func TestV12Fix_P1_8_CancelDrainForcedAbortZeroPoliteCloseDelay(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origDrain := openAIWSCancelDrainTimeout
	openAIWSCancelDrainTimeout = 250 * time.Millisecond
	t.Cleanup(func() { openAIWSCancelDrainTimeout = origDrain })

	cases := []struct {
		name         string
		events       [][]byte
		delaySecond  bool
		expectTokens bool
	}{
		{
			name: "elapsed drain deadline aborts without polite close",
			events: [][]byte{
				[]byte(`{"type":"response.created","response":{"id":"resp_p18_timeout","model":"gpt-5.4"}}`),
			},
		},
		{
			name: "delayed terminal during drain aborts without polite close",
			events: [][]byte{
				[]byte(`{"type":"response.created","response":{"id":"resp_p18_term","model":"gpt-5.4"}}`),
				[]byte(`{"type":"response.completed","response":{"id":"resp_p18_term","model":"gpt-5.4","usage":{"input_tokens":5,"output_tokens":3}}}`),
			},
			delaySecond:  true,
			expectTokens: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gateCh chan struct{}
			if tc.delaySecond {
				gateCh = make(chan struct{})
			}
			mockConn := &p18SlowPoliteCloseConn{
				events:       tc.events,
				gateSecondCh: gateCh,
				unblockCh:    make(chan struct{}),
				closedCh:     make(chan struct{}),
			}
			defer close(mockConn.unblockCh)

			cfg := &config.Config{}
			cfg.Gateway.OpenAIWS.Enabled = true
			cfg.Gateway.OpenAIWS.APIKeyEnabled = true
			cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
			cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
			cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 2
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 2
			cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 2

			pool := newOpenAIWSConnPool(cfg)
			t.Cleanup(pool.Close)
			pool.setClientDialerForTest(&p18Dialer{conn: mockConn})

			svc := &OpenAIGatewayService{
				cfg:                cfg,
				openaiWSPool:       pool,
				openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
				openaiWSStateStore: NewOpenAIWSStateStore(nil),
				toolCorrector:      NewCodexToolCorrector(),
			}
			account := &Account{
				ID:          91801,
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com"},
				Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
				Concurrency: 1,
				Status:      StatusActive,
				Schedulable: true,
			}

			var capturedResult *OpenAIForwardResult
			reqCtx, cancelReq := context.WithCancel(context.Background())
			serverErr := make(chan error, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					serverErr <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				_, firstMsg, err := ReadOpenAIWSClientMessage(r.Context(), conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
				if err != nil {
					serverErr <- err
					return
				}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = r.WithContext(reqCtx)
				hooks := &OpenAIWSIngressHooks{
					AfterTurn: func(_ int, result *OpenAIForwardResult, _ error) {
						capturedResult = result
					},
				}
				serverErr <- svc.ProxyResponsesWebSocketFromClient(reqCtx, c, conn, account, "sk-test", firstMsg, hooks)
			}))
			defer srv.Close()

			dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelDial()
			clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()

			require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"abort","stream":true}`)))
			_, _, err = clientConn.Read(dialCtx)
			require.NoError(t, err)

			start := time.Now()
			cancelReq()
			if gateCh != nil {
				// Release delayed response.completed while sendAndRelay is inside the cancel drain window.
				time.Sleep(30 * time.Millisecond)
				close(gateCh)
			}

			select {
			case err := <-serverErr:
				require.Error(t, err)
				require.Less(t, time.Since(start), 1500*time.Millisecond, "cancel drain must NOT wait 5s for polite close")
				require.Equal(t, int32(0), mockConn.politeCalls.Load(), "polite Close() must NEVER be called on cancel drain")
				require.GreaterOrEqual(t, mockConn.abortCalls.Load(), int32(1), "CloseNow() forced abort must be called")
				if tc.expectTokens {
					require.NotNil(t, capturedResult)
					require.True(t, capturedResult.ClientDisconnect)
					require.Equal(t, 5, capturedResult.Usage.InputTokens)
					require.Equal(t, 3, capturedResult.Usage.OutputTokens)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("cancel drain hung waiting on polite close")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// P1-11: Cancellation drain has strict precedence over malformed JSON,
// previous_response_not_found recovery, and HTTP bridge SSE error failover
// ---------------------------------------------------------------------------

func TestV12Fix_P1_11_CancelDrainPrecedenceOverFailoverAndRecovery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origDrain := openAIWSCancelDrainTimeout
	openAIWSCancelDrainTimeout = 200 * time.Millisecond
	t.Cleanup(func() { openAIWSCancelDrainTimeout = origDrain })

	t.Run("native ctx_pool malformed JSON during drain returns non-retryable disconnect", func(t *testing.T) {
		releaseMalformed := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, _, err = conn.Read(r.Context())
			if err != nil {
				return
			}
			<-releaseMalformed
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{not-valid-json`))
			_, _, _ = conn.Read(r.Context())
		}))
		defer upstream.Close()

		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
		cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          91111,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": upstream.URL},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
			Concurrency: 1,
			Status:      StatusActive,
			Schedulable: true,
		}

		reqCtx, cancelReq := context.WithCancel(context.Background())
		var afterRes *OpenAIForwardResult
		serverErr := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, firstMsg, err := ReadOpenAIWSClientMessage(r.Context(), conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
			if err != nil {
				serverErr <- err
				return
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = r.WithContext(reqCtx)
			hooks := &OpenAIWSIngressHooks{
				InitialRequestModel: "gpt-5.4",
				AfterTurn: func(_ int, res *OpenAIForwardResult, _ error) {
					afterRes = res
				},
			}
			serverErr <- svc.ProxyResponsesWebSocketFromClient(reqCtx, c, conn, account, "sk-test", firstMsg, hooks)
		}))
		defer srv.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelDial()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"badjson","stream":true}`)))
		time.Sleep(40 * time.Millisecond)
		cancelReq()
		time.Sleep(20 * time.Millisecond)
		close(releaseMalformed)

		select {
		case err := <-serverErr:
			require.Error(t, err)
			require.False(t, IsOpenAIWSSilentRetrySafe(err), "malformed JSON during drain must NOT be failover-eligible")
			require.NotNil(t, afterRes)
			require.True(t, afterRes.ClientDisconnect)
		case <-time.After(3 * time.Second):
			t.Fatal("proxy did not exit")
		}
	})

	t.Run("HTTP bridge SSE error event during drain never returns UpstreamFailoverError", func(t *testing.T) {
		pr, pw := io.Pipe()
		t.Cleanup(func() { _ = pw.Close(); _ = pr.Close() })
		upstream := &p19StreamingHTTPUpstream{
			doFn: func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       pr,
				}, nil
			},
		}
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
		cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeHTTPBridge
		cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
		cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			httpUpstream:       upstream,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          91112,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://bridge.invalid"},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeHTTPBridge},
			Concurrency: 1,
			Status:      StatusActive,
			Schedulable: true,
		}

		reqCtx, cancelReq := context.WithCancel(context.Background())
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil).WithContext(reqCtx)

		done := make(chan struct{})
		var res *OpenAIForwardResult
		var bridgeErr error
		go func() {
			defer close(done)
			payload := []byte(`{"type":"response.create","model":"gpt-5.4","input":"hi","stream":true}`)
			res, bridgeErr = svc.proxyOpenAIWSHTTPBridgeTurnWithFailover(
				reqCtx, c, account, "sk-test", payload, len(payload),
				"gpt-5.4", "", "", "", "", 1, true,
				func([]byte) error { return nil },
			)
		}()

		time.Sleep(40 * time.Millisecond)
		cancelReq()
		time.Sleep(20 * time.Millisecond)
		_, _ = pw.Write([]byte("data: {\"type\":\"error\",\"error\":{\"type\":\"server_error\",\"code\":\"server_error\",\"message\":\"upstream 503\"}}\n\n"))
		_ = pw.Close()

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("HTTP bridge did not finish")
		}
		require.Error(t, bridgeErr)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(bridgeErr, &failoverErr), "SSE error during cancel drain must NEVER return UpstreamFailoverError")
		require.False(t, IsOpenAIWSSilentRetrySafe(bridgeErr))
		require.NotNil(t, res)
		require.True(t, res.ClientDisconnect)
	})
}

// ---------------------------------------------------------------------------
// P2-1: Single canonicalization boundary prevents A->B->C double mapping
// ---------------------------------------------------------------------------

func TestV12Fix_P2_1_SingleCanonicalizationChainedMappingIsolation(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{
		ID:       92101,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"model-a": "model-b",
				"model-b": "model-c",
			},
		},
	}

	now := time.Now()
	// Record 2 failures for model-a (canonical key: model-b) and 2 failures for model-b (canonical key: model-c).
	svc.recordOpenAIAccountModelTransientFailure(account, CanonicalOpenAIAccountSchedulingModel(account, "model-a"), now)
	svc.recordOpenAIAccountModelTransientFailure(account, CanonicalOpenAIAccountSchedulingModel(account, "model-a"), now.Add(time.Second))
	svc.recordOpenAIAccountModelTransientFailure(account, CanonicalOpenAIAccountSchedulingModel(account, "model-b"), now)
	svc.recordOpenAIAccountModelTransientFailure(account, CanonicalOpenAIAccountSchedulingModel(account, "model-b"), now.Add(time.Second))

	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "model-a"))
	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "model-b"))

	// Success on unmapped "model-a" MUST clear ONLY canonical key "model-b" and NEVER clear "model-c".
	svc.ReportOpenAIAccountScheduleResultForAccountWithModel(account, "model-a", true, nil)

	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "model-a"), "model-a (key model-b) must be cleared on success")
	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "model-b"), "model-b (key model-c) must NOT be cleared by model-a success")
}

// ---------------------------------------------------------------------------
// P2-2: Compat error wrappers & WS dial errors thread scheduling model
// ---------------------------------------------------------------------------

func TestV12Fix_P2_2_CompatErrorWrappersAndWSDialThreadSchedulingModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	rateLimitSvc := NewRateLimitService(nil, nil, cfg, nil, nil)
	svc := &OpenAIGatewayService{cfg: cfg, rateLimitService: rateLimitSvc}

	account := &Account{
		ID:       92201,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"gpt-5.4-chat": "gpt-5.4-chat-canon",
				"gpt-5.4-msg":  "gpt-5.4-msg-canon",
			},
		},
		Status:      StatusActive,
		Schedulable: true,
	}

	// Trigger 2 transient 500s through handleChatCompletionsErrorResponse -> must block gpt-5.4-chat only.
	for i := 0; i < 2; i++ {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		resp := &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"boom"}}`)),
		}
		_, err := svc.handleChatCompletionsErrorResponse(resp, c, account, "gpt-5.4-chat")
		require.Error(t, err)
	}
	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.4-chat"), "handleChatCompletionsErrorResponse must record model-scoped failure")
	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.4-msg"), "other models must remain isolated")

	// Trigger 2 transient 500s through handleAnthropicErrorResponse -> must block gpt-5.4-msg.
	for i := 0; i < 2; i++ {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"boom"}}`)),
		}
		_, err := svc.handleAnthropicErrorResponse(resp, c, account, "gpt-5.4-msg")
		require.Error(t, err)
	}
	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.4-msg"), "handleAnthropicErrorResponse must record model-scoped failure")
}

// ---------------------------------------------------------------------------
// P2-5: 128-turn production WS ingress loop stays <= 32MiB (lazy retry payload)
// ---------------------------------------------------------------------------

func TestV12Fix_P2_5_ProductionLoop128TurnsUnder32MiB(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const turns = 128
	const itemBytes = 4096
	filler := strings.Repeat("x", itemBytes)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(16 * 1024 * 1024)
		for turn := 1; turn <= turns; turn++ {
			_, _, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"c%d","name":"tool","arguments":"{}"}}`,
				turn,
			)))
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(
				`{"type":"response.completed","response":{"id":"resp_p25_%d","model":"gpt-5.4","status":"completed","usage":{"input_tokens":10,"output_tokens":5}}}`,
				turn,
			)))
		}
		_, _, _ = conn.Read(r.Context())
	}))
	defer upstream.Close()

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
	cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 30
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

	svc := &OpenAIGatewayService{
		cfg:                cfg,
		openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
		openaiWSStateStore: NewOpenAIWSStateStore(nil),
	}
	account := &Account{
		ID:          92501,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": upstream.URL},
		Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
		Concurrency: 1,
		Status:      StatusActive,
		Schedulable: true,
	}

	turnPayloads := make([][]byte, turns)
	for turn := 1; turn <= turns; turn++ {
		if turn == 1 {
			turnPayloads[turn-1] = []byte(fmt.Sprintf(
				`{"type":"response.create","model":"gpt-5.4","stream":true,"input":[{"type":"input_text","text":"turn-1-%s"}]}`,
				filler,
			))
		} else {
			turnPayloads[turn-1] = []byte(fmt.Sprintf(
				`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_p25_%d","stream":true,"input":[{"type":"function_call_output","call_id":"c%d","output":"turn-%d-%s"}]}`,
				turn-1, turn-1, turn, filler,
			))
		}
	}

	serverErr := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			serverErr <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(16 * 1024 * 1024)
		_, firstMsg, err := ReadOpenAIWSClientMessage(r.Context(), conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
		if err != nil {
			serverErr <- err
			return
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = r
		hooks := &OpenAIWSIngressHooks{InitialRequestModel: "gpt-5.4"}
		serverErr <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "sk-test", firstMsg, hooks)
	}))
	defer srv.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelDial()
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	for turn := 1; turn <= turns; turn++ {
		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, turnPayloads[turn-1]))
		for {
			_, msg, err := clientConn.Read(dialCtx)
			require.NoError(t, err)
			if gjson.GetBytes(msg, "type").String() == "response.completed" {
				break
			}
		}
	}

	runtime.ReadMemStats(&after)
	_ = clientConn.Close(coderws.StatusNormalClosure, "done")
	select {
	case err := <-serverErr:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not exit after 128 turns")
	}

	allocBytes := after.TotalAlloc - before.TotalAlloc
	const maxAllowedBytes = 32 * 1024 * 1024
	require.LessOrEqual(t, allocBytes, uint64(maxAllowedBytes),
		"128-turn production WS loop exceeded 32MiB cap: got %d bytes", allocBytes)
}

// ---------------------------------------------------------------------------
// P2-6: Strict bridge validator rejects ALL duplicate top-level keys
// ---------------------------------------------------------------------------

func TestV12Fix_P2_6_StrictBridgeValidatorRejectsAllDuplicateTopLevelKeys(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    bool
	}{
		{"valid fresh create", `{"type":"response.create","model":"gpt-5.4","input":"hi"}`, true},
		{"valid omitted type", `{"model":"gpt-5.4","input":"hi"}`, true},
		{"duplicate model key", `{"type":"response.create","model":"gpt-5.4","model":"gpt-5.5","input":"hi"}`, false},
		{"duplicate input key", `{"type":"response.create","model":"gpt-5.4","input":"a","input":"b"}`, false},
		{"escaped duplicate model key", `{"type":"response.create","model":"gpt-5.4","\u006dodel":"gpt-5.5","input":"hi"}`, false},
		{"duplicate type key", `{"type":"response.create","type":"response.create","model":"gpt-5.4"}`, false},
		{"duplicate previous_response_id key", `{"previous_response_id":null,"previous_response_id":null,"model":"gpt-5.4"}`, false},
		{"duplicate unknown key", `{"model":"gpt-5.4","foo":1,"foo":2}`, false},
		{"trailing document rejected", `{"model":"gpt-5.4","input":"hi"}{"extra":true}`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isOpenAIWSFirstFrameHTTPBridgeSafe([]byte(tc.payload)))
		})
	}
}

// ---------------------------------------------------------------------------
// P2-7: Validate JSON type of model on subsequent-turn inheritance
// ---------------------------------------------------------------------------

func TestV12Fix_P2_7_SubsequentTurnModelJSONTypeValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	invalidTurn2Payloads := []struct {
		name    string
		payload string
	}{
		{"explicit null", `{"type":"response.create","model":null,"input":"t2","stream":true}`},
		{"empty string", `{"type":"response.create","model":"","input":"t2","stream":true}`},
		{"whitespace string", `{"type":"response.create","model":"   ","input":"t2","stream":true}`},
		{"number", `{"type":"response.create","model":123,"input":"t2","stream":true}`},
		{"boolean", `{"type":"response.create","model":true,"input":"t2","stream":true}`},
		{"array", `{"type":"response.create","model":["gpt-5.4"],"input":"t2","stream":true}`},
		{"object", `{"type":"response.create","model":{"id":"gpt-5.4"},"input":"t2","stream":true}`},
	}

	for _, tc := range invalidTurn2Payloads {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
					_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_p27","model":"gpt-5.4","status":"completed","usage":{"input_tokens":2,"output_tokens":1}}}`))
				}
			}))
			defer upstream.Close()

			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = false
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.OpenAIWS.Enabled = true
			cfg.Gateway.OpenAIWS.APIKeyEnabled = true
			cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
			cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
			cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
			cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 30
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

			svc := &OpenAIGatewayService{
				cfg:                cfg,
				openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
				openaiWSStateStore: NewOpenAIWSStateStore(nil),
			}
			account := &Account{
				ID:          92701,
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test", "base_url": upstream.URL},
				Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
				Concurrency: 1,
				Status:      StatusActive,
				Schedulable: true,
			}

			serverErr := make(chan error, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					serverErr <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				_, firstMsg, err := ReadOpenAIWSClientMessage(r.Context(), conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
				if err != nil {
					serverErr <- err
					return
				}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = r
				hooks := &OpenAIWSIngressHooks{InitialRequestModel: "gpt-5.4"}
				serverErr <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "sk-test", firstMsg, hooks)
			}))
			defer srv.Close()

			dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelDial()
			clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()

			// Turn 1 valid.
			require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"t1","stream":true}`)))
			_, ev, err := clientConn.Read(dialCtx)
			require.NoError(t, err)
			require.Equal(t, "response.completed", gjson.GetBytes(ev, "type").String())

			// Turn 2 invalid model type -> must reject with StatusPolicyViolation (1008).
			require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(tc.payload)))
			select {
			case err := <-serverErr:
				var closeErr *OpenAIWSClientCloseError
				require.ErrorAs(t, err, &closeErr)
				require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())
			case <-time.After(3 * time.Second):
				t.Fatal("proxy did not reject invalid model JSON type")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// P2-8: Preserve original downstream disconnect close status through drain
// ---------------------------------------------------------------------------

func TestV12Fix_P2_8_PreserveOriginalDisconnectCloseStatusThroughDrain(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origDrain := openAIWSCancelDrainTimeout
	openAIWSCancelDrainTimeout = 200 * time.Millisecond
	t.Cleanup(func() { openAIWSCancelDrainTimeout = origDrain })

	t.Run("HTTP bridge preserves 1001 StatusGoingAway vs 1000 StatusNormalClosure", func(t *testing.T) {
		for _, code := range []coderws.StatusCode{coderws.StatusGoingAway, coderws.StatusNormalClosure} {
			t.Run(code.String(), func(t *testing.T) {
				sse := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_p28\",\"model\":\"gpt-5.4\"}}\n\n" +
					"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_p28\",\"model\":\"gpt-5.4\",\"usage\":{\"input_tokens\":7,\"output_tokens\":3}}}\n\n"
				upstream := &p19StreamingHTTPUpstream{
					doFn: func(*http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
							Body:       io.NopCloser(bytes.NewReader([]byte(sse))),
						}, nil
					},
				}
				cfg := &config.Config{}
				cfg.Security.URLAllowlist.Enabled = false
				cfg.Security.URLAllowlist.AllowInsecureHTTP = true
				svc := &OpenAIGatewayService{
					cfg:          cfg,
					httpUpstream: upstream,
				}
				account := &Account{
					ID:          92801,
					Platform:    PlatformOpenAI,
					Type:        AccountTypeAPIKey,
					Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://bridge.invalid"},
					Status:      StatusActive,
					Schedulable: true,
				}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
				payload := []byte(`{"type":"response.create","model":"gpt-5.4","input":"p28","stream":true}`)
				res, err := svc.proxyOpenAIWSHTTPBridgeTurnWithFailover(
					context.Background(), c, account, "sk-test", payload, len(payload),
					"gpt-5.4", "", "", "", "", 1, true,
					func([]byte) error {
						return coderws.CloseError{Code: code, Reason: "peer closed"}
					},
				)
				require.Error(t, err)
				require.NotNil(t, res)
				require.True(t, res.ClientDisconnect)
				require.Equal(t, 7, res.Usage.InputTokens)
				require.Equal(t, code, coderws.CloseStatus(err), "must preserve exact original close status %v instead of fabricating 1000", code)
			})
		}
	})

	t.Run("native ctx_pool preserves 1001 StatusGoingAway through drain completion", func(t *testing.T) {
		releaseCompleted := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, _, err = conn.Read(r.Context())
			if err != nil {
				return
			}
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_p28_ws","model":"gpt-5.4"}}`))
			<-releaseCompleted
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.output_text.delta","response_id":"resp_p28_ws","delta":"trigger-write-fail"}`))
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_p28_ws","model":"gpt-5.4","usage":{"input_tokens":11,"output_tokens":4}}}`))
			_, _, _ = conn.Read(r.Context())
		}))
		defer upstream.Close()

		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
		cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          92802,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": upstream.URL},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
			Concurrency: 1,
			Status:      StatusActive,
			Schedulable: true,
		}

		var afterRes *OpenAIForwardResult
		serverErr := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, firstMsg, err := ReadOpenAIWSClientMessage(r.Context(), conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
			if err != nil {
				serverErr <- err
				return
			}
			// Attach production OpenAIWSClientReader so inbound 1001 close frame is
			// observed during the active turn while request context remains live.
			reqCtx := context.Background()
			clientReader := NewOpenAIWSClientReader(conn)
			clientReader.start()
			defer func() {
				_ = conn.CloseNow()
				clientReader.Wait()
			}()
			reqCtx = WithOpenAIWSClientReader(reqCtx, clientReader)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = r.WithContext(reqCtx)
			hooks := &OpenAIWSIngressHooks{
				InitialRequestModel:    "gpt-5.4",
				ClientLifecycleContext: reqCtx,
				AfterTurn: func(_ int, res *OpenAIForwardResult, _ error) {
					afterRes = res
				},
			}
			serverErr <- svc.ProxyResponsesWebSocketFromClient(reqCtx, c, conn, account, "sk-test", firstMsg, hooks)
		}))
		defer srv.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelDial()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"going-away","stream":true}`)))
		_, created, err := clientConn.Read(dialCtx)
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())

		// Client closes with 1001 StatusGoingAway (NOT 1000 StatusNormalClosure).
		// Close asynchronously so test doesn't wait on server's close reply before
		// upstream emits the next frame.
		go func() {
			_ = clientConn.Close(coderws.StatusGoingAway, "tab navigating")
		}()
		time.Sleep(50 * time.Millisecond)
		close(releaseCompleted)

		select {
		case err := <-serverErr:
			require.Error(t, err)
			require.Equal(t, coderws.StatusGoingAway, coderws.CloseStatus(err), "must preserve exact 1001 StatusGoingAway close status through drain")
			require.NotErrorIs(t, err, context.Canceled, "must NOT fabricate context.Canceled when control context was live")
			require.NotNil(t, afterRes)
			require.True(t, afterRes.ClientDisconnect)
			require.Equal(t, 11, afterRes.Usage.InputTokens)
		case <-time.After(3 * time.Second):
			t.Fatal("proxy did not exit after client 1001 close")
		}
	})
}

// ---------------------------------------------------------------------------
// Polish #3: Synthetic / unvalidated streaming scheduling neutrality
// ---------------------------------------------------------------------------

type polish3StubWebSearchSearcher struct {
	result websearch.SearchResult
}

func (s *polish3StubWebSearchSearcher) SearchWithBestProvider(_ context.Context, req websearch.SearchRequest) (*websearch.SearchResponse, string, error) {
	return &websearch.SearchResponse{
		Query:   req.Query,
		Results: []websearch.SearchResult{s.result},
	}, "stub-search", nil
}

type polish3FailOnSubstringWriter struct {
	gin.ResponseWriter
	failOn string
	failed bool
}

func (w *polish3FailOnSubstringWriter) Write(p []byte) (int, error) {
	if w.failOn != "" && strings.Contains(string(p), w.failOn) {
		w.failed = true
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.Write(p)
}

func (w *polish3FailOnSubstringWriter) WriteString(s string) (int, error) {
	if w.failOn != "" && strings.Contains(s, w.failOn) {
		w.failed = true
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.WriteString(s)
}

func TestV12Fix_Polish3_StreamingSchedulingNeutrality(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("images_responses_pending_image_eof_bills_without_scheduling_success_while_completed_records_terminal", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		const b64Img = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

		// Case 1: pending image emitted via response.output_item.done then EOF (no response.completed).
		pendingOnlySSE := "event: response.output_item.done\n" +
			fmt.Sprintf(`data: {"type":"response.output_item.done","item":{"id":"img_1","type":"image_generation_call","status":"completed","result":%q}}`, b64Img) + "\n\n"
		recEOF := httptest.NewRecorder()
		cEOF, _ := gin.CreateTestContext(recEOF)
		cEOF.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		respEOF := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(pendingOnlySSE)),
		}
		_, imgCount, _, _, err := svc.handleOpenAIImagesOAuthStreamingResponse(respEOF, cEOF, time.Now(), "b64_json", "image_generation", "gpt-image-1")
		require.NoError(t, err)
		require.Equal(t, 1, imgCount, "pending image delivery and billable image count must stay untouched")
		require.Contains(t, recEOF.Body.String(), "image_generation.completed")
		require.Empty(t, openAIImagesStreamTerminalEvent(cEOF), "synthetic EOF pending-image flush must NOT record UpstreamTerminalEvent")
		eofRes := &OpenAIForwardResult{
			Stream:                true,
			ImageEndpoint:         true,
			ImageCount:            imgCount,
			UpstreamTerminalEvent: openAIImagesStreamTerminalEvent(cEOF),
		}
		require.False(t, eofRes.SucceededForScheduling(), "EOF pending-image recovery must be scheduling-neutral")

		// Case 2: validated upstream response.completed with image output.
		completedSSE := "event: response.completed\n" +
			fmt.Sprintf(`data: {"type":"response.completed","response":{"id":"resp_img_ok","status":"completed","output":[{"id":"img_2","type":"image_generation_call","status":"completed","result":%q}]}}`, b64Img) + "\n\n"
		recOK := httptest.NewRecorder()
		cOK, _ := gin.CreateTestContext(recOK)
		cOK.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		respOK := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(completedSSE)),
		}
		_, imgCountOK, _, _, err := svc.handleOpenAIImagesOAuthStreamingResponse(respOK, cOK, time.Now(), "b64_json", "image_generation", "gpt-image-1")
		require.NoError(t, err)
		require.Equal(t, 1, imgCountOK)
		require.Equal(t, "image_generation.completed", openAIImagesStreamTerminalEvent(cOK))
		okRes := &OpenAIForwardResult{
			Stream:                true,
			ImageEndpoint:         true,
			ImageCount:            imgCountOK,
			UpstreamTerminalEvent: openAIImagesStreamTerminalEvent(cOK),
		}
		require.True(t, okRes.SucceededForScheduling())
	})

	t.Run("messages_web_search_emulation_never_marks_upstream_success_and_propagates_disconnect", func(t *testing.T) {
		previous, _ := webSearchEmulationCache.Load().(*cachedWebSearchEmulationConfig)
		t.Cleanup(func() { webSearchEmulationCache.Store(previous) })
		setGlobalWebSearchConfig(&WebSearchEmulationConfig{
			Enabled:   true,
			Providers: []WebSearchProviderConfig{{Type: "brave", APIKey: "k"}},
		})

		svc := &OpenAIGatewayService{
			cfg:            &config.Config{},
			settingService: &SettingService{},
			webSearchSearcher: &polish3StubWebSearchSearcher{
				result: websearch.SearchResult{URL: "https://example.com", Title: "Example", Snippet: "Snippet"},
			},
		}
		acc := &Account{
			ID:       93101,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Extra:    map[string]any{featureKeyWebSearchEmulation: WebSearchModeEnabled},
		}
		reqBody := []byte(`{"model":"gpt-5.4","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"search golang"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`)

		// Normal streaming emulation: UpstreamTerminalEvent stays empty (never synthetic message_stop).
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody))
		res, err := svc.ForwardAsAnthropic(context.Background(), c, acc, reqBody, "", "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Empty(t, res.UpstreamTerminalEvent, "emulated web search must NOT assign message_stop as upstream scheduling success")
		require.False(t, res.ClientDisconnect)
		require.False(t, res.SucceededForScheduling())

		// Failing writer mid-SSE: propagates ClientDisconnect=true with empty UpstreamTerminalEvent.
		recDisc := httptest.NewRecorder()
		cDisc, _ := gin.CreateTestContext(recDisc)
		cDisc.Writer = &polish3FailOnSubstringWriter{ResponseWriter: cDisc.Writer, failOn: "message_stop"}
		cDisc.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody))
		resDisc, err := svc.ForwardAsAnthropic(context.Background(), cDisc, acc, reqBody, "", "")
		require.NoError(t, err)
		require.NotNil(t, resDisc)
		require.Empty(t, resDisc.UpstreamTerminalEvent)
		require.True(t, resDisc.ClientDisconnect, "emulated web search must propagate SSE write failure as ClientDisconnect")
		require.False(t, resDisc.SucceededForScheduling())
	})

	t.Run("native_anthropic_to_chat_bridge_done_write_error_sets_disconnect_and_retains_usage", func(t *testing.T) {
		const validAnthropicSSE = "" +
			"event: message_start\n" +
			`data: {"type":"message_start","message":{"id":"msg_p3","type":"message","role":"assistant","model":"kimi-k2","content":[],"usage":{"input_tokens":25,"output_tokens":0}}}` + "\n\n" +
			"event: content_block_start\n" +
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_delta\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n" +
			"event: content_block_stop\n" +
			`data: {"type":"content_block_stop","index":0}` + "\n\n" +
			"event: message_delta\n" +
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":35}}` + "\n\n" +
			"event: message_stop\n" +
			`data: {"type":"message_stop"}` + "\n\n"

		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		failWriter := &polish3FailOnSubstringWriter{ResponseWriter: c.Writer, failOn: "[DONE]"}
		c.Writer = failWriter
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"req-done-err"}},
			Body:       io.NopCloser(strings.NewReader(validAnthropicSSE)),
		}
		res, err := svc.streamNativeAnthropicToChat(context.Background(), c, resp, "kimi-k2", "kimi-k2", "kimi-k2", time.Now())
		require.NoError(t, err)
		require.NotNil(t, res)
		require.True(t, failWriter.failed)
		require.True(t, res.ClientDisconnect, "[DONE] write error must set ClientDisconnect=true")
		require.False(t, res.SucceededForScheduling())
		require.Equal(t, 25, res.Usage.InputTokens, "accumulated input usage must be retained for billing")
		require.Equal(t, 35, res.Usage.OutputTokens, "accumulated output usage must be retained for billing")
	})

	t.Run("raw_chat_messages_chat_and_responses_chat_error_or_invalid_finish_before_done_stay_neutral", func(t *testing.T) {
		// 1. openAIRawStreamTerminalState
		for _, tc := range []struct {
			name  string
			lines []string
			want  string
		}{
			{
				name:  "error_payload_before_done",
				lines: []string{`data: {"error":{"type":"server_error","message":"overloaded"}}`, `data: [DONE]`},
				want:  "",
			},
			{
				name:  "event_error_before_done",
				lines: []string{`event: error`, `data: {"message":"boom"}`, `data: [DONE]`},
				want:  "",
			},
			{
				name:  "invalid_finish_reason_error_before_done",
				lines: []string{`data: {"id":"c1","choices":[{"delta":{},"finish_reason":"error"}]}`, `data: [DONE]`},
				want:  "",
			},
			{
				name:  "invalid_finish_reason_cancelled_before_done",
				lines: []string{`data: {"id":"c1","choices":[{"delta":{},"finish_reason":"cancelled"}]}`, `data: [DONE]`},
				want:  "",
			},
			{
				name:  "valid_stop_without_done",
				lines: []string{`data: {"id":"c1","choices":[{"delta":{},"finish_reason":"stop"}]}`},
				want:  "stop",
			},
			{
				name:  "valid_tool_calls_with_done",
				lines: []string{`data: {"id":"c1","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`, `data: [DONE]`},
				want:  "[DONE]",
			},
		} {
			t.Run("raw_"+tc.name, func(t *testing.T) {
				var st openAIRawStreamTerminalState
				for _, line := range tc.lines {
					if payload, ok := extractOpenAISSEDataLine(line); ok {
						st.ObserveDataLine(strings.TrimSpace(payload))
					} else {
						st.ObserveNonDataLine(line)
					}
				}
				require.Equal(t, tc.want, st.TerminalEvent())
				require.Equal(t, tc.want != "", (&OpenAIForwardResult{Stream: true, UpstreamTerminalEvent: st.TerminalEvent()}).SucceededForScheduling())
			})
		}

		// 2. handleAnthropicFromRawChatCompletionsStream & handleResponsesFromChatCompletionsStream
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		for _, tc := range []struct {
			name     string
			sse      string
			wantTerm string
		}{
			{
				name: "error_json_before_done",
				sse: "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" +
					"data: {\"error\":{\"type\":\"server_error\",\"message\":\"upstream failed\"}}\n\n" +
					"data: [DONE]\n\n",
				wantTerm: "",
			},
			{
				name: "invalid_finish_reason_before_done",
				sse: "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" +
					"data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"error\"}]}\n\n" +
					"data: [DONE]\n\n",
				wantTerm: "",
			},
			{
				name: "valid_length_finish_with_done",
				sse: "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" +
					"data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"length\"}]}\n\n" +
					"data: [DONE]\n\n",
				wantTerm: "[DONE]",
			},
		} {
			t.Run("messages_chat_"+tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(tc.sse)),
				}
				res, err := svc.handleAnthropicFromRawChatCompletionsStream(resp, c, "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now())
				require.NoError(t, err)
				require.NotNil(t, res)
				require.Equal(t, tc.wantTerm, res.UpstreamTerminalEvent)
				require.Equal(t, tc.wantTerm != "", res.SucceededForScheduling())
			})

			t.Run("responses_chat_fallback_"+tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(tc.sse)),
				}
				res, err := svc.streamChatCompletionsAsResponses(c, resp, "gpt-5.4", "gpt-5.4", "gpt-5.4", nil, nil, time.Now(), openAIResponsesChatToolMapping{})
				require.NoError(t, err)
				require.NotNil(t, res)
				require.Equal(t, tc.wantTerm, res.UpstreamTerminalEvent)
				require.Equal(t, tc.wantTerm != "", res.SucceededForScheduling())
			})
		}
		_ = apicompat.ChatCompletionsChunk{}
	})
}

// ---------------------------------------------------------------------------
// Polish #6: HTTP bridge joins fired drain-timer callback before returning
// ---------------------------------------------------------------------------

type polish6SlowCloseBody struct {
	firstFrame   []byte
	sentFirst    bool
	unblockRead  chan struct{}
	closeOnce    sync.Once
	onCloseDone  func()
	closeDelay   time.Duration
}

func (b *polish6SlowCloseBody) Read(p []byte) (int, error) {
	if !b.sentFirst {
		b.sentFirst = true
		n := copy(p, b.firstFrame)
		return n, nil
	}
	<-b.unblockRead
	return 0, io.ErrClosedPipe
}

func (b *polish6SlowCloseBody) Close() error {
	b.closeOnce.Do(func() {
		// Unblock Read() immediately so the main SSE loop exits and enters
		// defer stopDrainTimer() while this drain-timer callback is STILL running.
		close(b.unblockRead)
		time.Sleep(b.closeDelay)
		if b.onCloseDone != nil {
			b.onCloseDone()
		}
	})
	return nil
}

func TestV12Fix_Polish6_HTTPBridgeDrainTimerCallbackJoinedBeforeReturn(t *testing.T) {
	gin.SetMode(gin.TestMode)

	origDrain := openAIWSCancelDrainTimeout
	openAIWSCancelDrainTimeout = 20 * time.Millisecond
	t.Cleanup(func() { openAIWSCancelDrainTimeout = origDrain })

	// Intentionally non-atomic boolean written by the drain timer's Close()
	// callback and read immediately after ProxyResponsesWebSocketFromClient
	// returns: under -race, returning before the timer callback completes would
	// both fail the assertion AND trigger a data race!
	callbackFinished := false
	slowBody := &polish6SlowCloseBody{
		firstFrame:  []byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_p6\",\"model\":\"gpt-5.4\"}}\n\n"),
		unblockRead: make(chan struct{}),
		closeDelay:  60 * time.Millisecond,
		onCloseDone: func() {
			callbackFinished = true
		},
	}

	upstream := &p19StreamingHTTPUpstream{
		doFn: func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       slowBody,
			}, nil
		},
	}

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeHTTPBridge
	cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

	svc := &OpenAIGatewayService{
		cfg:                cfg,
		httpUpstream:       upstream,
		openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
		openaiWSStateStore: NewOpenAIWSStateStore(nil),
	}
	account := &Account{
		ID:          96096,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://bridge.invalid"},
		Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeHTTPBridge},
		Concurrency: 2,
		Status:      StatusActive,
		Schedulable: true,
	}

	reqCtx, cancelReq := context.WithCancel(context.Background())
	serverErr := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			serverErr <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, firstMsg, err := ReadOpenAIWSClientMessage(r.Context(), conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
		if err != nil {
			serverErr <- err
			return
		}
		clientReader := NewOpenAIWSClientReader(conn)
		clientReader.start()
		defer func() {
			_ = conn.CloseNow()
			clientReader.Wait()
		}()
		turnCtx := WithOpenAIWSClientReader(reqCtx, clientReader)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = r.WithContext(turnCtx)
		hooks := &OpenAIWSIngressHooks{
			InitialRequestModel:    "gpt-5.4",
			ClientLifecycleContext: turnCtx,
		}
		serverErr <- svc.ProxyResponsesWebSocketFromClient(turnCtx, c, conn, account, "sk-test", firstMsg, hooks)
	}))
	defer srv.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDial()
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"join drain timer","stream":true}`)))
	_, created, err := clientConn.Read(dialCtx)
	require.NoError(t, err)
	require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())

	// Trigger plain cancellation -> arms 20ms drain timer -> fires slowBody.Close()
	// which unblocks Read() immediately and sleeps 60ms before setting callbackFinished=true.
	cancelReq()

	select {
	case err := <-serverErr:
		require.Error(t, err)
		require.True(t, callbackFinished, "HTTP bridge must join fired drain-timer callback before returning")
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP bridge did not exit after drain timer fired")
	}
}
