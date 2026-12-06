package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// Successful WS terminals use the same usage precedence as HTTP Responses.
func TestOpenAIAC136WSUsageReconcilesSuccessfulTerminal(t *testing.T) {
	cases := []struct {
		name     string
		terminal map[string]any
		want     OpenAIUsage
	}{
		{
			name:     "terminal without usage retains interim",
			terminal: map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_ws_interim", "model": "gpt-5.1", "status": "completed"}},
			want:     OpenAIUsage{InputTokens: 17, OutputTokens: 1, CacheReadInputTokens: 4},
		},
		{
			name: "terminal explicit zero usage keeps interim",
			terminal: map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_ws_interim", "model": "gpt-5.1", "status": "completed",
				"usage": map[string]any{"input_tokens": 0, "output_tokens": 0, "input_tokens_details": map[string]any{"cached_tokens": 0}}}},
			want: OpenAIUsage{InputTokens: 17, OutputTokens: 1, CacheReadInputTokens: 4},
		},
		{
			name:     "done without usage retains interim",
			terminal: map[string]any{"type": "response.done", "response": map[string]any{"id": "resp_ws_interim", "model": "gpt-5.1", "status": "completed"}},
			want:     OpenAIUsage{InputTokens: 17, OutputTokens: 1, CacheReadInputTokens: 4},
		},
		{
			name: "done explicit zero usage keeps interim",
			terminal: map[string]any{"type": "response.done", "response": map[string]any{"id": "resp_ws_interim", "model": "gpt-5.1", "status": "completed",
				"usage": map[string]any{"input_tokens": 0, "output_tokens": 0, "input_tokens_details": map[string]any{"cached_tokens": 0}}}},
			want: OpenAIUsage{InputTokens: 17, OutputTokens: 1, CacheReadInputTokens: 4},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
			wsClient := newWSSuccessWireClient(t, wsSuccessFixtureOrigin+"/v1/responses", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					t.Errorf("upgrade websocket failed: %v", err)
					return
				}
				defer func() {
					_ = conn.Close()
				}()

				var request map[string]any
				if err := conn.ReadJSON(&request); err != nil {
					t.Errorf("read ws request failed: %v", err)
					return
				}
				events := []map[string]any{
					{"type": "response.created", "response": map[string]any{"id": "resp_ws_interim", "model": "gpt-5.1"}},
					{"type": "response.in_progress", "response": map[string]any{
						"id":    "resp_ws_interim",
						"model": "gpt-5.1",
						"usage": map[string]any{
							"input_tokens":         17,
							"output_tokens":        1,
							"input_tokens_details": map[string]any{"cached_tokens": 4},
						},
					}},
					{"type": "response.output_text.delta", "delta": "visible", "usage": map[string]any{
						"input_tokens":         0,
						"output_tokens":        5,
						"input_tokens_details": map[string]any{"cached_tokens": 0, "cache_write_tokens": 3},
					}},
					tc.terminal,
				}
				for _, event := range events {
					if err := conn.WriteJSON(event); err != nil {
						t.Errorf("write ws event failed: %v", err)
						return
					}
				}
			}))

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "unit-test-agent/1.0")
			groupID := int64(1002)
			c.Set("api_key", &APIKey{GroupID: &groupID})

			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = false
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.OpenAIWS.Enabled = true
			cfg.Gateway.OpenAIWS.OAuthEnabled = true
			cfg.Gateway.OpenAIWS.APIKeyEnabled = true
			cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
			cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
			cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 30
			cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 10
			cfg.Gateway.OpenAIWS.StickyResponseIDTTLSeconds = 3600

			upstream := &httpUpstreamRecorder{
				resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1,"output_tokens":1}}`)),
				},
			}

			svc := &OpenAIGatewayService{
				cfg:              cfg,
				httpUpstream:     upstream,
				cache:            &stubGatewayCache{},
				openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
				toolCorrector:    NewCodexToolCorrector(),
				openaiWSPool:     newWSSuccessWirePool(t, cfg, wsClient),
			}

			account := &Account{
				ID:          10,
				Name:        "openai-ws-interim",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 2,
				Credentials: map[string]any{
					"api_key":  "sk-test",
					"base_url": wsSuccessFixtureOrigin,
				},
				Extra: map[string]any{
					"responses_websockets_v2_enabled": true,
				},
			}

			body := []byte(`{"model":"gpt-5.1","stream":false,"input":[{"type":"input_text","text":"hello"}]}`)
			result, err := svc.Forward(t.Context(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, result.OpenAIWSMode)
			require.Nil(t, upstream.lastReq, "no HTTP fallback")
			require.Equal(t, tc.want, result.Usage)
		})
	}
}

// Dispatch control: every terminal carries an authoritative usage snapshot
// (V07-T50), while an all-zero terminal must not erase an earlier observation.
func TestParseOpenAIWSEventUsageDispatch(t *testing.T) {
	failed := []byte(`{"type":"response.failed","response":{"usage":{"input_tokens":99,"output_tokens":99}}}`)
	usage := &OpenAIUsage{InputTokens: 9}
	parseOpenAIWSEventUsage("response.failed", failed, usage)
	require.Equal(t, OpenAIUsage{InputTokens: 99, OutputTokens: 99}, *usage)

	done := []byte(`{"type":"response.done","response":{"usage":{"input_tokens":0,"output_tokens":0}}}`)
	parseOpenAIWSEventUsage("response.done", done, usage)
	require.Equal(t, OpenAIUsage{InputTokens: 99, OutputTokens: 99}, *usage)

	usage = &OpenAIUsage{}
	parseOpenAIWSEventUsage("response.done", done, usage)
	require.Equal(t, OpenAIUsage{}, *usage)
}

// Hot-path control: delta frames without a usage key must not change usage,
// and a delta with usage merges positive counters only.
func TestParseOpenAIWSProgressiveUsageEvent(t *testing.T) {
	usage := &OpenAIUsage{InputTokens: 9, CacheReadInputTokens: 2}
	parseOpenAIWSProgressiveUsageEvent([]byte(`{"type":"response.output_text.delta","delta":"hi"}`), usage)
	require.Equal(t, OpenAIUsage{InputTokens: 9, CacheReadInputTokens: 2}, *usage)

	parseOpenAIWSProgressiveUsageEvent([]byte(`{"type":"response.output_text.delta","delta":"hi","usage":{"input_tokens":0,"output_tokens":4}}`), usage)
	require.Equal(t, OpenAIUsage{InputTokens: 9, OutputTokens: 4, CacheReadInputTokens: 2}, *usage)
}
