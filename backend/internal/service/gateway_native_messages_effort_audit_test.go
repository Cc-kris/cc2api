package service

import (
	"context"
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

func TestNativeMessagesForwardEffortAudit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		buffered = `{"id":"msg_effort","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":9,"output_tokens":2}}`
		streamed = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_effort\",\"usage\":{\"input_tokens\":9}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	)
	for _, tc := range []struct {
		name, platform, clientModel, actualModel, effort, thinking, wantEffort, wantThinking, audit string
	}{
		{name: "Kimi 1m client alias remains mappable", platform: PlatformKimi, clientModel: "claude-sonnet-4-6[1m]", actualModel: "k3", effort: "low", thinking: "enabled", wantEffort: "low", wantThinking: "enabled", audit: "low"},
		{name: "Kimi explicit wins", platform: PlatformKimi, actualModel: "k3", effort: "low", thinking: "enabled", wantEffort: "low", wantThinking: "enabled", audit: "low"},
		{name: "Kimi k3 enabled fallback", platform: PlatformKimi, actualModel: "k3", thinking: "enabled", wantThinking: "enabled", audit: "high"},
		{name: "Kimi k3-256k adaptive fallback", platform: PlatformKimi, actualModel: "k3-256k", thinking: "adaptive", wantThinking: "adaptive", audit: "high"},
		{name: "Kimi near-match has no fallback", platform: PlatformKimi, actualModel: "k3-256k-other", thinking: "enabled", wantThinking: "enabled"},
		{name: "Kimi disabled has no fallback", platform: PlatformKimi, actualModel: "k3", thinking: "disabled", wantThinking: "disabled"},
		{name: "Kimi omitted preferences remain omitted", platform: PlatformKimi, actualModel: "k3"},
		{name: "GLM native low remains low", platform: PlatformZhipu, actualModel: "glm-5.3", effort: "low", wantEffort: "low", wantThinking: "enabled", audit: "low"},
		{name: "GLM native wire max is audited as max", platform: PlatformZhipu, actualModel: "glm-5.3", effort: "xhigh", wantEffort: "max", wantThinking: "enabled", audit: "max"},
		{name: "GLM near-match keeps native scale", platform: PlatformZhipu, actualModel: "glm-5.30", effort: "xhigh", wantEffort: "xhigh", audit: "xhigh"},
		{name: "DeepSeek native no synthetic default", platform: PlatformDeepSeek, actualModel: "deepseek-v4-pro", thinking: "enabled", wantThinking: "enabled"},
		{name: "DeepSeek native Claude field is explicit", platform: PlatformDeepSeek, actualModel: "deepseek-v4-pro", effort: "max", wantEffort: "max", audit: "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []struct {
				name, stream, contentType, response string
			}{
				{"buffered", "false", "application/json", buffered},
				{"streamed", "true", "text/event-stream", streamed},
			} {
				t.Run(mode.name, func(t *testing.T) {
					clientModel := firstNonEmpty(tc.clientModel, "local-alias")
					body := `{"model":"` + clientModel + `","max_tokens":64,"messages":[{"role":"user","content":"hello"}],"stream":` + mode.stream
					if tc.effort != "" {
						body += `,"output_config":{"effort":"` + tc.effort + `"}`
					}
					if tc.thinking != "" {
						body += `,"thinking":{"type":"` + tc.thinking + `"}`
					}
					body += "}"
					upstream := &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{mode.contentType}},
						Body:       io.NopCloser(strings.NewReader(mode.response)),
					}}
					svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
					account := &Account{ID: 31, Platform: tc.platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
						"api_key": "inert-effort-key", "api_protocol": OpenAIAPIProtocolAnthropic,
						"api_base_urls": map[string]any{OpenAIAPIProtocolAnthropic: "https://native.invalid"},
						"model_mapping": map[string]any{clientModel: tc.actualModel},
					}}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
					result, err := svc.ForwardAsAnthropic(context.Background(), c, account, []byte(body), "", "")
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, mode.stream == "true", result.Stream)
					require.Equal(t, "msg_effort", result.ResponseID)
					require.Equal(t, OpenAIUsage{InputTokens: 9, OutputTokens: 2}, result.Usage)
					require.Equal(t, clientModel, result.Model)
					require.Equal(t, tc.actualModel, result.UpstreamModel)
					require.NotNil(t, upstream.lastReq)
					require.Equal(t, "/v1/messages", upstream.lastReq.URL.Path)
					require.Equal(t, tc.actualModel, gjson.GetBytes(upstream.lastBody, "model").String())
					for path, want := range map[string]string{"output_config.effort": tc.wantEffort, "thinking.type": tc.wantThinking} {
						field := gjson.GetBytes(upstream.lastBody, path)
						require.Equal(t, want != "", field.Exists(), path)
						require.Equal(t, want, field.String(), path)
					}
					require.Equal(t, http.StatusOK, rec.Code)
					require.Equal(t, mode.response, rec.Body.String())
					if tc.audit == "" {
						require.Nil(t, result.ReasoningEffort)
					} else {
						require.NotNil(t, result.ReasoningEffort)
						require.Equal(t, tc.audit, *result.ReasoningEffort)
					}
				})
			}
		})
	}
}
