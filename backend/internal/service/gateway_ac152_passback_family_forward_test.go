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

// AC152 offline evidence: passback-required model families (MiniMax M-series,
// Qwen thinking variants, Kimi, GLM) must reach the upstream with every historical
// thinking block intact. Only the model field may change. Fixtures are small,
// synthetic, and sent through the real GatewayService.Forward with an in-process
// recording upstream; no socket is opened.
func TestGatewayService_AC152PassbackFamilyForwardKeepsThinkingHistory(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		clientModel = "fixture-passback-model"
		original    = `{"model": "fixture-passback-model", "max_tokens":2048, "thinking":{"type":"enabled","budget_tokens":1024}, "messages":[` +
			`{"role":"user","content":"prompt"},` +
			`{"role":"assistant","content":[{"type":"thinking","thinking":"fixture reasoning \/ 保留"},{"type":"text","text":"prior answer"}]},` +
			`{"role":"user","content":"next question"}]}`
		response = `{"id":"msg_ac152_family","type":"message","role":"assistant","content":[{"type":"text","text":"fixture reply"}],"usage":{"input_tokens":5,"output_tokens":2}}`
	)
	for _, tc := range []struct {
		name, wireModel  string
		wantThinkingType string
	}{
		// MiniMax M 系列仅接受 thinking.type=adaptive|disabled，网关需将 enabled 改写为 adaptive（V11-R02 / 56c6325d1），
		// 同时完整保留历史 thinking blocks。
		{name: "MiniMax M-series", wireModel: "MiniMax-M2.7", wantThinkingType: "adaptive"},
		{name: "Qwen thinking variant", wireModel: "qwen3-235b-a22b-thinking-2507", wantThinkingType: "enabled"},
		{name: "Qwen non-thinking stays unknown", wireModel: "qwen3-32b", wantThinkingType: "enabled"},
		{name: "Kimi thinking", wireModel: "kimi-k2-thinking", wantThinkingType: "enabled"},
		{name: "GLM", wireModel: "glm-4.6", wantThinkingType: "enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newAnthropicAPIKeyAccountForTest()
			account.Credentials["base_url"] = "https://passback-fixture.invalid"
			account.Credentials["api_key"] = "fixture-passback-key"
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
			wantBody := strings.Replace(original, clientModel, tc.wireModel, 1)
			if tc.wantThinkingType != "enabled" {
				wantBody = strings.Replace(wantBody, `"thinking":{"type":"enabled"`, `"thinking":{"type":"`+tc.wantThinkingType+`"`, 1)
			}
			require.Equal(t, wantBody, string(upstream.lastBody))
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, 5, result.Usage.InputTokens)
			require.Equal(t, 2, result.Usage.OutputTokens)
		})
	}
}
