//go:build unit

package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestForwardGrokChatVisionConservesWireWithoutCacheIdentity(t *testing.T) {
	const body = `{"model":"grok-4.5","messages":[{"role":"user","content":[{"type":"text","text":"Compare these images"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ==","detail":"high"}},{"type":"input_image","image_url":"https://images.example.invalid/sample.png","detail":"low"}]}]}`
	for _, clientStream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", clientStream), func(t *testing.T) {
			request := strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"stream":%t}`, clientStream)
			rec, c, svc, account, upstream := setupGrokChatVisionWire(request, grokChatBridgeCompletedResponse("resp_vision", 20))
			require.Empty(t, resolveGrokCacheIdentity(c, []byte(request), "", "grok-4.5"))
			result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(request), "", "")
			require.NoError(t, err)
			require.Equal(t, grokChatResponsesEndpoint, result.UpstreamEndpoint)
			require.Equal(t, xai.DefaultCLIBaseURL+"/responses", upstream.lastReq.URL.String())
			wire := gjson.ParseBytes(upstream.lastBody)
			require.False(t, wire.Get("prompt_cache_key").Exists())
			parts := wire.Get("input.0.content")
			require.JSONEq(t, `[{"type":"input_text","text":"Compare these images"},{"type":"input_image","image_url":"data:image/png;base64,QQ==","detail":"high"},{"type":"input_image","image_url":"https://images.example.invalid/sample.png","detail":"low"}]`, parts.Raw)
			require.Contains(t, rec.Body.String(), "cached ok")
			if clientStream {
				require.Contains(t, rec.Body.String(), "data: [DONE]")
			}
		})
	}
}

func TestForwardGrokChatVisionIndependentRequestsKeepPartsWithoutCacheIdentity(t *testing.T) {
	const body = `{"model":"grok-4.5","messages":[{"role":"user","content":[{"type":"text","text":%q},{"type":"image_url","image_url":{"url":%q,"detail":"auto"}}]}]}`
	_, _, svc, account, upstream := setupGrokChatVisionWire("", nil)
	for i, imageURL := range []string{"data:image/png;base64,QQ==", "data:image/png;base64,Qg=="} {
		turn := fmt.Sprintf("vision turn %d", i+1)
		request := fmt.Sprintf(body, turn, imageURL)
		upstream.resp = grokChatBridgeCompletedResponse(fmt.Sprintf("resp_vision_%d", i+1), 0)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, grokChatRawEndpoint, strings.NewReader(request))
		require.Empty(t, resolveGrokCacheIdentity(c, []byte(request), "", "grok-4.5"))
		result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(request), "", "")
		require.NoError(t, err)
		require.Equal(t, grokChatResponsesEndpoint, result.UpstreamEndpoint)
		require.Equal(t, xai.DefaultCLIBaseURL+"/responses", upstream.lastReq.URL.String())
		wire := gjson.ParseBytes(upstream.lastBody)
		require.False(t, wire.Get("prompt_cache_key").Exists())
		require.Empty(t, upstream.lastReq.Header.Get("X-Grok-Conv-Id"))
		require.JSONEq(t, fmt.Sprintf(`[{"type":"input_text","text":%q},{"type":"input_image","image_url":%q,"detail":"auto"}]`, turn, imageURL), wire.Get("input.0.content").Raw)
		require.Contains(t, rec.Body.String(), "cached ok")
	}
}

func TestForwardGrokChatUnsafePartsAndTraeFieldsStayRaw(t *testing.T) {
	for _, tc := range []struct{ name, message, extra string }{
		{"unknown content part", `{"role":"user","content":[{"type":"text","text":"known"},{"type":"input_audio","input_audio":{"data":"QQ=="}}]}`, ""},
		{"empty parts", `{"role":"user","content":[]}`, ""},
		{"invalid image hidden by text", `{"role":"user","content":[{"type":"text","text":"known"},{"type":"image_url","image_url":{"url":"data:image/png;base64,"}}]}`, ""},
		{"unknown image field", `{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ==","future":true}}]}`, ""},
		{"assistant image would be flattened", `{"role":"assistant","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ=="}}]}`, ""},
		{"unsupported stop", `{"role":"user","content":"hi"}`, `,"stop":"end"`},
		{"unknown tool field", `{"role":"user","content":"hi"}`, `,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"},"future":true}}]`},
		{"unknown content part with function tool choice", `{"role":"user","content":[{"type":"text","text":"known"},{"type":"input_audio","input_audio":{"data":"QQ=="}}]}`, `,"tools":[{"type":"function","function":{"name":"lookup","description":"Lookup a value","parameters":{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]},"strict":false}}],"tool_choice":"auto","parallel_tool_calls":true`},
		{"unknown top-level field with function tool choice", `{"role":"user","content":"hi"}`, `,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":"auto","seed":7`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"grok-4.5","messages":[` + tc.message + `]` + tc.extra + `}`
			resp := grokCompactWireReply(http.StatusOK, `{"model":"grok-4.5","choices":[{"message":{"role":"assistant","content":"raw reply"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
			rec, c, svc, account, upstream := setupGrokChatVisionWire(body, resp)
			result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "explicit-cache-key", "")
			require.NoError(t, err)
			require.Equal(t, grokChatRawEndpoint, result.UpstreamEndpoint)
			require.Equal(t, xai.DefaultCLIBaseURL+"/chat/completions", upstream.lastReq.URL.String())
			original, wire := gjson.Parse(body), gjson.ParseBytes(upstream.lastBody)
			require.JSONEq(t, original.Get("messages").Raw, wire.Get("messages").Raw)
			if tools := original.Get("tools"); tools.Exists() {
				require.JSONEq(t, tools.Raw, wire.Get("tools").Raw)
			}
			if choice := original.Get("tool_choice"); choice.Exists() {
				require.JSONEq(t, choice.Raw, wire.Get("tool_choice").Raw)
			}
			if stop := original.Get("stop"); stop.Exists() {
				require.Equal(t, stop.String(), wire.Get("stop").String())
			}
			require.Contains(t, rec.Body.String(), "raw reply")
		})
	}
}

func TestForwardGrokChatEmptyContentArrayWithImageWithoutCacheIdentityStaysRaw(t *testing.T) {
	const body = `{"model":"grok-4.5","messages":[{"role":"user","content":[]},{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ==","detail":"high"}}]}]}`
	resp := grokCompactWireReply(http.StatusOK, `{"model":"grok-4.5","choices":[{"message":{"role":"assistant","content":"raw reply"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
	rec, c, svc, account, upstream := setupGrokChatVisionWire(body, resp)
	require.Empty(t, resolveGrokCacheIdentity(c, []byte(body), "", "grok-4.5"))
	result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "", "")
	require.NoError(t, err)
	require.Equal(t, grokChatRawEndpoint, result.UpstreamEndpoint)
	require.Equal(t, xai.DefaultCLIBaseURL+"/chat/completions", upstream.lastReq.URL.String())
	wire := gjson.ParseBytes(upstream.lastBody)
	require.False(t, wire.Get("prompt_cache_key").Exists())
	require.JSONEq(t, gjson.Get(body, "messages").Raw, wire.Get("messages").Raw)
	require.Contains(t, rec.Body.String(), "raw reply")
}

func setupGrokChatVisionWire(body string, resp *http.Response) (*httptest.ResponseRecorder, *gin.Context, *OpenAIGatewayService, *Account, *httpUpstreamRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, grokChatRawEndpoint, strings.NewReader(body))
	account := grokChatBridgeTestAccount(409)
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}}
	upstream := &httpUpstreamRecorder{resp: resp}
	svc := &OpenAIGatewayService{httpUpstream: upstream, grokTokenProvider: NewGrokTokenProvider(repo, nil), accountRepo: repo}
	return rec, c, svc, account, upstream
}
