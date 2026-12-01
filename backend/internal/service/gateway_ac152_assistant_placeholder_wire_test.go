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

// Only an unsigned redacted thinking block in the assistant turn: the strict
// prefilter empties that turn, so the outbound body must carry the assistant
// placeholder text block rather than an empty content array.
func TestT68AC152AssistantPlaceholderWireStrictMapped(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		clientModel = "fixture-messages-model"
		strictModel = "claude-sonnet-4-5-20250929"
		original    = `{"model": "fixture-messages-model", "max_tokens":2048, "thinking":{"type":"enabled","budget_tokens":1024}, "messages":[` +
			`{"role":"user","content":"prompt"},` +
			`{"role":"assistant","content":[{"type":"redacted_thinking","data":"fixture-redacted-history"}]},` +
			`{"role":"user","content":"next question"}]}`
		reply = `{"id":"msg_t68_placeholder","type":"message","role":"assistant","content":[{"type":"text","text":"fixture reply"}],"usage":{"input_tokens":7,"output_tokens":3}}`
	)
	account := newAnthropicAPIKeyAccountForTest()
	account.Credentials["base_url"] = "https://assistant-placeholder-fixture.invalid"
	account.Credentials["api_key"] = "fixture-messages-key"
	account.Credentials["model_mapping"] = map[string]any{clientModel: strictModel}
	account.Extra["anthropic_passthrough"] = false
	upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(reply)),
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
	require.Equal(t, strictModel, gjson.GetBytes(upstream.lastBody, "model").String())
	require.Equal(t, "assistant", gjson.GetBytes(upstream.lastBody, "messages.1.role").String())
	require.JSONEq(t, `[{"type":"text","text":"(assistant content removed)"}]`, gjson.GetBytes(upstream.lastBody, "messages.1.content").Raw)
	require.Equal(t, http.StatusOK, recorder.Code)
}

func TestT68AC152AssistantPlaceholderPrefilterBoundaries(t *testing.T) {
	const prefix = `{"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"fixture"},`
	const unsigned = `{"role":"assistant","content":[{"type":"redacted_thinking","data":"fixture"}]}`
	const signed = `{"role":"assistant","content":[{"type":"thinking","thinking":"fixture","signature":"fixture-signature"}]}`
	const followUp = `,{"role":"user","content":"follow-up"}`
	const suffix = `]}`
	const strict = "claude-sonnet-4-5-20250929"
	for _, tc := range []struct{ name, model, body string }{
		{"passback", "deepseek-v4-pro", prefix + unsigned + followUp + suffix},
		{"unknown", "unclassified-fixture", prefix + unsigned + followUp + suffix},
		{"strict_signed_history", strict, prefix + signed + followUp + suffix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.body, string(FilterThinkingBlocks([]byte(tc.body), tc.model)))
		})
	}
	t.Run("strict_final_prefill_does_not_get_text", func(t *testing.T) {
		out := FilterThinkingBlocks([]byte(prefix+unsigned+suffix), strict)
		require.JSONEq(t, `[]`, gjson.GetBytes(out, "messages.1.content").Raw)
		require.Equal(t, "enabled", gjson.GetBytes(out, "thinking.type").String())
	})
}
