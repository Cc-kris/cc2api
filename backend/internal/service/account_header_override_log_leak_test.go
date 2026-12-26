package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func requireCapturedIdentifierSummary(t *testing.T, sink *inMemoryLogSink, event, plaintext string) {
	t.Helper()
	wantSummary := summarizeHeaderValueForLog(plaintext)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	for _, captured := range sink.events {
		if captured == nil || !strings.Contains(captured.Message, event) {
			continue
		}
		serialized := captured.Message
		for key, value := range captured.Fields {
			serialized += " " + key + "=" + fmt.Sprint(value)
		}
		require.NotContains(t, serialized, plaintext, "identifier must not appear in event %q", event)
		require.Contains(t, serialized, wantSummary, "event %q should include the one-way identifier summary", event)
		return
	}
	t.Fatalf("captured log event %q not found", event)
}

func TestOpenAIIdentifierLogsAreSummarized(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sink, restore := captureStructuredLog(t)
	defer restore()

	t.Run("http bridge terminal response", func(t *testing.T) {
		body := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_plain_bridge\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		account := &Account{ID: 2301, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "fixture-token", "base_url": "https://bridge.fixture.invalid/v1"}}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
		_, err := svc.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, account, "fixture-token", payload, len(payload), "gpt-5", "", "", "", "", 1, func([]byte) error { return nil })
		require.NoError(t, err)
		requireCapturedIdentifierSummary(t, sink, "ingress_ws_http_bridge_turn_completed", "resp_plain_bridge")
	})

	t.Run("prewarm response", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
		conn := &openAIWSCaptureConn{events: [][]byte{[]byte(`{"type":"response.completed","response":{"id":"resp_plain_prewarm","model":"gpt-5"}}`)}}
		account := &Account{ID: 2302, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		svc := &OpenAIGatewayService{cfg: cfg, toolCorrector: NewCodexToolCorrector()}
		lease := &openAIWSConnLease{accountID: account.ID, conn: newOpenAIWSConn("test-pool-conn", account.ID, conn, nil)}
		err := svc.performOpenAIWSGeneratePrewarm(context.Background(), lease,
			OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2},
			map[string]any{"type": "response.create", "model": "gpt-5"}, "",
			map[string]any{"model": "gpt-5"}, account, nil, 0)
		require.NoError(t, err)
		requireCapturedIdentifierSummary(t, sink, "prewarm_done", "resp_plain_prewarm")
	})

	t.Run("previous response recovery", func(t *testing.T) {
		forwardWithWSRecoveryForLogTest(t, sink,
			`{"type":"error","error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"previous response not found"}}`,
			`{"model":"gpt-5.1","stream":false,"previous_response_id":"resp_prev_missing","input":[{"type":"input_text","text":"hello"}]}`,
			"reconnect_prev_response_recovery", "resp_prev_missing")
	})

	t.Run("invalid encrypted content recovery", func(t *testing.T) {
		forwardWithWSRecoveryForLogTest(t, sink,
			`{"type":"error","error":{"type":"invalid_request_error","code":"invalid_encrypted_content","message":"The encrypted content could not be verified"}}`,
			`{"model":"gpt-5.1","stream":false,"previous_response_id":"resp_prev_encrypted","input":[{"type":"reasoning","id":"rs_1","encrypted_content":"synthetic-cipher","summary":[]},{"type":"input_text","text":"hello"}]}`,
			"reconnect_invalid_encrypted_content_recovery", "resp_prev_encrypted")
	})

	t.Run("forward succeeded request id", func(t *testing.T) {
		svc, account, c, _ := newOpenAIWSFirstTokenTestService(t, [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_wsv2_tier","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`),
		})
		_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.1","stream":false,"input":[{"type":"input_text","text":"hello"}]}`))
		require.NoError(t, err)
		requireCapturedIdentifierSummary(t, sink, "forward_succeeded", "resp_recovered_ok")
	})

	t.Run("messages continuation", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: openAICompatSSECompletedResponse("resp_messages_next", "gpt-5.3-codex")}
		svc := &OpenAIGatewayService{
			httpUpstream: upstream,
			cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		}
		account := &Account{ID: 2303, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"}}
		svc.bindOpenAICompatSessionResponseID(context.Background(), nil, account, "fixture-cache-key", "resp_plain_messages")
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"stream":false}`))
		_, err := svc.ForwardAsAnthropic(context.Background(), c, account,
			[]byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"stream":false}`),
			"fixture-cache-key", "gpt-5.3-codex")
		require.NoError(t, err)
		requireCapturedIdentifierSummary(t, sink, "openai messages: model mapping applied", "resp_plain_messages")
	})
}

func TestOpenAIUpstreamRequestIDLogsAreSummarized(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sink, restore := captureStructuredLog(t)
	defer restore()

	t.Run("proxy quarantined stream disconnect", func(t *testing.T) {
		proxyID := int64(2391)
		svc := &OpenAIGatewayService{openaiProxyStreamCircuit: newTestProxyStreamCircuit(1)}
		account := &Account{ID: 239101, Platform: PlatformOpenAI, ProxyID: &proxyID}
		svc.recordOpenAIProxyStreamDisconnect(account, io.ErrUnexpectedEOF, "rid_plain_quarantine")
		requireCapturedIdentifierSummary(t, sink, "openai.proxy_quarantined_stream_disconnect", "rid_plain_quarantine")
	})

	t.Run("forward as chat completions", func(t *testing.T) {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"X-Request-Id": []string{"rid_plain_forward_cc"}},
			Body: &proxyCircuitReadThenErrorCloser{
				reader: strings.NewReader("event: message_start\ndata: {}\n\n"),
				err:    io.ErrUnexpectedEOF,
			},
		}
		svc := &GatewayService{}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		_, _ = svc.handleCCBufferedFromAnthropic(resp, c, "model", "model", nil, time.Time{})
		requireCapturedIdentifierSummary(t, sink, "forward_as_cc buffered: read error", "rid_plain_forward_cc")
	})

	t.Run("forward as responses", func(t *testing.T) {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"X-Request-Id": []string{"rid_plain_forward_responses"}},
			Body:       io.NopCloser(strings.NewReader("event: message_start\ndata: {invalid-json}\n\n")),
		}
		svc := &GatewayService{}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		_, _ = svc.handleResponsesBufferedStreamingResponse(resp, c, "model", "model", nil, time.Time{}, apicompat.ResponsesClientToolMapping{})
		requireCapturedIdentifierSummary(t, sink, "forward_as_responses buffered: failed to parse event", "rid_plain_forward_responses")
	})
}
func forwardWithWSRecoveryForLogTest(t *testing.T, sink *inMemoryLogSink, firstEvent, requestBody, eventName, plaintext string) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	first := &openAIWSCaptureConn{events: [][]byte{[]byte(firstEvent)}}
	second := &openAIWSCaptureConn{events: [][]byte{[]byte(`{"type":"response.completed","response":{"id":"resp_recovered_ok","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`)}}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSQueueDialer{conns: []openAIWSClientConn{first, second}})
	t.Cleanup(pool.Close)
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(), openaiWSPool: pool}
	account := &Account{ID: 2304, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"}, Extra: map[string]any{"responses_websockets_v2_enabled": true}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	_, err := svc.Forward(context.Background(), c, account, []byte(requestBody))
	require.NoError(t, err)
	requireCapturedIdentifierSummary(t, sink, eventName, plaintext)
}
