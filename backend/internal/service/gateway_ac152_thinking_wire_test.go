package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGatewayService_AC152ThinkingHistoryFollowsMappedProtocol(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		clientModel = "fixture-messages-model"
		original    = `{"model": "fixture-messages-model", "max_tokens":2048, "thinking":{"type":"enabled","budget_tokens":1024}, "messages":[` +
			`{"role":"user","content":"prompt"},` +
			`{"role":"assistant","content":[{"type":"thinking","thinking":"fixture reasoning \/ 保留"},{"type":"text","text":"prior answer"}]},` +
			`{"role":"user","content":"next question"}]}`
		response = `{"id":"msg_ac152","type":"message","role":"assistant","content":[{"type":"text","text":"fixture reply"}],"usage":{"input_tokens":7,"output_tokens":3}}`
	)
	for _, tc := range []struct {
		name, wireModel string
		keepThinking    bool
	}{
		{name: "passback required", wireModel: "deepseek-v4-pro", keepThinking: true},
		{name: "unknown", wireModel: "yi-large", keepThinking: true},
		{name: "Anthropic strict", wireModel: "claude-sonnet-4-5-20250929"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newAnthropicAPIKeyAccountForTest()
			account.Credentials["base_url"] = "https://thinking-fixture.invalid"
			account.Credentials["api_key"] = "fixture-messages-key"
			account.Credentials["model_mapping"] = map[string]any{clientModel: tc.wireModel}
			account.Extra["anthropic_passthrough"] = false
			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(response)),
			}}
			cfg := &config.Config{}
			svc := &GatewayService{cfg: cfg, httpUpstream: upstream, rateLimitService: &RateLimitService{cfg: cfg}}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			parsed, err := ParseGatewayRequest([]byte(original), PlatformAnthropic)
			require.NoError(t, err)

			result, err := svc.Forward(c.Request.Context(), c, account, parsed)

			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, "/v1/messages", upstream.lastReq.URL.Path)
			require.Equal(t, tc.wireModel, gjson.GetBytes(upstream.lastBody, "model").String())
			if tc.keepThinking {
				require.Equal(t, strings.Replace(original, clientModel, tc.wireModel, 1), string(upstream.lastBody))
			} else {
				content := gjson.GetBytes(upstream.lastBody, "messages.1.content")
				require.JSONEq(t, `[{"type":"text","text":"prior answer"}]`, content.Raw)
			}
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, 7, result.Usage.InputTokens)
			require.Equal(t, 3, result.Usage.OutputTokens)
		})
	}
}
