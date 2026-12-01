//go:build unit

package service

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC126StandaloneInputSurvivesSameAccountBridge(t *testing.T) {
	const standalone = `{"type":"function_call_output","name":"create_thread","namespace":"codex_app","output":"<codex_delegation><source_thread_id>fixture-thread</source_thread_id><input>Summarize the sample paragraph.</input></codex_delegation>"}`
	const ordinary = `{"type":"function_call_output","call_id":"call_lookup","output":"fixture result"}`
	body := []byte(`{"type":"response.create","model":"gpt-5.4","input":[{"type":"message","role":"user","content":"sample paragraph"},` + standalone + `,{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},` + ordinary + `]}`)
	c, _ := newOpenAIV06RawPatchTestContext()
	account := &Account{ID: 126, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	normalized, changed, err := normalizeOpenAIResponsesWebSocketCompatibilityBody(body, account, false)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, body, normalized)
	upstream := &httpUpstreamRecorder{resp: grokWSWireReply("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture\",\"status\":\"completed\",\"output\":[]}}\n\n")}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
	_, err = svc.proxyOpenAIWSHTTPBridgeTurn(c.Request.Context(), c, account, "fixture-token", normalized, len(normalized), "gpt-5.4", "", "", "", "", 1, func([]byte) error { return nil })
	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	wire := gjson.ParseBytes(upstream.lastBody)
	require.Len(t, wire.Get("input").Array(), 4)
	require.JSONEq(t, standalone, wire.Get("input.1").Raw)
	require.False(t, wire.Get("input.1.call_id").Exists())
	require.JSONEq(t, ordinary, wire.Get("input.3").Raw)
}

func TestV06AC126ChatFallbackWireMatchesNativeDiscovery(t *testing.T) {
	const prefix = `{"model":"gpt-5.4","tools":[{"type":"tool_search"},{"type":"function","name":"inspect","parameters":{"type":"object"}}],"input":[{"type":"tool_search_call","call_id":"call_search","arguments":{"query":"sample"}},{"type":"tool_search_output","call_id":"call_search","execution":"client","status":"`
	const suffix = `","tools":[{"type":"function","name":"inspect","parameters":{"type":"object"}},{"type":"custom","name":"note"},{"type":"namespace","name":"samples","tools":[{"type":"function","name":"summarize","parameters":{"type":"object"}}]}]},{"type":"message","role":"user","content":"Please summarize the sample."}]}`
	for _, tc := range []struct {
		status string
		names  []string
	}{
		{"completed", []string{"tool_search", "inspect", "note", "samples__summarize"}},
		{"in_progress", []string{"tool_search", "inspect"}},
	} {
		t.Run(tc.status, func(t *testing.T) {
			body := []byte(prefix + tc.status + suffix)
			var native map[string]any
			require.NoError(t, json.Unmarshal(body, &native))
			_, _, err := apicompat.AdaptResponsesClientTools(native)
			require.NoError(t, err)
			nativeWire, err := json.Marshal(native)
			require.NoError(t, err)
			names := func(wire []byte, path string) []string {
				out := make([]string, 0)
				for _, tool := range gjson.GetBytes(wire, "tools").Array() {
					out = append(out, tool.Get(path).String())
				}
				return out
			}
			require.Equal(t, tc.names, names(nativeWire, "name"))
			c, _ := newOpenAIV06RawPatchTestContext()
			upstream := &httpUpstreamRecorder{resp: newOpenAIV06RawPatchTestResponse(http.StatusOK, `{"id":"chatcmpl_fixture","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"sample summary"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			_, err = svc.Forward(c.Request.Context(), c, forceChatResponsesFallbackAccount(), body)
			require.NoError(t, err)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, "/v1/chat/completions", upstream.lastReq.URL.Path)
			require.Equal(t, names(nativeWire, "name"), names(upstream.lastBody, "function.name"))
		})
	}
}
