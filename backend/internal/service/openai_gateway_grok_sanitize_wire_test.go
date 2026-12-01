//go:build unit

package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestForwardGrokResponsesSanitizationWire(t *testing.T) {
	const original = `{"model":"grok","metadata":{"user_id":"{\"session_id\":\"synthetic-user-session\"}","large_id":9007199254740993},"input":[{"type":"reasoning","content":null,"encrypted_content":"keep-opaque"},{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}],"tools":[{"type":"function","name":"objects","strict":true,"parameters":{"oneOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"number"}}}]}},{"type":"function","name":"mixed","strict":true,"parameters":{"type":"object","anyOf":[{"type":"object"},{"type":"string"}]}},{"type":"function","name":"explicit_null","parameters":{"type":null}}],"tool_choice":{"type":"function","name":"missing"}}`
	upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, `{"id":"resp_fixture","object":"response","model":"grok-4.5","output":[],"usage":{"input_tokens":2,"output_tokens":1}}`)}
	_, c, svc, account := setupGrokCompactWire(t, upstream)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(original))
	expectedIdentity := resolveGrokCacheIdentity(c, []byte(original), "", account.GetMappedModel("grok"))
	require.NotEmpty(t, expectedIdentity)
	_, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(original), "grok", false, time.Now())
	require.NoError(t, err)
	wire := gjson.ParseBytes(upstream.lastBody)
	require.Equal(t, expectedIdentity, wire.Get("prompt_cache_key").String())
	require.Equal(t, expectedIdentity, upstream.lastReq.Header.Get(grokConversationIDHeader))
	require.NotContains(t, string(upstream.lastBody), "synthetic-user-session")
	require.False(t, wire.Get("metadata.user_id").Exists())
	require.Equal(t, "9007199254740993", wire.Get("metadata.large_id").Raw)
	require.False(t, wire.Get("input.0.content").Exists())
	require.Equal(t, "keep-opaque", wire.Get("input.0.encrypted_content").String())
	require.False(t, wire.Get("tool_choice").Exists())
	require.Equal(t, int64(2), wire.Get("tools.0.parameters.oneOf.#").Int())
	require.True(t, wire.Get("tools.0.strict").Bool())
	require.JSONEq(t, `{"type":"object","properties":{},"additionalProperties":true}`, wire.Get("tools.1.parameters").Raw)
	require.Equal(t, gjson.False, wire.Get("tools.1.strict").Type)
	require.Equal(t, "object", wire.Get("tools.2.parameters.type").String())
}

func TestForwardGrokResponsesCompletedDiscoveryWire(t *testing.T) {
	const original = `{"model":"grok","tools":[{"type":"tool_search"},{"type":"function","name":"inspect","parameters":{"type":"object"}}],"input":[{"type":"tool_search_call","call_id":"search_fixture","arguments":{"query":"fixture"}},{"type":"tool_search_output","call_id":"search_fixture","execution":"client","status":"completed","tools":[{"type":"function","name":"inspect","parameters":{"type":"object"}},{"type":"namespace","name":"observation","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}]}],"tool_choice":{"type":"function","name":"lookup","namespace":"observation"}}`
	const reply = `{"id":"resp_discovery","object":"response","output":[{"id":"fc_fixture","type":"function_call","name":"observation__lookup","call_id":"call_fixture","arguments":"{}","future":{"keep":true,"id":-9007199254740993}}],"future":{"id":9007199254740993},"usage":{"input_tokens":3,"output_tokens":1}}`
	upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, reply)}
	rec, c, svc, account := setupGrokCompactWire(t, upstream)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(original))
	result, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(original), "grok", false, time.Now())
	require.NoError(t, err)
	require.Equal(t, "resp_discovery", result.ResponseID)
	wire := gjson.ParseBytes(upstream.lastBody)
	require.Len(t, wire.Get("tools.#(name==\"inspect\")#").Array(), 1)
	require.Equal(t, int64(3), wire.Get("tools.#").Int())
	require.Equal(t, "observation__lookup", wire.Get("tools.2.name").String())
	require.Equal(t, "observation__lookup", wire.Get("tool_choice.name").String())
	require.Equal(t, "function_call", wire.Get("input.0.type").String())
	require.Equal(t, "function_call_output", wire.Get("input.1.type").String())
	client := gjson.Get(rec.Body.String(), "output.0")
	require.Equal(t, "lookup", client.Get("name").String())
	require.Equal(t, "observation", client.Get("namespace").String())
	require.Equal(t, "call_fixture", client.Get("call_id").String())
	require.True(t, client.Get("future.keep").Bool())
	require.Equal(t, "-9007199254740993", client.Get("future.id").Raw)
	require.Equal(t, "9007199254740993", gjson.Get(rec.Body.String(), "future.id").Raw)
}

func TestPatchGrokResponsesDropsMalformedOrOrphanTools(t *testing.T) {
	for _, body := range []string{
		`{"input":"hi","tool_choice":"required"}`,
		`{"input":"hi","tools":null,"tool_choice":"required"}`,
		`{"input":"hi","tools":{"type":"function"},"tool_choice":"required"}`,
		`{"input":"hi","tools":[{"type":"unknown"}],"tool_choice":"required"}`,
	} {
		got, _, err := patchGrokResponsesBodyWithClientTools([]byte(body), "grok-4.5")
		require.NoError(t, err, body)
		require.False(t, gjson.GetBytes(got, "tools").Exists(), string(got))
		require.False(t, gjson.GetBytes(got, "tool_choice").Exists(), string(got))
	}
}

func TestForwardGrokRawChatRemovesExternalWebAccess(t *testing.T) {
	const body = `{"model":"grok","messages":[{"role":"user","content":"hi"}],"stop":"end","external_web_access":true,"tools":[{"type":"function","function":{"name":"lookup","external_web_access":false}}],"metadata":{"large_id":9007199254740993}}`
	upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, `{"model":"grok-4.5","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)}
	_, c, svc, account := setupGrokCompactWire(t, upstream)
	c.Request = httptest.NewRequest(http.MethodPost, grokChatRawEndpoint, strings.NewReader(body))
	result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "", "")
	require.NoError(t, err)
	require.Equal(t, 2, result.Usage.InputTokens)
	require.Equal(t, grokChatRawEndpoint, upstream.lastReq.URL.Path)
	require.NotContains(t, string(upstream.lastBody), "external_web_access")
	require.Equal(t, "9007199254740993", gjson.GetBytes(upstream.lastBody, "metadata.large_id").Raw)
}

func TestForwardGrokResponsesImageModelPointsToImagesEndpoint(t *testing.T) {
	const model = "grok-imagine-image"
	const body = `{"model":"` + model + `","input":"make a red dot"}`
	upstream := &httpUpstreamRecorder{}
	rec, c, svc, account := setupGrokCompactWire(t, upstream)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	result, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(body), model, false, time.Now())
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "model", gjson.Get(rec.Body.String(), "error.param").String())
	require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "/v1/images/generations")
	require.ErrorContains(t, err, "use /v1/images/generations instead")
	var failover *UpstreamFailoverError
	require.NotErrorAs(t, err, &failover)
	require.Nil(t, result)
	require.Empty(t, upstream.requests)
}
