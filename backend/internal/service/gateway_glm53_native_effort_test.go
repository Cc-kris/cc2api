package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestNormalizeGLM53AnthropicRequestEffortMapping(t *testing.T) {
	cases := []struct {
		name       string
		effort     string
		thinking   string
		wantEffort string
	}{
		{name: "low stays low", effort: "low", wantEffort: "low"},
		{name: "minimal maps to low", effort: "minimal", wantEffort: "low"},
		{name: "medium maps to high", effort: "medium", wantEffort: "high"},
		{name: "high stays high", effort: "high", wantEffort: "high"},
		{name: "xhigh maps to max", effort: "xhigh", wantEffort: "max"},
		{name: "max stays max", effort: "max", wantEffort: "max"},
		{name: "ultra maps to max", effort: "ultra", wantEffort: "max"},
		{name: "effort token is case and separator insensitive", effort: " X-High ", wantEffort: "max"},
		{name: "enabled thinking without effort maps to high", thinking: "enabled", wantEffort: "high"},
		{name: "adaptive thinking without effort maps to high", thinking: "adaptive", wantEffort: "high"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &apicompat.AnthropicRequest{Model: "glm-5.3"}
			if tc.effort != "" {
				req.OutputConfig = &apicompat.AnthropicOutputConfig{Effort: tc.effort}
			}
			if tc.thinking != "" {
				req.Thinking = &apicompat.AnthropicThinking{Type: tc.thinking}
			}
			require.True(t, normalizeGLM53AnthropicRequest(req, "glm-5.3"))
			require.NotNil(t, req.Thinking)
			require.Equal(t, "enabled", req.Thinking.Type)
			require.NotNil(t, req.OutputConfig)
			require.Equal(t, tc.wantEffort, req.OutputConfig.Effort)
		})
	}
}

func TestNormalizeGLM53AnthropicRequestLeavesOtherRequestsUnchanged(t *testing.T) {
	t.Run("non glm-5.3 model", func(t *testing.T) {
		req := &apicompat.AnthropicRequest{
			Thinking:     &apicompat.AnthropicThinking{Type: "adaptive"},
			OutputConfig: &apicompat.AnthropicOutputConfig{Effort: "medium"},
		}
		require.False(t, normalizeGLM53AnthropicRequest(req, "glm-4.5"))
		require.Equal(t, "adaptive", req.Thinking.Type)
		require.Equal(t, "medium", req.OutputConfig.Effort)
	})
	t.Run("no effort or thinking preference", func(t *testing.T) {
		req := &apicompat.AnthropicRequest{}
		require.False(t, normalizeGLM53AnthropicRequest(req, "glm-5.3"))
		require.Nil(t, req.Thinking)
		require.Nil(t, req.OutputConfig)
	})
	t.Run("unrecognized effort", func(t *testing.T) {
		req := &apicompat.AnthropicRequest{OutputConfig: &apicompat.AnthropicOutputConfig{Effort: "turbo"}}
		require.False(t, normalizeGLM53AnthropicRequest(req, "glm-5.3"))
		require.Equal(t, "turbo", req.OutputConfig.Effort)
		require.Nil(t, req.Thinking)
	})
}

func TestZhipuNativeAnthropicMessagesNormalizesGLM53Effort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name       string
		model      string
		body       string
		wantType   string
		wantEffort string
		wantSet    bool
	}{
		{
			name:       "glm-5.3 medium becomes high",
			model:      "glm-5.3",
			body:       `{"model":"glm-5.3","max_tokens":64,"stream":false,"output_config":{"effort":"medium"},"messages":[{"role":"user","content":"hello"}]}`,
			wantType:   "enabled",
			wantEffort: "high",
			wantSet:    true,
		},
		{
			name:       "glm-5.3 xhigh becomes max",
			model:      "glm-5.3",
			body:       `{"model":"glm-5.3","max_tokens":64,"stream":false,"output_config":{"effort":"xhigh"},"messages":[{"role":"user","content":"hello"}]}`,
			wantType:   "enabled",
			wantEffort: "max",
			wantSet:    true,
		},
		{
			name:       "other glm model keeps effort",
			model:      "glm-4.5",
			body:       `{"model":"glm-4.5","max_tokens":64,"stream":false,"output_config":{"effort":"medium"},"messages":[{"role":"user","content":"hello"}]}`,
			wantType:   "",
			wantEffort: "medium",
			wantSet:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(bytes.NewBufferString(
					`{"id":"msg_1","type":"message","role":"assistant","model":"` + tc.model + `","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{
				ID:       31,
				Platform: PlatformZhipu,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key":      "zhipu-key",
					"api_protocol": OpenAIAPIProtocolAnthropic,
					"api_base_urls": map[string]any{
						OpenAIAPIProtocolAnthropic: "https://zhipu.example/api/anthropic",
					},
				},
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			result, err := svc.ForwardAsAnthropic(context.Background(), c, account, []byte(tc.body), "", "")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "/api/anthropic/v1/messages", upstream.lastReq.URL.Path)

			sent := upstream.lastBody
			require.Equal(t, tc.model, gjson.GetBytes(sent, "model").String())
			require.Equal(t, tc.wantEffort, gjson.GetBytes(sent, "output_config.effort").String())
			if tc.wantSet {
				require.Equal(t, tc.wantType, gjson.GetBytes(sent, "thinking.type").String())
			}
		})
	}
}
