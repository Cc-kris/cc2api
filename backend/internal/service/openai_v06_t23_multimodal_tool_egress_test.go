//go:build unit

package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06T23MultimodalFunctionEgressAcrossPlatforms(t *testing.T) {
	const body = `{"model":"grok-4.5","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"Compare"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ==","detail":"high"}},{"type":"image_url","image_url":{"url":"https://images.example.invalid/example.png","detail":"low"}}]}],"tools":[{"type":"function","function":{"name":"lookup","description":"Lookup a key","strict":false,"parameters":{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}}}],"tool_choice":"auto","parallel_tool_calls":false}`
	const content = `[{"type":"input_text","text":"Compare"},{"type":"input_image","image_url":"data:image/png;base64,QQ==","detail":"high"},{"type":"input_image","image_url":"https://images.example.invalid/example.png","detail":"low"}]`
	const tool = `{"type":"function","name":"lookup","description":"Lookup a key","strict":false,"parameters":{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}}`
	gin.SetMode(gin.TestMode)

	for _, platform := range []string{PlatformGrok, PlatformOpenAI} {
		t.Run(platform, func(t *testing.T) {
			response := grokChatBridgeCompletedResponse("resp_t23_fixture", 0)
			var c *gin.Context
			var svc *OpenAIGatewayService
			var account *Account
			var upstream *httpUpstreamRecorder
			wantURL := xai.DefaultCLIBaseURL + "/responses"
			if platform == PlatformGrok {
				_, c, svc, account, upstream = setupGrokChatVisionWire(body, response)
			} else {
				c, _ = gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, grokChatRawEndpoint, strings.NewReader(body))
				account = &Account{
					ID: 2301, Name: "fixture-openai-t23", Platform: platform, Type: AccountTypeAPIKey, Concurrency: 1,
					Credentials: map[string]any{"api_key": "synthetic-key", "base_url": "https://api.example.invalid"},
				}
				upstream = &httpUpstreamRecorder{resp: response}
				svc = &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				wantURL = "https://api.example.invalid/v1/responses"
			}
			c.Request.Header.Set("Content-Type", "application/json")
			result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "", "")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, wantURL, upstream.lastReq.URL.String())
			wire := gjson.ParseBytes(upstream.lastBody)
			require.JSONEq(t, content, wire.Get("input.0.content").Raw)
			require.JSONEq(t, "["+tool+"]", wire.Get("tools").Raw)
			require.Equal(t, "auto", wire.Get("tool_choice").String())
			require.Equal(t, "false", wire.Get("parallel_tool_calls").Raw)
			require.Empty(t, upstream.lastReq.Header.Get(grokConversationIDHeader))
		})
	}
}
