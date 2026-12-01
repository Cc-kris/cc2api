package service

import (
	"context"
	"fmt"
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

func TestChatForwardEffortFamilies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, platform, upstreamModel, preference, wirePath, wantWire, wantAudit string
	}{
		{"GLM 5.3 low", PlatformZhipu, "glm-5.3", `,"reasoning_effort":"low"`, "reasoning_effort", "low", "low"},
		{"GLM 5.3 medium", PlatformZhipu, "glm-5.3", `,"reasoning_effort":"medium"`, "reasoning_effort", "high", "medium"},
		{"GLM 5.3 nested x-high", PlatformZhipu, "glm-5.3", `,"reasoning":{"effort":"x-high"}`, "reasoning.effort", "max", "xhigh"},
		{"GLM 5.30 is not 5.3", PlatformZhipu, "glm-5.30", `,"reasoning_effort":"low"`, "reasoning_effort", "high", "low"},
		{"GLM unrecognized value retained", PlatformZhipu, "glm-5.3", `,"reasoning_effort":"turbo"`, "reasoning_effort", "turbo", ""},
		{"GLM no effort remains absent", PlatformZhipu, "glm-5.3", "", "reasoning_effort", "", ""},
		{"Kimi medium not remapped", PlatformKimi, "k3", `,"reasoning_effort":"medium"`, "reasoning_effort", "medium", "medium"},
		{"V06 DeepSeek V4 retains wire max but audits xhigh", PlatformDeepSeek, "deepseek-v4-pro", `,"reasoning_effort":"max"`, "reasoning_effort", "max", "xhigh"},
		{"old DeepSeek likewise audits xhigh", PlatformDeepSeek, "deepseek-reasoner", `,"reasoning_effort":"max"`, "reasoning_effort", "max", "xhigh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"local-alias","messages":[{"role":"user","content":"hi"}]` + tc.preference + `}`)
			svc, c, rec, account, upstream := gatewayChatEffortFixture(t, "/v1/chat/completions", tc.platform, tc.upstreamModel)
			result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, OpenAIUsage{InputTokens: 9, OutputTokens: 2}, result.Usage)
			require.Equal(t, "local-alias", result.Model)
			require.Equal(t, tc.upstreamModel, result.UpstreamModel)
			if tc.wantAudit == "" {
				require.Nil(t, result.ReasoningEffort)
			} else {
				require.NotNil(t, result.ReasoningEffort)
				require.Equal(t, tc.wantAudit, *result.ReasoningEffort)
			}
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "/v1/chat/completions", upstream.lastReq.URL.Path)
			require.Equal(t, tc.upstreamModel, gjson.GetBytes(upstream.lastBody, "model").String())
			effort := gjson.GetBytes(upstream.lastBody, tc.wirePath)
			require.Equal(t, tc.wantWire != "", effort.Exists())
			require.Equal(t, tc.wantWire, effort.String())
		})
	}
}

func TestMessagesChatBridgeGLMEffortUsesMappedFamily(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ platform, model, effort, want string }{
		{PlatformZhipu, "glm-5.3", "low", "low"},
		{PlatformZhipu, "glm-5.3", "xhigh", "max"},
		{PlatformZhipu, "glm-5.30", "low", "high"},
		{PlatformKimi, "k3", "xhigh", "xhigh"},
	} {
		t.Run(tc.model+"/"+tc.effort, func(t *testing.T) {
			body := []byte(`{"model":"local-alias","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"` + tc.effort + `"}}`)
			svc, c, rec, account, upstream := gatewayChatEffortFixture(t, "/v1/messages", tc.platform, tc.model)
			result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "message", gjson.Get(rec.Body.String(), "type").String())
			require.Equal(t, OpenAIUsage{InputTokens: 9, OutputTokens: 2}, result.Usage)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "/v1/chat/completions", upstream.lastReq.URL.Path)
			require.Equal(t, tc.model, gjson.GetBytes(upstream.lastBody, "model").String())
			require.Equal(t, tc.want, gjson.GetBytes(upstream.lastBody, "reasoning_effort").String())
		})
	}
}

func TestMessagesChatBridgeDeepSeekRecordsReasoningEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const chunks = "data: {\"id\":\"chat_effort\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":2,\"total_tokens\":11}}\n\n"
	for _, tc := range []struct {
		name, model, preference, wantWire string
		stream, incomplete                bool
	}{
		{name: "buffered V4", model: "deepseek-v4-pro", preference: `,"output_config":{"effort":"max"}`, wantWire: "xhigh"},
		{name: "default effort", model: "deepseek-v4-pro", wantWire: "medium"},
		{name: "completed stream", model: "deepseek-reasoner", preference: `,"output_config":{"effort":"max"}`, wantWire: "xhigh", stream: true},
		{name: "incomplete stream with usage", model: "deepseek-v4-pro", preference: `,"output_config":{"effort":"max"}`, wantWire: "xhigh", stream: true, incomplete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, c, rec, account, upstream := gatewayChatEffortFixture(t, "/v1/messages", PlatformDeepSeek, tc.model)
			if tc.stream {
				end := "data: [DONE]\n\n"
				if tc.incomplete {
					end = "data: {\n\n"
				}
				upstream.resp.Header.Set("Content-Type", "text/event-stream")
				upstream.resp.Body = io.NopCloser(strings.NewReader(chunks + end))
			}
			body := []byte(`{"model":"local-alias","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":` + fmt.Sprint(tc.stream) + tc.preference + `}`)
			result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, body, "", "")
			if tc.incomplete {
				var streamErr *MessagesChatStreamIncompleteError
				require.ErrorAs(t, err, &streamErr)
				require.True(t, streamErr.ObservedUsage)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, http.StatusOK, rec.Code)
			require.NotNil(t, result)
			require.Equal(t, OpenAIUsage{InputTokens: 9, OutputTokens: 2}, result.Usage)
			require.Equal(t, tc.model, result.UpstreamModel)
			require.Equal(t, "/v1/chat/completions", upstream.lastReq.URL.Path)
			wire := gjson.ParseBytes(upstream.lastBody)
			require.Equal(t, tc.model, wire.Get("model").String())
			require.Equal(t, tc.wantWire, wire.Get("reasoning_effort").String())
			require.False(t, wire.Get("max_tokens").Exists())
			require.EqualValues(t, 128, wire.Get("max_completion_tokens").Int())
			require.Equal(t, tc.stream, wire.Get("stream_options.include_usage").Bool())
			require.NotNil(t, result.ReasoningEffort)
			require.Equal(t, tc.wantWire, *result.ReasoningEffort)
		})
	}
}

func gatewayChatEffortFixture(t *testing.T, route, platform, model string) (*OpenAIGatewayService, *gin.Context, *httptest.ResponseRecorder, *Account, *httpUpstreamRecorder) {
	t.Helper()
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"chat_effort","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`)),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{ID: 31, Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "inert-effort-key", "api_protocol": OpenAIAPIProtocolChat,
		"api_base_urls": map[string]any{OpenAIAPIProtocolChat: "https://chat.invalid"},
		"model_mapping": map[string]any{"local-alias": model},
	}}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, route, nil)
	return svc, c, rec, account, upstream
}
