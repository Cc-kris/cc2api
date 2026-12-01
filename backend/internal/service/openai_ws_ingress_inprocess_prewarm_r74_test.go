package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// pipeListener is a single-use net.Listener. Accept hands out one in-memory
// net.Pipe end and then blocks until Close. It never opens a TCP or Unix socket.
type pipeListener struct {
	conns     chan net.Conn
	done      chan struct{}
	closeOnce sync.Once
}

func newPipeListener(serverEnd net.Conn) *pipeListener {
	l := &pipeListener{conns: make(chan net.Conn, 1), done: make(chan struct{})}
	l.conns <- serverEnd
	return l
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr("in-process-ingress") }

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

// newInProcessIngressClient returns an HTTP client whose only transport is one
// net.Pipe connection served by an http.Server over pipeListener. A second dial
// fails, so the test cannot silently open another connection.
func newInProcessIngressClient(t *testing.T, handler http.Handler) *http.Client {
	t.Helper()
	clientEnd, serverEnd := net.Pipe()
	listener := newPipeListener(serverEnd)
	server := &http.Server{Handler: handler}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = server.Serve(listener)
	}()

	var dialOnce sync.Once
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			var conn net.Conn
			dialOnce.Do(func() { conn = clientEnd })
			if conn == nil {
				return nil, errors.New("in-process ingress accepts exactly one dial")
			}
			return conn, nil
		},
	}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		_ = listener.Close()
		_ = server.Close()
		<-serveDone
	})
	return &http.Client{Transport: transport}
}

func newInProcessIngressFixture(t *testing.T, upstream *openAIWSCaptureConn) (*OpenAIGatewayService, *openAIWSCaptureDialer, *Account) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.StoreDisabledConnMode = openAIWSStoreDisabledConnModeStrict
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	dialer := &openAIWSCaptureDialer{conn: upstream}
	pool := newOpenAIWSConnPool(cfg)
	t.Cleanup(pool.Close)
	pool.setClientDialerForTest(dialer)

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     &httpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}
	account := &Account{
		ID:          1,
		Name:        "in-process-ingress-api-key",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}
	return svc, dialer, account
}

// inProcessIngressHandler accepts the WebSocket upgrade and runs the real
// ProxyResponsesWebSocketFromClient ingress loop with the first client frame.
func inProcessIngressHandler(svc *OpenAIGatewayService, account *Account, newHooks func(*gin.Context) *OpenAIWSIngressHooks, serverErrCh chan<- error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			serverErrCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := r.Clone(r.Context())
		ginCtx.Request = req

		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		msgType, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			serverErrCh <- readErr
			return
		}
		if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
			serverErrCh <- errors.New("unsupported websocket client message type")
			return
		}
		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, newHooks(ginCtx))
	})
}

// dialInProcessIngress performs a real client-side WebSocket Upgrade over the
// in-memory pipe transport.
func dialInProcessIngress(t *testing.T, handler http.Handler) *coderws.Conn {
	t.Helper()
	client := newInProcessIngressClient(t, handler)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, resp, err := coderws.Dial(ctx, "ws://ingress-inprocess.invalid/", &coderws.DialOptions{HTTPClient: client})
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func TestOpenAIWSIngressInProcessRecordsOneOpsFailurePerTurn(t *testing.T) {
	firstTerminal := `{"type":"response.failed","response":{"id":"resp_first","error":{"code":"forbidden","type":"permission_error","message":"first https://fixture.invalid/?api_key=synthetic-secret"}}}`
	secondError := `{"type":"error","error":{"code":"rate_limit_exceeded","type":"rate_limit_error","message":"second turn rate limited"}}`
	secondTerminal := `{"type":"response.failed","response":{"id":"resp_second","error":{"code":"server_error","message":"duplicate second turn"}}}`
	upstream := &openAIWSCaptureConn{events: [][]byte{[]byte(firstTerminal), []byte(secondError), []byte(secondTerminal)}}
	svc, _, account := newInProcessIngressFixture(t, upstream)
	serverErrCh := make(chan error, 1)
	failures := make(chan []OpsStreamError, 2)
	client := dialInProcessIngress(t, inProcessIngressHandler(svc, account, func(c *gin.Context) *OpenAIWSIngressHooks {
		return &OpenAIWSIngressHooks{
			BeforeTurn: func(turn int) error {
				BeginOpsStreamTurn(c, turn)
				return nil
			},
			AfterTurn: func(_ int, _ *OpenAIForwardResult, _ error) {
				failures <- GetOpsStreamErrors(c)
			},
		}
	}, serverErrCh))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, events := range [][]string{{firstTerminal}, {secondError, secondTerminal}} {
		require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","store":true,"input":[]}`)))
		for _, expected := range events {
			kind, data, err := client.Read(ctx)
			require.NoError(t, err)
			require.Equal(t, coderws.MessageText, kind)
			require.JSONEq(t, expected, string(data))
		}
	}
	require.NoError(t, client.Close(coderws.StatusNormalClosure, ""))
	select {
	case err := <-serverErrCh:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("ingress did not finish")
	}
	require.Len(t, failures, 2)
	require.Len(t, <-failures, 1)
	got := <-failures
	require.Len(t, got, 2)
	require.Equal(t, 1, got[0].Turn)
	require.Equal(t, http.StatusForbidden, got[0].UpstreamStatus)
	require.NotContains(t, got[0].Message, "synthetic-secret")
	require.NotContains(t, got[0].UpstreamMessage, "synthetic-secret")
	require.Equal(t, 2, got[1].Turn)
	require.Equal(t, http.StatusTooManyRequests, got[1].UpstreamStatus)
	require.Equal(t, "second turn rate limited", got[1].Message)
}

type inProcessPrewarmRun struct {
	prewarmEvent            []byte
	turnEvent               []byte
	upstreamWrites          []map[string]any
	upstreamRemainingEvents int
	wsModes                 []bool
	dialCount               int
	acquireTotal            int64
	serverErr               error
}

// runInProcessPrewarmTurns drives a generate:false prewarm turn followed by one
// business turn through the in-memory WebSocket ingress. Upstream returns exactly
// one completed event per turn, so a missing or extra upstream turn is visible.
func runInProcessPrewarmTurns(t *testing.T, prewarmPayload, businessPayload string) inProcessPrewarmRun {
	t.Helper()
	upstream := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"response.completed","response":{"id":"resp_prewarm_r74","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":0}}}`),
		[]byte(`{"type":"response.completed","response":{"id":"resp_turn_r74","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
	}}
	svc, dialer, account := newInProcessIngressFixture(t, upstream)

	serverErrCh := make(chan error, 1)
	turnWSModeCh := make(chan bool, 2)
	hooks := &OpenAIWSIngressHooks{
		AfterTurn: func(_ int, result *OpenAIForwardResult, turnErr error) {
			if turnErr == nil && result != nil {
				turnWSModeCh <- result.OpenAIWSMode
			}
		},
	}
	clientConn := dialInProcessIngress(t, inProcessIngressHandler(svc, account, func(*gin.Context) *OpenAIWSIngressHooks { return hooks }, serverErrCh))

	writeClient := func(payload string) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		require.NoError(t, clientConn.Write(ctx, coderws.MessageText, []byte(payload)))
	}
	readClient := func() []byte {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		msgType, message, err := clientConn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, coderws.MessageText, msgType)
		return message
	}

	var run inProcessPrewarmRun
	writeClient(prewarmPayload)
	run.prewarmEvent = readClient()
	writeClient(businessPayload)
	run.turnEvent = readClient()

	_ = clientConn.Close(coderws.StatusNormalClosure, "done")
	select {
	case run.serverErr = <-serverErrCh:
	case <-time.After(5 * time.Second):
		t.Fatal("等待 in-process ingress websocket 结束超时")
	}

	for i := 0; i < 2; i++ {
		select {
		case mode := <-turnWSModeCh:
			run.wsModes = append(run.wsModes, mode)
		case <-time.After(3 * time.Second):
			t.Fatalf("turn %d 未完成 AfterTurn 回调", i+1)
		}
	}
	run.upstreamWrites = upstream.writes
	run.upstreamRemainingEvents = len(upstream.events)
	run.dialCount = dialer.DialCount()
	run.acquireTotal = svc.SnapshotOpenAIWSPoolMetrics().AcquireTotal
	return run
}

// TestOpenAIWSIngressInProcessPrewarmGenerateOmittedKeepsPreviousResponseID_R74_AC150
// proves that a business turn with generate omitted, after a generate:false prewarm,
// keeps previous_response_id on the upstream payload even when client_metadata changes.
func TestOpenAIWSIngressInProcessPrewarmGenerateOmittedKeepsPreviousResponseID_R74_AC150(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := runInProcessPrewarmTurns(t,
		`{"type":"response.create","model":"gpt-5.1","store":false,"generate":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"input":[{"type":"input_text","text":"hello"}]}`,
		`{"type":"response.create","model":"gpt-5.1","store":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"999"},"previous_response_id":"resp_prewarm_r74","input":[{"type":"input_text","text":"next"}]}`,
	)
	t.Logf("upstream writes: %+v", run.upstreamWrites)
	require.NoError(t, run.serverErr)
	require.Equal(t, "response.completed", gjson.GetBytes(run.prewarmEvent, "type").String())
	require.Equal(t, "resp_prewarm_r74", gjson.GetBytes(run.prewarmEvent, "response.id").String())
	require.Equal(t, "response.completed", gjson.GetBytes(run.turnEvent, "type").String())
	require.Equal(t, "resp_turn_r74", gjson.GetBytes(run.turnEvent, "response.id").String())
	require.Len(t, run.upstreamWrites, 2)
	require.Equal(t, false, run.upstreamWrites[0]["generate"])
	require.Equal(t, "resp_prewarm_r74", run.upstreamWrites[1]["previous_response_id"])
	_, hasGenerate := run.upstreamWrites[1]["generate"]
	require.False(t, hasGenerate, "business turn omitted generate; upstream must not receive it")
	inputJSON, err := json.Marshal(run.upstreamWrites[1]["input"])
	require.NoError(t, err)
	require.JSONEq(t, `[{"type":"input_text","text":"next"}]`, string(inputJSON), "continuation must forward only the new input")
	require.Equal(t, 0, run.upstreamRemainingEvents)
	require.Equal(t, []bool{true, true}, run.wsModes)
	require.Equal(t, 1, run.dialCount)
	require.Equal(t, int64(1), run.acquireTotal)
}

// TestOpenAIWSIngressInProcessPrewarmGenerateTrueDropsPreviousResponseID_R74_AC150
// is the contrast case: generate:true on the business turn is a semantic change, so
// the ingress must not keep previous_response_id.
func TestOpenAIWSIngressInProcessPrewarmGenerateTrueDropsPreviousResponseID_R74_AC150(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := runInProcessPrewarmTurns(t,
		`{"type":"response.create","model":"gpt-5.1","store":false,"generate":false,"client_metadata":{"x-codex-ws-stream-request-start-ms":"100"},"input":[{"type":"input_text","text":"hello"}]}`,
		`{"type":"response.create","model":"gpt-5.1","store":false,"generate":true,"client_metadata":{"x-codex-ws-stream-request-start-ms":"999"},"previous_response_id":"resp_prewarm_r74","input":[{"type":"input_text","text":"next"}]}`,
	)
	t.Logf("upstream writes: %+v", run.upstreamWrites)
	require.NoError(t, run.serverErr)
	require.Equal(t, "resp_turn_r74", gjson.GetBytes(run.turnEvent, "response.id").String())
	require.Len(t, run.upstreamWrites, 2)
	require.Equal(t, true, run.upstreamWrites[1]["generate"])
	_, hasPrev := run.upstreamWrites[1]["previous_response_id"]
	require.False(t, hasPrev, "generate:true changed a non-input field; previous_response_id must be dropped")
	inputJSON, err := json.Marshal(run.upstreamWrites[1]["input"])
	require.NoError(t, err)
	require.JSONEq(t, `[{"type":"input_text","text":"hello"},{"type":"input_text","text":"next"}]`, string(inputJSON), "fallback must be a full create replaying the prior input")
	require.Equal(t, 0, run.upstreamRemainingEvents)
	require.Equal(t, []bool{true, true}, run.wsModes)
	require.Equal(t, 1, run.dialCount)
}
