package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ---------------------------------------------------------------------------
// V12-R06: Native WS multi-turn does NOT replay first frame / prewarm skipped
// ---------------------------------------------------------------------------

func TestV12R06_OpenAIWSNativeMultiTurnSkipsPrewarmAndFirstFrameReplay(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("performOpenAIWSGeneratePrewarm skips already-initialized connection", func(t *testing.T) {
		blockConn := &openAIWSBlockingConn{readDelay: 200 * time.Millisecond}
		wsConn := newOpenAIWSConn("r06-conn", 101, blockConn, nil)
		lease := &openAIWSConnLease{accountID: 101, conn: wsConn}
		require.False(t, lease.IsInitialized(), "fresh connection must not be initialized yet")

		// Mark connection initialized via initial response.create.
		wsConn.writeMu.Lock()
		wsConn.recordInitialWebSearch([]byte(`{"type":"response.create","model":"gpt-5.4","input":"hello"}`))
		wsConn.writeMu.Unlock()
		require.True(t, lease.IsInitialized(), "connection must report initialized after first response.create")

		cfg := &config.Config{}
		cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		svc := &OpenAIGatewayService{cfg: cfg}
		account := &Account{ID: 101, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

		start := time.Now()
		err := svc.performOpenAIWSGeneratePrewarm(
			context.Background(),
			lease,
			OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2},
			map[string]any{"type": "response.create", "model": "gpt-5.4"},
			"",
			map[string]any{"model": "gpt-5.4"},
			account,
			nil,
			0,
		)
		require.NoError(t, err)
		require.Less(t, time.Since(start), 50*time.Millisecond, "prewarm must return immediately without writing/reading on an already-initialized connection")
	})

	t.Run("native ctx_pool multi-turn sends each turn once and fresh reconnect initializes normally", func(t *testing.T) {
		var (
			mu          sync.Mutex
			connCounter atomic.Int32
			framesByCon = make(map[int32][]string)
		)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cid := connCounter.Add(1)
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			turnIdx := 0
			for {
				_, data, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				turnIdx++
				mu.Lock()
				framesByCon[cid] = append(framesByCon[cid], string(data))
				mu.Unlock()
				respID := fmt.Sprintf("resp_c%d_t%d", cid, turnIdx)
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"model":"gpt-5.4"}}`, respID)))
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.output_text.delta","response_id":%q,"delta":"ok-%d"}`, respID, turnIdx)))
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"model":"gpt-5.4","usage":{"input_tokens":5,"output_tokens":2}}}`, respID)))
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
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          606,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": upstream.URL},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
			Concurrency: 2,
			Status:      StatusActive,
			Schedulable: true,
		}

		runSession := func(turns []string) []*OpenAIForwardResult {
			var (
				resMu   sync.Mutex
				results []*OpenAIForwardResult
			)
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
					InitialRequestModel: "gpt-5.4",
					AfterTurn: func(_ int, res *OpenAIForwardResult, turnErr error) {
						if turnErr == nil && res != nil {
							resMu.Lock()
							results = append(results, res)
							resMu.Unlock()
						}
					},
				}
				serverErr <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "sk-test", firstMsg, hooks)
			}))
			defer srv.Close()

			dialCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()

			for _, frame := range turns {
				require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(frame)))
				for {
					_, msg, err := clientConn.Read(dialCtx)
					require.NoError(t, err)
					if gjson.GetBytes(msg, "type").String() == "response.completed" {
						break
					}
				}
			}
			_ = clientConn.Close(coderws.StatusNormalClosure, "done")
			select {
			case <-serverErr:
			case <-time.After(3 * time.Second):
				t.Fatal("proxy did not exit")
			}
			resMu.Lock()
			defer resMu.Unlock()
			return append([]*OpenAIForwardResult(nil), results...)
		}

		// Session 1: 2 turns on same WS connection.
		res1 := runSession([]string{
			`{"type":"response.create","model":"gpt-5.4","input":"turn-one-unique","stream":true}`,
			`{"type":"response.create","model":"gpt-5.4","input":"turn-two-unique","stream":true}`,
		})
		require.Len(t, res1, 2)
		for i, r := range res1 {
			require.NotNil(t, r.FirstTokenMs, "turn %d must record TTFT", i+1)
		}

		// Session 2: fresh reconnected session initializes properly with its own first frame.
		res2 := runSession([]string{
			`{"type":"response.create","model":"gpt-5.4","input":"reconnect-turn-one","stream":true}`,
		})
		require.Len(t, res2, 1)
		require.NotNil(t, res2[0].FirstTokenMs)

		mu.Lock()
		defer mu.Unlock()
		var allFrames []string
		for _, frames := range framesByCon {
			allFrames = append(allFrames, frames...)
		}
		require.Len(t, allFrames, 3, "exact 3 business turns across 2 sessions, never replaying first frame")
		require.Contains(t, allFrames[0], "turn-one-unique")
		require.Contains(t, allFrames[1], "turn-two-unique")
		require.NotContains(t, allFrames[1], "turn-one-unique")
		require.Contains(t, allFrames[2], "reconnect-turn-one")
	})
}

// ---------------------------------------------------------------------------
// V12-R38: WS ingress lease lifecycle vs client lifecycle separation
// ---------------------------------------------------------------------------

func TestV12R38_OpenAIWSDownstreamWriteSurvivesLeaseLoss(t *testing.T) {
	t.Run("lease cancellation preserves bounded downstream write via ClientLifecycleContext", func(t *testing.T) {
		clientCtx, cancelClient := context.WithCancelCause(context.Background())
		defer cancelClient(nil)
		leaseCtx, cancelLease := context.WithCancelCause(clientCtx)
		cancelLease(ErrOpenAIWSIngressLeaseLost)

		hooks := &OpenAIWSIngressHooks{ClientLifecycleContext: clientCtx}
		writeCtx, cancelWrite := newOpenAIWSDownstreamWriteContext(leaseCtx, hooks, 2*time.Second)
		defer cancelWrite()

		require.NoError(t, writeCtx.Err(), "downstream write context must remain alive after lease loss")
		deadline, hasDeadline := writeCtx.Deadline()
		require.True(t, hasDeadline)
		require.WithinDuration(t, time.Now().Add(2*time.Second), deadline, 500*time.Millisecond)

		// Direct client/server cancellation MUST propagate immediately.
		clientGone := errors.New("client disconnected")
		cancelClient(clientGone)
		require.ErrorIs(t, writeCtx.Err(), context.Canceled)
		require.ErrorIs(t, context.Cause(writeCtx), clientGone)
	})

	t.Run("nil hooks falls back to controlCtx with bounded timeout", func(t *testing.T) {
		controlCtx, cancelControl := context.WithCancel(context.Background())
		writeCtx, cancelWrite := newOpenAIWSDownstreamWriteContext(controlCtx, nil, time.Second)
		defer cancelWrite()

		require.NoError(t, writeCtx.Err())
		_, hasDeadline := writeCtx.Deadline()
		require.True(t, hasDeadline)

		cancelControl()
		require.ErrorIs(t, writeCtx.Err(), context.Canceled)
	})

	t.Run("end-to-end ctx_pool lease loss sends protocol terminal event first then 1013 close using ClientLifecycleContext", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		unblockUpstream := make(chan struct{})
		defer close(unblockUpstream)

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
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_r38_e2e","model":"gpt-5.4"}}`))
			<-unblockUpstream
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
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          3801,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": upstream.URL},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
			Concurrency: 1,
			Status:      StatusActive,
			Schedulable: true,
		}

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
			proxyErr := svc.ProxyResponsesWebSocketFromClient(leaseCtx, c, conn, account, "sk-test", firstMsg, hooks)
			if errors.Is(proxyErr, ErrOpenAIWSIngressLeaseLost) {
				_ = conn.Close(coderws.StatusTryAgainLater, "websocket ingress capacity lease lost; please reconnect")
			}
			serverErr <- proxyErr
		}))
		defer srv.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelDial()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"lease loss e2e","stream":true}`)))
		_, created, err := clientConn.Read(dialCtx)
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())

		// Trigger lease loss while ClientLifecycleContext stays alive.
		cancelLease(ErrOpenAIWSIngressLeaseLost)

		// 1st frame after lease loss MUST be the protocol terminal event (response.failed) written via ClientLifecycleContext!
		_, terminal, err := clientConn.Read(dialCtx)
		require.NoError(t, err, "terminal event must be written via ClientLifecycleContext before 1013 close")
		require.Equal(t, "response.failed", gjson.GetBytes(terminal, "type").String())

		// 2nd frame MUST be 1013 TryAgainLater with exact reason!
		_, _, err = clientConn.Read(dialCtx)
		var closeErr coderws.CloseError
		require.ErrorAs(t, err, &closeErr)
		require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
		require.Equal(t, "websocket ingress capacity lease lost; please reconnect", closeErr.Reason)

		select {
		case pErr := <-serverErr:
			require.ErrorIs(t, pErr, ErrOpenAIWSIngressLeaseLost)
		case <-time.After(3 * time.Second):
			t.Fatal("proxy did not exit cleanly after lease loss")
		}
	})
}

// ---------------------------------------------------------------------------
// V12-R54: WithoutCancel bounded cancel drain preserves observed usage
// ---------------------------------------------------------------------------

func TestV12R54_OpenAIWSCancelDrainWithoutCancelPreservesUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	origDrain := openAIWSCancelDrainTimeout
	openAIWSCancelDrainTimeout = 250 * time.Millisecond
	t.Cleanup(func() { openAIWSCancelDrainTimeout = origDrain })

	t.Run("ctx_pool client cancel drains delayed terminal usage via WithoutCancel", func(t *testing.T) {
		deltaReceived := make(chan struct{})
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
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_r54_drain","model":"gpt-5.4"}}`))
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.output_text.delta","response_id":"resp_r54_drain","delta":"partial"}`))
			<-releaseCompleted
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_r54_drain","model":"gpt-5.4","usage":{"input_tokens":42,"output_tokens":17}}}`))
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
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          5401,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": upstream.URL},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
			Concurrency: 1,
			Status:      StatusActive,
			Schedulable: true,
		}

		reqCtx, cancelReq := context.WithCancel(context.Background())
		var (
			afterMu      sync.Mutex
			afterResult  *OpenAIForwardResult
			afterErr     error
			afterCalls   int
		)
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
					afterMu.Lock()
					afterCalls++
					afterResult = res
					afterErr = turnErr
					afterMu.Unlock()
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

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"drain test","stream":true}`)))
		for {
			_, msg, err := clientConn.Read(dialCtx)
			require.NoError(t, err)
			if gjson.GetBytes(msg, "type").String() == "response.output_text.delta" {
				close(deltaReceived)
				break
			}
		}

		// Cancel request mid-turn, then emit delayed terminal event within drain window.
		cancelReq()
		time.Sleep(30 * time.Millisecond)
		close(releaseCompleted)

		select {
		case err := <-serverErr:
			require.Error(t, err)
		case <-time.After(3 * time.Second):
			t.Fatal("proxy did not exit after cancel drain")
		}

		afterMu.Lock()
		defer afterMu.Unlock()
		require.Equal(t, 1, afterCalls, "AfterTurn must run exactly once (no double billing)")
		require.Error(t, afterErr)
		require.NotNil(t, afterResult, "observed usage from bounded drain must be preserved")
		require.True(t, afterResult.ClientDisconnect, "drain result must set ClientDisconnect=true")
		require.False(t, afterResult.SucceededForScheduling(), "ClientDisconnect turn must not clear model transient streak")
		require.Equal(t, 42, afterResult.Usage.InputTokens)
		require.Equal(t, 17, afterResult.Usage.OutputTokens)
	})

	t.Run("bounded drain stops promptly when upstream stalls past timeout", func(t *testing.T) {
		unblockUpstream := make(chan struct{})
		defer close(unblockUpstream)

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
			_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_r54_stall","model":"gpt-5.4"}}`))
			<-unblockUpstream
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
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          5402,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": upstream.URL},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
			Concurrency: 1,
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

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"stall test","stream":true}`)))
		_, msg, err := clientConn.Read(dialCtx)
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(msg, "type").String())

		start := time.Now()
		cancelReq()
		select {
		case err := <-serverErr:
			require.Error(t, err)
			require.Less(t, time.Since(start), 1500*time.Millisecond, "drain must be bounded by openAIWSCancelDrainTimeout")
		case <-time.After(3 * time.Second):
			t.Fatal("stalled cancel drain hung past timeout")
		}
	})
}

// ---------------------------------------------------------------------------
// V12-R55: Shared immutable replay payload & 128-turn <=32MiB allocation cap
// ---------------------------------------------------------------------------

func TestV12R55_OpenAIWSReplayImmutableBodiesAndAllocationCap(t *testing.T) {
	t.Run("collector returns independent headers sharing immutable body slices", func(t *testing.T) {
		collector := &openAIWSToolCallReplayCollector{}
		collector.AddEvent("response.output_item.done", []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"c1","name":"tool","arguments":"{}"}}`))
		collector.AddEvent("response.output_item.done", []byte(`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`))

		items1 := collector.Items()
		items2 := collector.Items()
		require.Len(t, items1, 1)
		require.Len(t, items2, 1)
		require.NotSame(t, unsafe.SliceData(items1), unsafe.SliceData(items2), "caller headers must be independent")
		require.Same(t, unsafe.SliceData(items1[0]), unsafe.SliceData(items2[0]), "immutable body bytes must be shared")

		// Mutating caller header does not affect collector.
		items1[0] = json.RawMessage(`{"mutated":true}`)
		require.Contains(t, string(collector.Items()[0]), `"call_id":"c1"`)

		all1 := collector.AllItems()
		all2 := collector.AllItems()
		require.Len(t, all1, 2)
		require.NotSame(t, unsafe.SliceData(all1), unsafe.SliceData(all2))
		require.Same(t, unsafe.SliceData(all1[1]), unsafe.SliceData(all2[1]))
	})

	t.Run("rejects malformed and truncated JSON objects and arrays", func(t *testing.T) {
		malformed := []string{
			`{"input":[{"type":"input_text","text":"truncated"}`,
			`{"input":{"type":"message","content":"unclosed"`,
			`{"input":[{"type":"input_text"},]}`,
			`{"input":[1,2`,
		}
		for _, raw := range malformed {
			items, exists, err := openAIWSExtractNormalizedInputSequence([]byte(raw))
			require.Errorf(t, err, "malformed input must fail: %s", raw)
			require.True(t, exists)
			require.Nil(t, items)
		}
	})

	t.Run("128-turn replay stays within 32MiB allocation cap", func(t *testing.T) {
		const turns = 128
		const itemBytes = 4096
		filler := strings.Repeat("x", itemBytes)
		turnPayloads := make([][]byte, turns)
		for turn := 1; turn <= turns; turn++ {
			if turn == 1 {
				turnPayloads[turn-1] = []byte(fmt.Sprintf(
					`{"type":"response.create","model":"gpt-5.5","stream":true,"input":[{"type":"input_text","text":"turn-1-%s"}]}`,
					filler,
				))
			} else {
				// Each continuation turn resolves the previous turn's function_call so
				// historical tool calls stay valid and accumulate across all 128 turns.
				turnPayloads[turn-1] = []byte(fmt.Sprintf(
					`{"type":"response.create","model":"gpt-5.5","stream":true,"input":[{"type":"function_call_output","call_id":"c%d","output":"turn-%d-%s"}]}`,
					turn-1, turn, filler,
				))
			}
		}

		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)

		var history []json.RawMessage
		historyExists := false
		for turn := 1; turn <= turns; turn++ {
			seq, exists, err := buildOpenAIWSReplayInputSequence(history, historyExists, turnPayloads[turn-1], true)
			require.NoError(t, err)
			require.True(t, exists)
			collector := &openAIWSToolCallReplayCollector{}
			collector.AddEvent("response.output_item.done", []byte(fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"c%d","name":"tool","arguments":"{}"}}`, turn)))
			history = combineOpenAIWSReplayItems(seq, collector.Items())
			historyExists = true
		}

		runtime.ReadMemStats(&after)
		require.Len(t, history, turns*2)
		allocBytes := after.TotalAlloc - before.TotalAlloc
		const maxAllowedBytes = 32 * 1024 * 1024
		require.LessOrEqual(t, allocBytes, uint64(maxAllowedBytes),
			"128-turn shared replay state exceeded 32MiB budget: got %d bytes", allocBytes)
	})
}

// ---------------------------------------------------------------------------
// V12-R65: ConcurrencyService WS Ingress Lease TTL / Renew / Exactly-Once
// ---------------------------------------------------------------------------

type mockWSIngressConcurrencyCache struct {
	ConcurrencyCache
	mu            sync.Mutex
	active        map[string]bool
	maxConns      int
	acquireErr    error
	refreshCount  atomic.Int32
	failRefreshAt int32
	releaseCount  atomic.Int32
	refreshCh     chan struct{}
}

func (m *mockWSIngressConcurrencyCache) AcquireWSIngressSlot(_ context.Context, _ int64, maxConns int, requestID string, _ int) (bool, error) {
	if m.acquireErr != nil {
		return false, m.acquireErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == nil {
		m.active = make(map[string]bool)
	}
	if len(m.active) >= maxConns {
		return false, nil
	}
	m.active[requestID] = true
	return true, nil
}

func (m *mockWSIngressConcurrencyCache) RefreshWSIngressSlot(_ context.Context, _ int64, requestID string, _ int) (bool, error) {
	n := m.refreshCount.Add(1)
	if m.refreshCh != nil {
		select {
		case m.refreshCh <- struct{}{}:
		default:
		}
	}
	if m.failRefreshAt > 0 && n >= m.failRefreshAt {
		return false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[requestID], nil
}

func (m *mockWSIngressConcurrencyCache) ReleaseWSIngressSlot(_ context.Context, _ int64, requestID string) error {
	m.releaseCount.Add(1)
	m.mu.Lock()
	delete(m.active, requestID)
	m.mu.Unlock()
	return nil
}

func TestV12R65_ConcurrencyServiceAcquireWSIngressLeaseLifecycle(t *testing.T) {
	origTTL, origRenew, origOp := wsIngressLeaseTTL, wsIngressLeaseRenewInterval, wsIngressLeaseOpTimeout
	wsIngressLeaseTTL = 2 * time.Second
	wsIngressLeaseRenewInterval = 25 * time.Millisecond
	wsIngressLeaseOpTimeout = 500 * time.Millisecond
	t.Cleanup(func() {
		wsIngressLeaseTTL = origTTL
		wsIngressLeaseRenewInterval = origRenew
		wsIngressLeaseOpTimeout = origOp
	})

	t.Run("disabled when maxConns <= 0", func(t *testing.T) {
		svc := NewConcurrencyService(nil)
		ctx := context.Background()
		leaseCtx, release, acquired, err := svc.AcquireWSIngressLease(ctx, 100, 0)
		require.NoError(t, err)
		require.True(t, acquired)
		require.Equal(t, ctx, leaseCtx)
		release()
	})

	t.Run("unsupported cache fails closed", func(t *testing.T) {
		svc := NewConcurrencyService(nil)
		_, _, acquired, err := svc.AcquireWSIngressLease(context.Background(), 100, 64)
		require.ErrorIs(t, err, ErrWSIngressLeaseUnsupported)
		require.False(t, acquired)
	})

	t.Run("renews periodically, cancels leaseCtx on loss without canceling parent, releases exactly once", func(t *testing.T) {
		cache := &mockWSIngressConcurrencyCache{
			failRefreshAt: 3,
			refreshCh:     make(chan struct{}, 10),
		}
		svc := NewConcurrencyService(cache)
		parentCtx := context.Background()

		leaseCtx, release, acquired, err := svc.AcquireWSIngressLease(parentCtx, 88, 1)
		require.NoError(t, err)
		require.True(t, acquired)

		// Second concurrent lease rejected while cap=1.
		_, _, acquired2, err2 := svc.AcquireWSIngressLease(parentCtx, 88, 1)
		require.NoError(t, err2)
		require.False(t, acquired2)

		select {
		case <-leaseCtx.Done():
			require.ErrorIs(t, context.Cause(leaseCtx), ErrOpenAIWSIngressLeaseLost)
			require.NoError(t, parentCtx.Err(), "parent client lifecycle context must stay alive on lease loss")
		case <-time.After(2 * time.Second):
			t.Fatal("leaseCtx was not canceled after refresh returned false")
		}
		require.GreaterOrEqual(t, cache.refreshCount.Load(), int32(3))

		// Concurrent multi-release must execute exactly once.
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				release()
			}()
		}
		wg.Wait()
		require.Equal(t, int32(1), cache.releaseCount.Load(), "lease must be released exactly once")
	})
}

// ---------------------------------------------------------------------------
// V12-R67: Exact client disconnect classification (Windows & POSIX vs 1008)
// ---------------------------------------------------------------------------

func TestV12R67_OpenAIWSClientDisconnectErrorClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"windows forcibly closed", errors.New("read tcp: wsarecv: An existing connection was forcibly closed by the remote host."), true},
		{"windows established connection aborted", errors.New("write tcp: wsasend: An established connection was aborted by the software in your host machine."), true},
		{"windows WSAECONNRESET", errors.New("wsarecv: WSAECONNRESET"), true},
		{"windows WSAECONNABORTED", errors.New("wsasend: WSAECONNABORTED"), true},
		{"posix ECONNRESET", fmt.Errorf("read: %w", syscall.ECONNRESET), true},
		{"posix EPIPE", fmt.Errorf("write: %w", syscall.EPIPE), true},
		{"net.ErrClosed", fmt.Errorf("closed: %w", net.ErrClosed), true},
		{"status normal closure 1000", coderws.CloseError{Code: coderws.StatusNormalClosure}, true},
		{"status policy violation 1008 is NOT benign disconnect", coderws.CloseError{Code: coderws.StatusPolicyViolation, Reason: "An existing connection was forcibly closed by the remote host"}, false},
		{"OpenAIWSClientCloseError 1008 is NOT benign disconnect", NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "connection reset by peer", nil), false},
		{"generic upstream error", errors.New("upstream 502 bad gateway"), false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isOpenAIWSClientDisconnectError(tc.err))
		})
	}
}

// ---------------------------------------------------------------------------
// V12-R72: Subsequent turn model inheritance, usage aliases & ResponseHeaders
// ---------------------------------------------------------------------------

func TestV12R72_OpenAIWSSubsequentTurnInheritsModelAndUsageAliases(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("openAIUsageFromGJSON parses cache and image aliases", func(t *testing.T) {
		raw := []byte(`{"usage":{"input_tokens":100,"output_tokens":25,"cache_read_input_tokens":60,"cache_creation_tokens":15,"input_tokens_details":{"image_tokens":12}}}`)
		u, ok := openAIUsageFromGJSON(gjson.GetBytes(raw, "usage"))
		require.True(t, ok)
		require.Equal(t, 100, u.InputTokens)
		require.Equal(t, 25, u.OutputTokens)
		require.Equal(t, 60, u.CacheReadInputTokens)
		require.Equal(t, 15, u.CacheCreationInputTokens)
		require.Equal(t, 12, u.ImageInputTokens)

		raw2 := []byte(`{"usage":{"prompt_tokens":80,"completion_tokens":10,"cache_read_tokens":40,"cache_creation_input_tokens":5}}`)
		u2, ok2 := openAIUsageFromGJSON(gjson.GetBytes(raw2, "usage"))
		require.True(t, ok2)
		require.Equal(t, 80, u2.InputTokens)
		require.Equal(t, 10, u2.OutputTokens)
		require.Equal(t, 40, u2.CacheReadInputTokens)
		require.Equal(t, 5, u2.CacheCreationInputTokens)
	})

	t.Run("ctx_pool turn 2 omitting model inherits turn 1 model and propagates headers and usage", func(t *testing.T) {
		var (
			mu       sync.Mutex
			received []string
		)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("x-codex-primary-used-percent", "37")
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			turn := 0
			for {
				_, data, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				turn++
				mu.Lock()
				received = append(received, string(data))
				mu.Unlock()
				respID := fmt.Sprintf("resp_r72_%d", turn)
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"model":"gpt-5.4-codex","usage":{"input_tokens":20,"output_tokens":7,"cache_read_input_tokens":8}}}`, respID)))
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
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:       7201,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":       "sk-test",
				"base_url":      upstream.URL,
				"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4-codex"},
			},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
			Concurrency: 1,
			Status:      StatusActive,
			Schedulable: true,
		}

		var (
			resMu   sync.Mutex
			results []*OpenAIForwardResult
		)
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
				InitialRequestModel: "gpt-5.4",
				AfterTurn: func(_ int, res *OpenAIForwardResult, turnErr error) {
					if turnErr == nil && res != nil {
						resMu.Lock()
						results = append(results, res)
						resMu.Unlock()
					}
				},
			}
			serverErr <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "sk-test", firstMsg, hooks)
		}))
		defer srv.Close()

		dialCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		// Turn 1 declares model; Turn 2 omits model.
		for _, payload := range []string{
			`{"type":"response.create","model":"gpt-5.4","input":"turn 1","stream":true}`,
			`{"type":"response.create","input":"turn 2 without model","stream":true}`,
		} {
			require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(payload)))
			_, msg, err := clientConn.Read(dialCtx)
			require.NoError(t, err)
			require.Equal(t, "response.completed", gjson.GetBytes(msg, "type").String())
		}
		_ = clientConn.Close(coderws.StatusNormalClosure, "done")
		select {
		case <-serverErr:
		case <-time.After(3 * time.Second):
			t.Fatal("proxy did not exit")
		}

		mu.Lock()
		require.Len(t, received, 2)
		require.Equal(t, "gpt-5.4-codex", gjson.Get(received[0], "model").String())
		require.Equal(t, "gpt-5.4-codex", gjson.Get(received[1], "model").String(), "turn 2 must inherit and map ingress model")
		mu.Unlock()

		resMu.Lock()
		defer resMu.Unlock()
		require.Len(t, results, 2)
		for idx, res := range results {
			require.Equal(t, "gpt-5.4", res.Model, "turn %d model", idx+1)
			require.Equal(t, "gpt-5.4-codex", res.UpstreamModel, "turn %d upstream model", idx+1)
			require.Equal(t, 8, res.Usage.CacheReadInputTokens, "turn %d cache_read_input_tokens", idx+1)
			require.Equal(t, "37", res.ResponseHeaders.Get("x-codex-primary-used-percent"), "turn %d headers", idx+1)
		}
	})
}

// ---------------------------------------------------------------------------
// V12-R76: normalizeOpenAIWSContextWindowBoundary
// ---------------------------------------------------------------------------

func TestV12R76_NormalizeOpenAIWSContextWindowBoundary(t *testing.T) {
	t.Run("same window keeps previous_response_id intact", func(t *testing.T) {
		payload := []byte(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_1","client_metadata":{"x-codex-window-id":"win-1"},"input":"next"}`)
		out, winID, broke := normalizeOpenAIWSContextWindowBoundary(payload, "win-1")
		require.False(t, broke)
		require.Equal(t, "win-1", winID)
		require.Equal(t, "resp_1", gjson.GetBytes(out, "previous_response_id").String())
	})

	t.Run("window rollover strips stale previous_response_id", func(t *testing.T) {
		payload := []byte(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_1","client_metadata":{"x-codex-window-id":"win-2"},"input":"fresh window"}`)
		out, winID, broke := normalizeOpenAIWSContextWindowBoundary(payload, "win-1")
		require.True(t, broke)
		require.Equal(t, "win-2", winID)
		require.False(t, gjson.GetBytes(out, "previous_response_id").Exists())
	})

	t.Run("window rollover via embedded x-codex-turn-metadata strips stale previous_response_id", func(t *testing.T) {
		payload := []byte(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_1","client_metadata":{"x-codex-turn-metadata":"{\"window_id\":\"win-2\"}"},"input":"fresh window"}`)
		out, winID, broke := normalizeOpenAIWSContextWindowBoundary(payload, "win-1")
		require.True(t, broke)
		require.Equal(t, "win-2", winID)
		require.False(t, gjson.GetBytes(out, "previous_response_id").Exists())
	})

	t.Run("window rollover preserves intact tool-call continuation chain", func(t *testing.T) {
		payload := []byte(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_1","client_metadata":{"x-codex-window-id":"win-2"},"input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)
		out, winID, broke := normalizeOpenAIWSContextWindowBoundary(payload, "win-1")
		require.False(t, broke, "unresolved function_call_output chain must NOT break previous_response_id")
		require.Equal(t, "win-2", winID)
		require.Equal(t, "resp_1", gjson.GetBytes(out, "previous_response_id").String())
	})

	t.Run("window rollover breaks chain when tool call context is already self-contained", func(t *testing.T) {
		payload := []byte(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_1","client_metadata":{"x-codex-window-id":"win-2"},"input":[{"type":"function_call","call_id":"call_1","name":"exec","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)
		out, winID, broke := normalizeOpenAIWSContextWindowBoundary(payload, "win-1")
		require.True(t, broke)
		require.Equal(t, "win-2", winID)
		require.False(t, gjson.GetBytes(out, "previous_response_id").Exists())
	})
}

// ---------------------------------------------------------------------------
// V12-R87: Large first-frame HTTP bridge fallback
// ---------------------------------------------------------------------------

type r87BridgeCaptureUpstream struct {
	hits atomic.Int32
}

func (u *r87BridgeCaptureUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	_, _ = io.ReadAll(req.Body)
	_ = req.Body.Close()
	u.hits.Add(1)
	sse := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_r87_http\",\"model\":\"gpt-5.4\",\"status\":\"in_progress\"}}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_r87_http\",\"model\":\"gpt-5.4\",\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":4}}}\n\n"
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}, nil
}

func (u *r87BridgeCaptureUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func TestV12R87_LargeFirstFrameHTTPBridgeFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModePassthrough
	cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 256
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

	svc := &OpenAIGatewayService{cfg: cfg}
	oauthAcc := &Account{ID: 8701, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	grokAcc := &Account{ID: 8702, Platform: PlatformGrok, Type: AccountTypeOAuth}
	pad := strings.Repeat("a", 400)

	// Safe oversized first frames -> bridge to HTTP.
	for _, tc := range []struct {
		name    string
		account *Account
		payload string
	}{
		{"explicit response.create", oauthAcc, fmt.Sprintf(`{"type":"response.create","model":"gpt-5.4","input":%q}`, pad)},
		{"absent type treated as response.create", oauthAcc, fmt.Sprintf(`{"model":"gpt-5.4","input":%q}`, pad)},
		{"null type treated as response.create", oauthAcc, fmt.Sprintf(`{"type":null,"model":"gpt-5.4","input":%q}`, pad)},
		{"whitespace type treated as response.create", oauthAcc, fmt.Sprintf(`{"type":"   ","model":"gpt-5.4","input":%q}`, pad)},
		{"null previous_response_id allowed", oauthAcc, fmt.Sprintf(`{"type":"response.create","previous_response_id":null,"model":"gpt-5.4","input":%q}`, pad)},
		{"grok large response.create allowed", grokAcc, fmt.Sprintf(`{"type":"response.create","model":"grok-4","input":%q}`, pad)},
	} {
		t.Run("bridge_"+tc.name, func(t *testing.T) {
			raw := []byte(tc.payload)
			require.True(t, svc.shouldBridgeOpenAIWSHTTPFirstFrame(tc.account, raw, len(raw)))
		})
	}

	// Unsafe / non-response.create / below-threshold frames -> MUST NOT bridge.
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{"below threshold", `{"type":"response.create","model":"gpt-5.4","input":"small"}`},
		{"non-response.create session.update", fmt.Sprintf(`{"type":"session.update","session":{"instructions":%q}}`, pad)},
		{"non-response.create response.append", fmt.Sprintf(`{"type":"response.append","input":%q}`, pad)},
		{"duplicate type key rejected", fmt.Sprintf(`{"type":"response.create","type":"session.update","input":%q}`, pad)},
		{"duplicate previous_response_id rejected", fmt.Sprintf(`{"type":"response.create","previous_response_id":"","previous_response_id":"resp_1","input":%q}`, pad)},
		{"non-string type rejected", fmt.Sprintf(`{"type":123,"model":"gpt-5.4","input":%q}`, pad)},
		{"continuation with previous_response_id rejected", fmt.Sprintf(`{"type":"response.create","previous_response_id":"resp_1","model":"gpt-5.4","input":%q}`, pad)},
		{"malformed JSON rejected", fmt.Sprintf(`{"type":"response.create","input":%q`, pad)},
		{"JSON array rejected", fmt.Sprintf(`[%q]`, pad)},
	} {
		t.Run("nobridge_"+tc.name, func(t *testing.T) {
			raw := []byte(tc.payload)
			require.False(t, svc.shouldBridgeOpenAIWSHTTPFirstFrame(oauthAcc, raw, len(raw)))
		})
	}

	t.Run("passthrough mode routes oversized response.create to HTTP bridge while client stays WS", func(t *testing.T) {
		httpUp := &r87BridgeCaptureUpstream{}
		bridgeSvc := &OpenAIGatewayService{
			cfg:                cfg,
			httpUpstream:       httpUp,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          8703,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "tok"},
			Extra:       map[string]any{"openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModePassthrough},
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
			serverErr <- bridgeSvc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "tok", firstMsg, &OpenAIWSIngressHooks{InitialRequestModel: "gpt-5.4"})
		}))
		defer srv.Close()

		dialCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		largeFirst := fmt.Sprintf(`{"type":"response.create","model":"gpt-5.4","input":%q,"stream":true}`, pad)
		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(largeFirst)))

		var sawCompleted bool
		for !sawCompleted {
			_, msg, err := clientConn.Read(dialCtx)
			require.NoError(t, err)
			if gjson.GetBytes(msg, "type").String() == "response.completed" {
				require.Equal(t, "resp_r87_http", gjson.GetBytes(msg, "response.id").String())
				sawCompleted = true
			}
		}
		_ = clientConn.Close(coderws.StatusNormalClosure, "done")
		select {
		case <-serverErr:
		case <-time.After(3 * time.Second):
			t.Fatal("proxy did not exit")
		}
		require.Equal(t, int32(1), httpUp.hits.Load(), "oversized first frame must route through HTTP bridge")
	})
}

// ---------------------------------------------------------------------------
// V12-R93: openAIWSNextAttemptMessage & buildOpenAIWSCurrentTurnRetryPayload
// ---------------------------------------------------------------------------

func TestV12R93_OpenAIWSNextAttemptMessageSafeReplay(t *testing.T) {
	firstMessage := []byte(`{"type":"response.create","model":"gpt-5.4","input":"turn 1"}`)
	firstSnapshot := string(firstMessage)

	t.Run("clones current turn retry payload, strips previous_response_id, restores canonical model without mutating originals", func(t *testing.T) {
		turn2Raw := []byte(`{"type":"response.create","model":"gpt-5.4-codex","previous_response_id":"resp_old","input":[{"type":"input_text","text":"turn 2"}]}`)
		turn2Snapshot := string(turn2Raw)
		replayInput := []json.RawMessage{
			json.RawMessage(`{"type":"input_text","text":"turn 1"}`),
			json.RawMessage(`{"type":"function_call","call_id":"call_1","name":"tool","arguments":"{}"}`),
			json.RawMessage(`{"type":"function_call_output","call_id":"call_1","output":"done"}`),
			json.RawMessage(`{"type":"input_text","text":"turn 2"}`),
		}

		retryPayload, safe, err := buildOpenAIWSCurrentTurnRetryPayload(turn2Raw, replayInput, true, "gpt-5.4")
		require.NoError(t, err)
		require.True(t, safe)
		require.Equal(t, turn2Snapshot, string(turn2Raw), "source turn payload must not be mutated")
		require.False(t, gjson.GetBytes(retryPayload, "previous_response_id").Exists())
		require.Equal(t, "gpt-5.4", gjson.GetBytes(retryPayload, "model").String())

		turnErr := wrapOpenAIWSIngressTurnErrorWithRetry("read_upstream", errors.New("429"), false, retryPayload)
		require.True(t, OpenAIWSIngressHasSafeCurrentTurnReplay(turnErr))
		require.False(t, OpenAIWSIngressTurnWroteDownstream(turnErr))

		nextMsg, ok := openAIWSNextAttemptMessage(firstMessage, turnErr)
		require.True(t, ok)
		require.Equal(t, firstSnapshot, string(firstMessage))
		require.Equal(t, "gpt-5.4", gjson.GetBytes(nextMsg, "model").String())
		require.False(t, gjson.GetBytes(nextMsg, "previous_response_id").Exists())
		require.Len(t, gjson.GetBytes(nextMsg, "input").Array(), 4)

		// Mutating nextMsg must NOT mutate stored retryPayload inside turnErr.
		nextMsg[0] = 'X'
		nextMsg2, ok2 := openAIWSNextAttemptMessage(firstMessage, turnErr)
		require.True(t, ok2)
		require.Equal(t, byte('{'), nextMsg2[0])
	})

	t.Run("rejects incomplete tool-call context", func(t *testing.T) {
		incomplete := []byte(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_old","input":[{"type":"function_call_output","call_id":"orphan_call","output":"res"}]}`)
		_, safe, err := buildOpenAIWSCurrentTurnRetryPayload(incomplete, []json.RawMessage{json.RawMessage(`{"type":"function_call_output","call_id":"orphan_call","output":"res"}`)}, true, "gpt-5.4")
		require.NoError(t, err)
		require.False(t, safe)

		badTurnErr := &openAIWSIngressTurnError{
			stage:        "read_upstream",
			cause:        errors.New("429"),
			retryPayload: incomplete,
		}
		require.False(t, OpenAIWSIngressHasSafeCurrentTurnReplay(badTurnErr))
		_, ok := openAIWSNextAttemptMessage(firstMessage, badTurnErr)
		require.False(t, ok)
	})

	t.Run("forbids replay after downstream output", func(t *testing.T) {
		validRetry := []byte(`{"type":"response.create","model":"gpt-5.4","input":"turn 2"}`)
		postOutputErr := wrapOpenAIWSIngressTurnErrorWithRetry("read_upstream", errors.New("429"), true, validRetry)
		require.True(t, OpenAIWSIngressTurnWroteDownstream(postOutputErr))
		require.False(t, OpenAIWSIngressHasSafeCurrentTurnReplay(postOutputErr))
		_, ok := openAIWSNextAttemptMessage(firstMessage, postOutputErr)
		require.False(t, ok)
	})
}

// ---------------------------------------------------------------------------
// V12-R102: Preemption close-before-cancel, 1s grace, non-blocking for new conn
// ---------------------------------------------------------------------------

type r102RecordingCloser struct {
	oldCtx      context.Context
	closeDelay  time.Duration
	blockUntil  <-chan struct{}
	mu          sync.Mutex
	calls       int
	lastStatus  coderws.StatusCode
	lastReason  string
	ctxAliveAtC bool
	calledCh    chan struct{}
}

func (c *r102RecordingCloser) Close(status coderws.StatusCode, reason string) error {
	c.mu.Lock()
	c.calls++
	c.lastStatus = status
	c.lastReason = reason
	c.ctxAliveAtC = c.oldCtx.Err() == nil
	ch := c.calledCh
	c.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	if c.closeDelay > 0 {
		time.Sleep(c.closeDelay)
	}
	if c.blockUntil != nil {
		<-c.blockUntil
	}
	return nil
}

func (c *r102RecordingCloser) CloseNow() error { return nil }

func TestV12R102_OpenAIWSSessionPreemptionCloseBeforeCancelAndGrace(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("close frame sent BEFORE old ctx cancel and new conn never blocks on slow closer", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		account := &Account{ID: 10201, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		firstMsg := []byte(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pc-r102-a"}`)
		groupID := int64(1020)
		apiKey := &APIKey{ID: 1021, GroupID: &groupID}
		c1, _ := gin.CreateTestContext(httptest.NewRecorder())
		c1.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		c1.Request.Header.Set("session_id", "sess-r102-same")
		c1.Set("api_key", apiKey)

		closer := &r102RecordingCloser{
			closeDelay: 80 * time.Millisecond,
			calledCh:   make(chan struct{}, 2),
		}
		baseCtx := context.Background()
		oldCtx, cleanup1, armed1 := svc.BeginOpenAIWSIngressSessionPreemptionWithClient(baseCtx, c1, account, firstMsg, closer)
		require.True(t, armed1)
		defer cleanup1()
		closer.oldCtx = oldCtx

		// Preempt with second connection in same scope.
		c2, _ := gin.CreateTestContext(httptest.NewRecorder())
		c2.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		c2.Request.Header.Set("session_id", "sess-r102-same")
		c2.Set("api_key", apiKey)

		start := time.Now()
		newCtx, cleanup2, armed2 := svc.BeginOpenAIWSIngressSessionPreemptionWithClient(baseCtx, c2, account, firstMsg, nil)
		elapsed := time.Since(start)
		require.True(t, armed2)
		defer cleanup2()
		require.Less(t, elapsed, 40*time.Millisecond, "new connection must NOT block waiting for old closer")
		require.NoError(t, newCtx.Err())

		select {
		case <-oldCtx.Done():
			require.True(t, IsOpenAIWSSessionPreemptedError(context.Cause(oldCtx)))
		case <-time.After(2 * time.Second):
			t.Fatal("old context was not canceled after preemption")
		}

		closer.mu.Lock()
		defer closer.mu.Unlock()
		require.Equal(t, 1, closer.calls, "preemption must send close frame exactly once")
		require.Equal(t, coderws.StatusTryAgainLater, closer.lastStatus)
		require.Equal(t, "session preempted by a newer connection", closer.lastReason)
		require.True(t, closer.ctxAliveAtC, "old context must still be alive when 1013 close frame is sent")
	})

	t.Run("1s grace cancels old ctx even when closer blocks indefinitely", func(t *testing.T) {
		require.Equal(t, time.Second, openAIWSSessionPreemptCloseGrace)

		svc := &OpenAIGatewayService{}
		account := &Account{ID: 10202, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		firstMsg := []byte(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pc-r102-b"}`)
		groupID := int64(1020)
		apiKey := &APIKey{ID: 1022, GroupID: &groupID}
		c1, _ := gin.CreateTestContext(httptest.NewRecorder())
		c1.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		c1.Request.Header.Set("session_id", "sess-r102-hung")
		c1.Set("api_key", apiKey)

		unblock := make(chan struct{})
		defer close(unblock)
		closer := &r102RecordingCloser{blockUntil: unblock}
		oldCtx, cleanup1, armed1 := svc.BeginOpenAIWSIngressSessionPreemptionWithClient(context.Background(), c1, account, firstMsg, closer)
		require.True(t, armed1)
		defer cleanup1()
		closer.oldCtx = oldCtx

		c2, _ := gin.CreateTestContext(httptest.NewRecorder())
		c2.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		c2.Request.Header.Set("session_id", "sess-r102-hung")
		c2.Set("api_key", apiKey)
		start := time.Now()
		_, cleanup2, armed2 := svc.BeginOpenAIWSIngressSessionPreemptionWithClient(context.Background(), c2, account, firstMsg, nil)
		require.True(t, armed2)
		defer cleanup2()

		select {
		case <-oldCtx.Done():
			require.True(t, IsOpenAIWSSessionPreemptedError(context.Cause(oldCtx)))
			require.GreaterOrEqual(t, time.Since(start), 900*time.Millisecond)
			require.Less(t, time.Since(start), 2*time.Second)
		case <-time.After(3 * time.Second):
			t.Fatal("grace timer did not cancel old ctx when closer hung")
		}
	})
}

// ---------------------------------------------------------------------------
// V12-R103: turnRetry > 0 forces fresh upstream conn & slow-pong tolerance
// ---------------------------------------------------------------------------

func TestV12R103_OpenAIWSTurnRetryForcesFreshConnAndSlowPong(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("turnRetry > 0 forces brand-new upstream conn instead of borrowing second stale pooled conn", func(t *testing.T) {
		var (
			dialCount   atomic.Int32
			connWrites  sync.Map // int32 -> int32
		)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := dialCount.Add(1)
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
				v, _ := connWrites.LoadOrStore(id, new(atomic.Int32))
				v.(*atomic.Int32).Add(1)
				if id <= 2 {
					// Both pre-seeded pooled connections (1 and 2) fail immediately on first read.
					_ = conn.Close(coderws.StatusInternalError, "stale conn")
					_ = conn.CloseNow()
					return
				}
				// Fresh connection 3 succeeds cleanly.
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.created","response":{"id":"resp_r103_fresh","model":"gpt-5.4"}}`))
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_r103_fresh","model":"gpt-5.4","usage":{"input_tokens":5,"output_tokens":2}}}`))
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
		cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 4
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          10301,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": upstream.URL},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool},
			Concurrency: 4,
			Status:      StatusActive,
			Schedulable: true,
		}

		// Pre-seed pool with 2 stale idle connections (conn 1 and conn 2).
		pool := svc.getOpenAIWSConnPool()
		wsURL, err := svc.buildOpenAIResponsesWSURL(account)
		require.NoError(t, err)
		dialReq := openAIWSAcquireRequest{
			Account:      account,
			WSURL:        wsURL,
			Headers:      http.Header{"Authorization": []string{"Bearer sk-test"}},
			ForceNewConn: true,
		}
		lease1, err := pool.Acquire(context.Background(), dialReq)
		require.NoError(t, err)
		lease2, err := pool.Acquire(context.Background(), dialReq)
		require.NoError(t, err)
		lease1.Release()
		lease2.Release()
		require.Equal(t, int32(2), dialCount.Load())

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
			serverErr <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "sk-test", firstMsg, &OpenAIWSIngressHooks{InitialRequestModel: "gpt-5.4"})
		}))
		defer srv.Close()

		dialCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"retry fresh conn","stream":true}`)))
		var sawCompleted bool
		for !sawCompleted {
			_, msg, err := clientConn.Read(dialCtx)
			require.NoError(t, err)
			if gjson.GetBytes(msg, "type").String() == "response.completed" {
				require.Equal(t, "resp_r103_fresh", gjson.GetBytes(msg, "response.id").String())
				sawCompleted = true
			}
		}
		_ = clientConn.Close(coderws.StatusNormalClosure, "done")
		select {
		case <-serverErr:
		case <-time.After(3 * time.Second):
			t.Fatal("proxy did not exit")
		}

		// Retry must force a fresh dial instead of borrowing the second stale pooled conn (conn 2)!
		require.GreaterOrEqual(t, dialCount.Load(), int32(3), "turnRetry>0 must force a fresh dial")
		_, staleConn2Used := connWrites.Load(int32(2))
		require.False(t, staleConn2Used, "turnRetry>0 must NEVER borrow second stale pooled connection")
		var freshWrites int32
		connWrites.Range(func(key, value any) bool {
			if id, ok := key.(int32); ok && id >= 3 {
				freshWrites += value.(*atomic.Int32).Load()
			}
			return true
		})
		require.Equal(t, int32(1), freshWrites, "fresh connection must receive the business request exactly once")
	})

	t.Run("preflight ping uses openAIWSProbePingTO and tolerates slow pong without extra dial", func(t *testing.T) {
		require.Equal(t, 10*time.Second, openAIWSProbePingTO)

		origIdle := openAIWSIngressPreflightPingIdle
		openAIWSIngressPreflightPingIdle = 1 * time.Millisecond
		t.Cleanup(func() { openAIWSIngressPreflightPingIdle = origIdle })

		var dialCount atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dialCount.Add(1)
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			turn := 0
			for {
				_, _, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				turn++
				respID := fmt.Sprintf("resp_ping_%d", turn)
				_ = conn.Write(r.Context(), coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"model":"gpt-5.4","usage":{"input_tokens":3,"output_tokens":1}}}`, respID)))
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
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          10302,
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
			serverErr <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "sk-test", firstMsg, &OpenAIWSIngressHooks{InitialRequestModel: "gpt-5.4"})
		}))
		defer srv.Close()

		dialCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"t1","stream":true}`)))
		_, msg1, err := clientConn.Read(dialCtx)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(msg1, "type").String())

		// Wait > openAIWSIngressPreflightPingIdle so turn 2 triggers preflight ping.
		time.Sleep(15 * time.Millisecond)
		require.NoError(t, clientConn.Write(dialCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"t2","stream":true}`)))
		_, msg2, err := clientConn.Read(dialCtx)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(msg2, "type").String())

		_ = clientConn.Close(coderws.StatusNormalClosure, "done")
		select {
		case <-serverErr:
		case <-time.After(3 * time.Second):
			t.Fatal("proxy did not exit")
		}
		require.Equal(t, int32(1), dialCount.Load(), "healthy preflight ping must reuse the existing upstream connection without extra dial")
	})
}

// ---------------------------------------------------------------------------
// V12-R107 + W3-B1 P1-2/P1-3: Model-aware transient streak & context-window skip
// ---------------------------------------------------------------------------

func TestV12R107_ModelTransientFailureAndScheduleResultSemantics(t *testing.T) {
	t.Run("SucceededForScheduling semantics across terminal events and ClientDisconnect", func(t *testing.T) {
		require.True(t, (&OpenAIForwardResult{}).SucceededForScheduling())
		require.True(t, (&OpenAIForwardResult{UpstreamTerminalEvent: "response.completed"}).SucceededForScheduling())
		require.True(t, (&OpenAIForwardResult{UpstreamTerminalEvent: "response.done"}).SucceededForScheduling())
		require.False(t, (&OpenAIForwardResult{ClientDisconnect: true, UpstreamTerminalEvent: "response.completed"}).SucceededForScheduling())
		require.False(t, (&OpenAIForwardResult{UpstreamTerminalEvent: "response.failed"}).SucceededForScheduling())
		require.False(t, (&OpenAIForwardResult{UpstreamTerminalEvent: "response.incomplete"}).SucceededForScheduling())
		require.False(t, (&OpenAIForwardResult{UpstreamTerminalEvent: "response.cancelled"}).SucceededForScheduling())
		require.False(t, (&OpenAIForwardResult{UpstreamTerminalEvent: "error"}).SucceededForScheduling())
	})

	t.Run("model-aware success clears canonical mapped model streak without affecting other models", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		account := &Account{
			ID:       10701,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"model_mapping": map[string]any{
					"gpt-5.4-public": "gpt-5.4-canonical",
				},
			},
		}
		now := time.Now()
		// 2 failures on gpt-5.4-canonical triggers short cooldown; 2 failures on gpt-5.4-other too.
		svc.recordOpenAIAccountModelTransientFailure(account, CanonicalOpenAIAccountSchedulingModel(account, "gpt-5.4-public"), now)
		svc.recordOpenAIAccountModelTransientFailure(account, CanonicalOpenAIAccountSchedulingModel(account, "gpt-5.4-public"), now.Add(time.Second))
		svc.recordOpenAIAccountModelTransientFailure(account, "gpt-5.4-other", now)
		svc.recordOpenAIAccountModelTransientFailure(account, "gpt-5.4-other", now.Add(time.Second))

		require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.4-public"))
		require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.4-other"))

		// Model-aware success clears gpt-5.4-canonical only.
		svc.ReportOpenAIAccountScheduleResultForAccountWithModel(account, CanonicalOpenAIAccountSchedulingModel(account, "gpt-5.4-public"), true, nil)
		require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.4-public"), "success must clear canonical model transient streak")
		require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.4-other"), "other model on same account must remain isolated")
	})

	t.Run("ShouldSkipOpenAISchedulerFailureReport matches deterministic context-window rejections only", func(t *testing.T) {
		cwErr := wrapOpenAIContextWindowError(errors.New("upstream error: 400 context_length_exceeded"))
		require.True(t, ShouldSkipOpenAISchedulerFailureReport(cwErr))

		normalErr := &UpstreamFailoverError{
			StatusCode:   http.StatusBadGateway,
			ResponseBody: []byte(`{"error":{"code":"server_error","message":"bad gateway"}}`),
		}
		require.False(t, ShouldSkipOpenAISchedulerFailureReport(normalErr))
	})
}
