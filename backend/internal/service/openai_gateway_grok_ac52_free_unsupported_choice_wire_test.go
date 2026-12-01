//go:build unit

package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// AC52: verify the actual in-process captured egress for a positively detected
// Free-tier synthetic OAuth account that sends an unsupported explicit
// tool_choice. These complement (and deliberately do not replace) the
// unknown-tier choice matrix and the four-entry auto/none matrix: only a known
// Free account makes the cache-route augmentation run at all, so the two
// families answer different questions.
//
// Converted requests may drop unsupported choices, but must not enable native
// tools as a side effect. Raw Chat retains the original request semantics.

const ac52FreeFunctionTool = `{"type":"function","name":"lookup","parameters":{"type":"object"}}`

func setupGrokAC52FreeWire(t *testing.T, upstream *httpUpstreamRecorder) (*gin.Context, *OpenAIGatewayService, *Account) {
	t.Helper()
	_, c, svc, seed := setupGrokCompactWire(t, upstream)
	account := grokChatBridgeTestAccount(seed.ID)
	// Positive Free evidence: known OAuth, explicit Free tier, no paid signal.
	account.Credentials["subscription_tier"] = "free"
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{account.ID: account},
	}}
	svc.grokTokenProvider = NewGrokTokenProvider(repo, nil)
	require.True(t, isKnownGrokFreeAccount(account), "fixture must be positively detected as Free")
	return c, svc, account
}

func grokAC52FreeEgress(t *testing.T, upstream *httpUpstreamRecorder) gjson.Result {
	t.Helper()
	require.Len(t, upstream.requests, 1)
	require.NotNil(t, upstream.lastReq)
	require.Equal(t, http.MethodPost, upstream.lastReq.Method)
	require.NotEmpty(t, upstream.lastBody, "egress body must be captured in-process")
	return gjson.ParseBytes(upstream.lastBody)
}

func grokAC52FreeToolTypes(wire gjson.Result) []string {
	tools := wire.Get("tools").Array()
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		name := tool.Get("name").String()
		if name == "" {
			// Raw Chat keeps the nested Chat declaration shape.
			name = tool.Get("function.name").String()
		}
		if name != "" {
			out = append(out, tool.Get("type").String()+":"+name)
			continue
		}
		out = append(out, tool.Get("type").String())
	}
	return out
}

// Responses drops the unsupported choice without broadening the tool list.
func TestGrokAC52FreeUnsupportedChoiceResponsesEgress(t *testing.T) {
	for _, tc := range []struct{ name, choice string }{
		{name: "function choice without matching declaration", choice: `{"type":"function","name":"missing"}`},
		{name: "unknown choice type", choice: `{"type":"fixture_unknown","name":"lookup"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"grok-4.5","input":"hi","tools":[` + ac52FreeFunctionTool + `],"tool_choice":` + tc.choice + `}`
			upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_ac52_free_responses", 1)}
			c, svc, account := setupGrokAC52FreeWire(t, upstream)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			c.Request.Header.Set("session_id", "fixture-ac52-free-responses")

			_, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(body), "grok-4.5", false, time.Now())
			require.NoError(t, err)

			wire := grokAC52FreeEgress(t, upstream)
			require.Contains(t, upstream.lastReq.URL.Path, "/responses", string(upstream.lastBody))
			require.False(t, wire.Get("tool_choice").Exists(), "unsupported choice must not reach egress: %s", upstream.lastBody)
			require.Equal(t, []string{"function:lookup"}, grokAC52FreeToolTypes(wire), string(upstream.lastBody))
			require.Equal(t, "object", wire.Get("tools.0.parameters.type").String(), string(upstream.lastBody))
			require.NotEmpty(t, wire.Get("prompt_cache_key").String(), string(upstream.lastBody))
			require.Equal(t, wire.Get("prompt_cache_key").String(), upstream.lastReq.Header.Get(grokConversationIDHeader))
		})
	}
}

// Messages ingress: the Free cache route inspects the pre-sanitization intent
// body, where the unsupported Anthropic named choice is still an object, so the
// route declines and no native search declaration is appended. Only the
// unsupported choice is removed.
func TestGrokAC52FreeUnsupportedChoiceMessagesEgress(t *testing.T) {
	body := `{"model":"grok-4.5","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}],"tool_choice":{"type":"tool","name":"missing"}}`
	upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_ac52_free_messages", 1)}
	c, svc, account := setupGrokAC52FreeWire(t, upstream)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	c.Request.Header.Set("session_id", "fixture-ac52-free-messages")

	_, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(body), "", "")
	require.NoError(t, err)

	wire := grokAC52FreeEgress(t, upstream)
	require.True(t, strings.HasSuffix(strings.TrimRight(upstream.lastReq.URL.Path, "/"), "/responses"), upstream.lastReq.URL.Path)
	require.False(t, wire.Get("tool_choice").Exists(), "unsupported named choice must not reach egress: %s", upstream.lastBody)
	require.Equal(t, []string{"function:lookup"}, grokAC52FreeToolTypes(wire), string(upstream.lastBody))
	require.NotEmpty(t, wire.Get("prompt_cache_key").String(), string(upstream.lastBody))
}

// Raw Chat ingress: the unsupported object choice is not bridgeable, so the
// whole request takes the raw Chat Completions fallback. No tool sanitization
// and no Free cache-route augmentation run on that path.
func TestGrokAC52FreeUnsupportedChoiceRawChatEgress(t *testing.T) {
	choice := `{"type":"function","function":{"name":"missing"}}`
	body := `{"model":"grok-4.5","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":` + choice + `}`
	upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, `{"model":"grok-4.5","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)}
	c, svc, account := setupGrokAC52FreeWire(t, upstream)
	c.Request = httptest.NewRequest(http.MethodPost, grokChatRawEndpoint, strings.NewReader(body))
	c.Request.Header.Set("session_id", "fixture-ac52-free-chat")

	_, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "", "")
	require.NoError(t, err)

	wire := grokAC52FreeEgress(t, upstream)
	require.True(t, strings.HasSuffix(strings.TrimRight(upstream.lastReq.URL.Path, "/"), "/chat/completions"), upstream.lastReq.URL.Path)
	require.JSONEq(t, choice, wire.Get("tool_choice").Raw, "raw Chat must preserve the client choice: %s", upstream.lastBody)
	require.Equal(t, []string{"function:lookup"}, grokAC52FreeToolTypes(wire), string(upstream.lastBody))
	// Raw Chat keeps the nested declaration; nothing flattens it for xAI.
	require.Equal(t, "lookup", wire.Get("tools.0.function.name").String(), string(upstream.lastBody))
	require.False(t, wire.Get("tools.0.name").Exists(), string(upstream.lastBody))
	require.NotContains(t, string(upstream.lastBody), `"web_search"`)
	require.NotContains(t, string(upstream.lastBody), `"x_search"`)
	require.False(t, wire.Get("prompt_cache_key").Exists(), string(upstream.lastBody))
}

// The WS bridge applies the same guard as the Responses ingress.
func TestGrokAC52FreeUnsupportedChoiceWSBridgeEgress(t *testing.T) {
	choice := `{"type":"function","name":"missing"}`
	body := []byte(`{"type":"response.create","model":"grok-4.5","input":"hi","tools":[` + ac52FreeFunctionTool + `],"tool_choice":` + choice + `}`)
	upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_ac52_free_ws", 1)}
	c, svc, account := setupGrokAC52FreeWire(t, upstream)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/ws", strings.NewReader(string(body)))
	c.Request.Header.Set("session_id", "fixture-ac52-free-ws")

	identity, err := resolveGrokWSCacheIdentity(c, account, body, "grok-4.5")
	require.NoError(t, err)
	require.NotEmpty(t, identity)

	_, err = svc.proxyOpenAIWSHTTPBridgeTurn(c.Request.Context(), c, account, "fixture-token", body, len(body), "grok-4.5", "", "", "", identity, 1, func([]byte) error { return nil })
	require.NoError(t, err)

	wire := grokAC52FreeEgress(t, upstream)
	require.True(t, strings.HasSuffix(strings.TrimRight(upstream.lastReq.URL.Path, "/"), "/responses"), upstream.lastReq.URL.Path)
	require.False(t, wire.Get("tool_choice").Exists(), "unsupported choice must not reach egress: %s", upstream.lastBody)
	require.Equal(t, []string{"function:lookup"}, grokAC52FreeToolTypes(wire), string(upstream.lastBody))
	require.NotEmpty(t, wire.Get("prompt_cache_key").String(), string(upstream.lastBody))
}

// The same logical unsupported selection diverges by ingress: raw Chat keeps it
// while the converted Responses entry removes it. Neither adds search tools.
func TestGrokAC52FreeUnsupportedChoiceRawChatAndConvertedDoNotAddTools(t *testing.T) {
	const choice = `{"type":"function","function":{"name":"missing"}}`

	rawBody := `{"model":"grok-4.5","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":` + choice + `}`
	rawUpstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, `{"model":"grok-4.5","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)}
	rawCtx, rawSvc, rawAccount := setupGrokAC52FreeWire(t, rawUpstream)
	rawCtx.Request = httptest.NewRequest(http.MethodPost, grokChatRawEndpoint, strings.NewReader(rawBody))
	rawCtx.Request.Header.Set("session_id", "fixture-ac52-free-compare-raw")
	_, err := rawSvc.ForwardAsChatCompletions(rawCtx.Request.Context(), rawCtx, rawAccount, []byte(rawBody), "", "")
	require.NoError(t, err)
	rawWire := grokAC52FreeEgress(t, rawUpstream)
	require.JSONEq(t, choice, rawWire.Get("tool_choice").Raw, string(rawUpstream.lastBody))

	convertedBody := `{"model":"grok-4.5","input":"hi","tools":[` + ac52FreeFunctionTool + `],"tool_choice":` + choice + `}`
	convertedUpstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_ac52_free_compare", 1)}
	convertedCtx, convertedSvc, convertedAccount := setupGrokAC52FreeWire(t, convertedUpstream)
	convertedCtx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(convertedBody))
	convertedCtx.Request.Header.Set("session_id", "fixture-ac52-free-compare-converted")
	_, err = convertedSvc.forwardGrokResponses(convertedCtx.Request.Context(), convertedCtx, convertedAccount, []byte(convertedBody), "grok-4.5", false, time.Now())
	require.NoError(t, err)
	convertedWire := grokAC52FreeEgress(t, convertedUpstream)

	require.True(t, rawWire.Get("tool_choice").Exists())
	require.False(t, convertedWire.Get("tool_choice").Exists())
	require.Equal(t, []string{"function:lookup"}, grokAC52FreeToolTypes(rawWire))
	require.Equal(t, []string{"function:lookup"}, grokAC52FreeToolTypes(convertedWire))
	require.Equal(t, "lookup", rawWire.Get("tools.0.function.name").String())
	require.Equal(t, "lookup", convertedWire.Get("tools.0.name").String(), "converted Responses egress is flattened")
}
