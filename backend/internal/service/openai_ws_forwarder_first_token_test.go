package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// newOpenAIWSFirstTokenTestService builds a production OpenAIGatewayService whose
// WS dialer is an in-memory capture dialer/conn. No socket is opened.
func newOpenAIWSFirstTokenTestService(t *testing.T, events [][]byte) (*OpenAIGatewayService, *Account, *gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
	groupID := int64(3101)
	c.Set("api_key", &APIKey{GroupID: &groupID})

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	captureDialer := &openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: events}}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(captureDialer)
	t.Cleanup(pool.Close)

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     &httpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}

	account := &Account{
		ID:          1401,
		Name:        "openai-first-token",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}
	return svc, account, c, rec
}

func TestOpenAIGatewayService_Forward_WSv2_FirstTokenByTerminalAndDelta(t *testing.T) {
	cases := []struct {
		name       string
		stream     bool
		events     [][]byte
		responseID string
		wantFirst  bool
	}{
		{
			name:   "terminal_only_non_stream",
			stream: false,
			events: [][]byte{
				[]byte(`{"type":"response.completed","response":{"id":"resp_terminal_only","model":"gpt-5.1","usage":{"input_tokens":2,"output_tokens":1}}}`),
			},
			responseID: "resp_terminal_only",
			wantFirst:  false,
		},
		{
			name:   "terminal_only_stream",
			stream: true,
			events: [][]byte{
				[]byte(`{"type":"response.completed","response":{"id":"resp_terminal_only_stream","model":"gpt-5.1","usage":{"input_tokens":2,"output_tokens":1}}}`),
			},
			responseID: "resp_terminal_only_stream",
			wantFirst:  false,
		},
		{
			name:   "text_delta_non_stream",
			stream: false,
			events: [][]byte{
				[]byte(`{"type":"response.output_text.delta","delta":"hi"}`),
				[]byte(`{"type":"response.completed","response":{"id":"resp_text_delta","model":"gpt-5.1","usage":{"input_tokens":2,"output_tokens":1}}}`),
			},
			responseID: "resp_text_delta",
			wantFirst:  true,
		},
		{
			name:   "text_delta_stream",
			stream: true,
			events: [][]byte{
				[]byte(`{"type":"response.output_text.delta","delta":"hi"}`),
				[]byte(`{"type":"response.completed","response":{"id":"resp_text_delta_stream","model":"gpt-5.1","usage":{"input_tokens":2,"output_tokens":1}}}`),
			},
			responseID: "resp_text_delta_stream",
			wantFirst:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, account, c, rec := newOpenAIWSFirstTokenTestService(t, tc.events)

			body := []byte(`{"model":"gpt-5.1","stream":` + map[bool]string{true: "true", false: "false"}[tc.stream] + `,"input":[{"type":"input_text","text":"hello"}]}`)
			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.responseID, result.RequestID)
			require.Equal(t, 2, result.Usage.InputTokens, "usage must be retained")
			require.Equal(t, 1, result.Usage.OutputTokens, "usage must be retained")
			if tc.wantFirst {
				require.NotNil(t, result.FirstTokenMs, "a text delta must set first-token latency")
			} else {
				require.Nil(t, result.FirstTokenMs, "terminal-only success must not report first-token latency")
			}
			if tc.stream {
				require.Equal(t, 1, strings.Count(rec.Body.String(), "response.completed"), "streaming must emit exactly one successful terminal event")
			}
		})
	}
}

func TestShouldKeepIngressPreviousResponseID_SemanticChangesRejected(t *testing.T) {
	previous := []byte(`{"type":"response.create","model":"gpt-5.1","store":false,"generate":false,"tools":[{"type":"function","name":"lookup"}],"input":[{"type":"input_text","text":"hello"}]}`)

	cases := []struct {
		name    string
		current string
	}{
		{name: "generate_true", current: `{"type":"response.create","model":"gpt-5.1","store":false,"generate":true,"tools":[{"type":"function","name":"lookup"}],"previous_response_id":"resp_prewarm","input":[{"type":"input_text","text":"hello"}]}`},
		{name: "model_changed", current: `{"type":"response.create","model":"gpt-5.2","store":false,"tools":[{"type":"function","name":"lookup"}],"previous_response_id":"resp_prewarm","input":[{"type":"input_text","text":"hello"}]}`},
		{name: "tools_changed", current: `{"type":"response.create","model":"gpt-5.1","store":false,"tools":[{"type":"function","name":"other"}],"previous_response_id":"resp_prewarm","input":[{"type":"input_text","text":"hello"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keep, reason, err := shouldKeepIngressPreviousResponseID(previous, []byte(tc.current), "resp_prewarm", false)
			require.NoError(t, err)
			require.False(t, keep)
			require.Equal(t, "non_input_changed", reason)
		})
	}
}
