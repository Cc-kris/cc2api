//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// AC95 T23: the raw Chat Completions path bypasses the shared Responses
// sanitizer, so it strips the redundant automatic view_image tool itself when
// the current turn already carries the inline image Grok will read directly.
func TestStripRedundantGrokChatViewImageTool_Matrix(t *testing.T) {
	inlineImage := `[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QUE="}}]`
	tests := []struct {
		name       string
		body       string
		wantChange bool
		assert     func(t *testing.T, out []byte)
	}{
		{
			name:       "strips automatic view_image beside inline image",
			body:       `{"messages":[{"role":"user","content":` + inlineImage + `}],"tools":[{"type":"function","function":{"name":"lookup"}},{"type":"function","function":{"name":"view_image"}}],"tool_choice":"auto","parallel_tool_calls":true}`,
			wantChange: true,
			assert: func(t *testing.T, out []byte) {
				require.Equal(t, `[{"type":"function","function":{"name":"lookup"}}]`, gjson.GetBytes(out, "tools").Raw)
				require.Equal(t, "auto", gjson.GetBytes(out, "tool_choice").String())
			},
		},
		{
			name:       "keeps view_image when the turn has no image",
			body:       `{"messages":[{"role":"user","content":"plain text"}],"tools":[{"type":"function","function":{"name":"view_image"}}]}`,
			wantChange: false,
		},
		{
			name:       "keeps view_image when tool_choice forces it",
			body:       `{"messages":[{"role":"user","content":` + inlineImage + `}],"tools":[{"type":"function","function":{"name":"view_image"}}],"tool_choice":{"type":"function","function":{"name":"view_image"}}}`,
			wantChange: false,
		},
		{
			name:       "keeps body when only a non-function view_image entry exists",
			body:       `{"messages":[{"role":"user","content":` + inlineImage + `}],"tools":[{"type":"web_search","name":"view_image"}]}`,
			wantChange: false,
		},
		{
			name:       "drops empty tools and auto tool_choice",
			body:       `{"messages":[{"role":"user","content":` + inlineImage + `}],"tools":[{"type":"function","function":{"name":"view_image"}}],"tool_choice":"auto","parallel_tool_calls":true}`,
			wantChange: true,
			assert: func(t *testing.T, out []byte) {
				require.False(t, gjson.GetBytes(out, "tools").Exists())
				require.False(t, gjson.GetBytes(out, "tool_choice").Exists())
				require.False(t, gjson.GetBytes(out, "parallel_tool_calls").Exists())
			},
		},
		{
			name:       "required tool_choice survives an emptied tool list",
			body:       `{"messages":[{"role":"user","content":` + inlineImage + `}],"tools":[{"type":"function","function":{"name":"view_image"}}],"tool_choice":"required"}`,
			wantChange: false,
		},
		{
			name:       "ignores a trailing assistant message",
			body:       `{"messages":[{"role":"user","content":` + inlineImage + `},{"role":"assistant","content":"ok"}],"tools":[{"type":"function","function":{"name":"view_image"}}]}`,
			wantChange: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := stripRedundantGrokChatViewImageTool([]byte(tt.body))
			require.NoError(t, err)
			if !tt.wantChange {
				require.Equal(t, tt.body, string(out))
				return
			}
			require.NotEqual(t, tt.body, string(out))
			require.True(t, gjson.ValidBytes(out))
			tt.assert(t, out)
		})
	}
}

func TestGrokConvertedIngressDropsAutomaticViewImage(t *testing.T) {
	for _, tt := range []struct {
		name, path, body string
	}{
		{"Chat via Responses", "/v1/chat/completions", `{"model":"grok-4.5","messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QUE="}}]}],"tools":[{"type":"function","function":{"name":"view_image","parameters":{"type":"object"}}},{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":"auto"}`},
		{"Messages", "/v1/messages", `{"model":"grok-4.5","max_tokens":128,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"QUE="}}]}],"tools":[{"name":"view_image","input_schema":{"type":"object"}},{"name":"lookup","input_schema":{"type":"object"}}],"tool_choice":{"type":"auto"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			c.Set("api_key", &APIKey{ID: 7991})
			account := grokChatBridgeTestAccount(799)
			repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}}
			upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_inline_image", 0)}
			svc := &OpenAIGatewayService{httpUpstream: upstream, grokTokenProvider: NewGrokTokenProvider(repo, nil), accountRepo: repo}
			forward := svc.ForwardAsChatCompletions
			if tt.path == "/v1/messages" {
				forward = svc.ForwardAsAnthropic
			}
			result, err := forward(t.Context(), c, account, []byte(tt.body), "", "")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, "/v1/responses", upstream.lastReq.URL.Path)
			require.Equal(t, "data:image/png;base64,QUE=", gjson.GetBytes(upstream.lastBody, `input.0.content.#(type=="input_image").image_url`).String())
			require.False(t, gjson.GetBytes(upstream.lastBody, `tools.#(name=="view_image")`).Exists())
			require.True(t, gjson.GetBytes(upstream.lastBody, `tools.#(name=="lookup")`).Exists())
		})
	}
}

func TestGrokResponsesKeepsExplicitViewImageAndHistoricalImages(t *testing.T) {
	const image = `{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,QUE="}]}`
	const tool = `{"type":"function","name":"view_image","parameters":{"type":"object"}}`
	for _, tt := range []struct{ name, body string }{
		{"explicit choice", `{"input":[` + image + `],"tools":[` + tool + `],"tool_choice":{"type":"function","name":"view_image"}}`},
		{"only required tool", `{"input":[` + image + `],"tools":[` + tool + `],"tool_choice":"required"}`},
		{"image in previous turn", `{"input":[` + image + `,{"role":"assistant","content":[{"type":"output_text","text":"ok"}]},{"role":"user","content":[{"type":"input_text","text":"next"}]}],"tools":[` + tool + `]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := stripRedundantGrokViewImageTool([]byte(tt.body), "input")
			require.NoError(t, err)
			require.Equal(t, tt.body, string(out))
		})
	}
}

// The stripping must happen on the real production path: the raw Chat forward
// sends the upstream body without the redundant view_image tool.
func TestForwardAsRawChatCompletions_GrokDropsRedundantViewImage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"grok-4.5","messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QUE="}}]}],"tools":[{"type":"function","function":{"name":"view_image","description":"view an image"}},{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":"auto"}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstreamBody := `{"id":"chatcmpl_grok_vision","object":"chat.completion","model":"grok-4.5","choices":[{"index":0,"message":{"role":"assistant","content":"it is an image"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	account := &Account{
		ID:          103,
		Name:        "raw-grok-apikey-vision",
		Platform:    PlatformGrok,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "xai-test",
			"base_url": "https://xai.test/v1/",
		},
	}

	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, upstream.lastReq)
	wire := upstream.lastBody
	require.Equal(t, "https://xai.test/v1/chat/completions", upstream.lastReq.URL.String())
	require.NotContains(t, string(wire), "view_image")
	require.Equal(t, `[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]`, gjson.GetBytes(wire, "tools").Raw)
	require.Equal(t, "data:image/png;base64,QUE=", gjson.GetBytes(wire, "messages.0.content.1.image_url.url").String())
}
