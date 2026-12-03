package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const openAIWSPrewarmLifecycleLimitEvent = `{"type":"error","error":{"code":"websocket_connection_limit_reached","type":"invalid_request_error","message":"limit reached"}}`

const openAIWSPrewarmLifecycleCompletedEvent = `{"type":"response.completed","response":{"id":"resp_lifecycle","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`

// openAIWSPrewarmLifecycleDialer hands out pre-built in-memory connections in
// order. It opens no sockets; each Dial returns the next scripted conn.
type openAIWSPrewarmLifecycleDialer struct {
	mu        sync.Mutex
	conns     []*openAIWSCaptureConn
	dialCount int
}

func (d *openAIWSPrewarmLifecycleDialer) Dial(
	ctx context.Context,
	wsURL string,
	headers http.Header,
	proxyURL string,
) (openAIWSClientConn, int, http.Header, error) {
	_, _, _, _ = ctx, wsURL, headers, proxyURL
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dialCount >= len(d.conns) {
		return nil, 0, nil, errors.New("scripted dialer exhausted")
	}
	conn := d.conns[d.dialCount]
	d.dialCount++
	return conn, 0, nil, nil
}

func (d *openAIWSPrewarmLifecycleDialer) DialCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dialCount
}

func openAIWSPrewarmLifecycleConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	return cfg
}

func openAIWSPrewarmLifecycleAccount(id int64) *Account {
	return &Account{
		ID:          id,
		Name:        "openai-prewarm-lifecycle",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra: map[string]any{
			"responses_websockets_v2_enabled": true,
		},
	}
}

func openAIWSPrewarmLifecycleIsClosed(c *openAIWSCaptureConn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func openAIWSPrewarmLifecycleAcquire(t *testing.T, pool *openAIWSConnPool, account *Account) *openAIWSConnLease {
	t.Helper()
	lease, err := pool.Acquire(context.Background(), openAIWSAcquireRequest{
		Account: account,
		WSURL:   "wss://example.test/v1/responses",
		Headers: make(http.Header),
	})
	require.NoError(t, err)
	require.NotNil(t, lease)
	return lease
}

func openAIWSPrewarmLifecycleBody() map[string]any {
	return map[string]any{"model": "gpt-5.1", "input": "hello"}
}

func openAIWSPrewarmLifecycleContext(t *testing.T) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	SetOpenAIClientTransport(c, OpenAIClientTransportWS)
	return c
}

// TestOpenAIWSPrewarmErrorEvent_FailedLeaseIsEvictedAndNextAcquireDialsFresh drives one
// forwardOpenAIWSV2 attempt whose generate=false prewarm receives a classified
// connection-limit error. It observes whether the failed lease's conn is closed and
// removed, whether the same account's next acquire reuses it, and whether the attempt
// returns the classified fallback error without retrying.
func TestOpenAIWSPrewarmErrorEvent_FailedLeaseIsEvictedAndNextAcquireDialsFresh(t *testing.T) {
	cfg := openAIWSPrewarmLifecycleConfig()
	account := openAIWSPrewarmLifecycleAccount(605)
	connA := &openAIWSCaptureConn{events: [][]byte{[]byte(openAIWSPrewarmLifecycleLimitEvent)}}
	connB := &openAIWSCaptureConn{}
	dialer := &openAIWSPrewarmLifecycleDialer{conns: []*openAIWSCaptureConn{connA, connB}}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(dialer)
	t.Cleanup(pool.Close)
	svc := &OpenAIGatewayService{cfg: cfg, openaiWSPool: pool, toolCorrector: NewCodexToolCorrector()}

	_, err := svc.forwardOpenAIWSV2(
		context.Background(),
		openAIWSPrewarmLifecycleContext(t),
		account,
		openAIWSPrewarmLifecycleBody(),
		"sk-test",
		OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2},
		false,
		false,
		"gpt-5.1",
		"gpt-5.1",
		time.Now(),
		1,
		"",
		nil,
	)

	require.Error(t, err)
	var fallback *openAIWSFallbackError
	require.ErrorAs(t, err, &fallback)
	require.Equal(t, "prewarm_ws_connection_limit_reached", fallback.Reason)
	require.Equal(t, 1, dialer.DialCount(), "a single forwardOpenAIWSV2 attempt must not redial")
	require.Len(t, connA.writes, 1, "only the generate=false prewarm write reaches the failed conn")
	require.Contains(t, requestToJSONString(connA.writes[0]), `"generate":false`)
	require.True(t, openAIWSPrewarmLifecycleIsClosed(connA), "failed lease conn must be closed")
	require.Empty(t, connB.writes, "the healthy conn must not receive the failed request")

	next := openAIWSPrewarmLifecycleAcquire(t, pool, account)
	defer next.Release()
	require.False(t, next.Reused(), "the next same-account acquire must not reuse the failed conn")
	require.Equal(t, 2, dialer.DialCount(), "the next same-account acquire must dial a fresh conn")
	require.Same(t, connB, next.conn.ws.(*openAIWSCaptureConn))
}

// TestOpenAIWSPrewarmErrorEvent_ForwardRetriesOnceOnSameAccountAfterClassifiedError runs
// the full Forward entry point with a WS client transport. It observes the outer
// reconnect loop: the classified prewarm error is retryable, so Forward redials the
// same account and completes on the second conn.
func TestOpenAIWSPrewarmErrorEvent_ForwardRetriesOnceOnSameAccountAfterClassifiedError(t *testing.T) {
	cfg := openAIWSPrewarmLifecycleConfig()
	account := openAIWSPrewarmLifecycleAccount(606)
	connA := &openAIWSCaptureConn{events: [][]byte{[]byte(openAIWSPrewarmLifecycleLimitEvent)}}
	connB := &openAIWSCaptureConn{events: [][]byte{
		[]byte(openAIWSPrewarmLifecycleCompletedEvent),
		[]byte(openAIWSPrewarmLifecycleCompletedEvent),
	}}
	dialer := &openAIWSPrewarmLifecycleDialer{conns: []*openAIWSCaptureConn{connA, connB}}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(dialer)
	t.Cleanup(pool.Close)
	svc := &OpenAIGatewayService{cfg: cfg, openaiWSPool: pool, toolCorrector: NewCodexToolCorrector()}

	body := []byte(`{"model":"gpt-5.1","input":"hello","stream":false}`)
	result, err := svc.Forward(context.Background(), openAIWSPrewarmLifecycleContext(t), account, body)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 2, dialer.DialCount())
	require.True(t, openAIWSPrewarmLifecycleIsClosed(connA), "failed conn must be closed before the retry")
	require.Len(t, connA.writes, 1)
	require.Len(t, connB.writes, 2, "prewarm generate=false write, then the business request")
}

// TestOpenAIWSPrewarmErrorEvent_HealthyPrewarmedLeaseIsReusedControl is the positive
// control: a prewarm that completes normally returns its conn to the pool, and the next
// same-account acquire reuses that exact conn without dialing.
func TestOpenAIWSPrewarmErrorEvent_HealthyPrewarmedLeaseIsReusedControl(t *testing.T) {
	cfg := openAIWSPrewarmLifecycleConfig()
	account := openAIWSPrewarmLifecycleAccount(607)
	connA := &openAIWSCaptureConn{events: [][]byte{
		[]byte(openAIWSPrewarmLifecycleCompletedEvent),
		[]byte(openAIWSPrewarmLifecycleCompletedEvent),
	}}
	dialer := &openAIWSPrewarmLifecycleDialer{conns: []*openAIWSCaptureConn{connA}}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(dialer)
	t.Cleanup(pool.Close)
	svc := &OpenAIGatewayService{cfg: cfg, openaiWSPool: pool, toolCorrector: NewCodexToolCorrector()}

	_, err := svc.forwardOpenAIWSV2(
		context.Background(),
		openAIWSPrewarmLifecycleContext(t),
		account,
		openAIWSPrewarmLifecycleBody(),
		"sk-test",
		OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2},
		false,
		false,
		"gpt-5.1",
		"gpt-5.1",
		time.Now(),
		1,
		"",
		nil,
	)
	require.NoError(t, err)
	require.False(t, openAIWSPrewarmLifecycleIsClosed(connA))

	next := openAIWSPrewarmLifecycleAcquire(t, pool, account)
	defer next.Release()
	require.True(t, next.Reused())
	require.Equal(t, 1, dialer.DialCount())
	require.Same(t, connA, next.conn.ws.(*openAIWSCaptureConn))
}
