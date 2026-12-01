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

// Unknown-tier accounts isolate tool choice sanitization from Free cache routing.
func TestGrokAC52UnsupportedToolChoiceMatrixWire(t *testing.T) {
	const functionTool = `{"type":"function","name":"lookup","parameters":{"type":"object"}}`
	tests := []struct {
		name       string
		toolChoice string
		wantChoice bool
	}{
		{name: "unknown choice type is dropped", toolChoice: `{"type":"fixture_unknown","name":"lookup"}`},
		{name: "namespace choice without tools is dropped", toolChoice: `{"type":"namespace","namespace":"functions"}`},
		{name: "function choice without matching tool is dropped", toolChoice: `{"type":"function","name":"missing"}`},
		{name: "required choice with supported tool is kept", toolChoice: `"required"`, wantChoice: true},
	}
	for _, tt := range tests {
		t.Run("responses "+tt.name, func(t *testing.T) {
			body := `{"model":"grok-4.5","input":"hi","tools":[` + functionTool + `],"tool_choice":` + tt.toolChoice + `}`
			upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_ac52_matrix", 1)}
			c, svc, account := setupGrokAC52MatrixAccount(t, upstream)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			_, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(body), "grok-4.5", false, time.Now())
			require.NoError(t, err)
			require.Len(t, upstream.requests, 1)
			wire := gjson.ParseBytes(upstream.lastBody)
			require.JSONEq(t, `[`+functionTool+`]`, wire.Get("tools").Raw)
			if tt.wantChoice {
				require.Equal(t, "required", wire.Get("tool_choice").String())
			} else {
				require.False(t, wire.Get("tool_choice").Exists(), string(upstream.lastBody))
			}
		})
	}
}

func TestGrokAC52UnsupportedToolChoiceRawChatForwardsWithoutInjection(t *testing.T) {
	tests := []struct {
		name       string
		toolChoice string
	}{
		{name: "object choice with nested function name", toolChoice: `{"type":"function","function":{"name":"missing"}}`},
		{name: "unknown choice type", toolChoice: `{"type":"fixture_unknown"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"model":"grok-4.5","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":` + tt.toolChoice + `}`
			upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, `{"model":"grok-4.5","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)}
			c, svc, account := setupGrokAC52MatrixAccount(t, upstream)
			c.Request = httptest.NewRequest(http.MethodPost, grokChatRawEndpoint, strings.NewReader(body))
			_, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "", "")
			require.NoError(t, err)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, grokChatRawEndpoint, upstream.lastReq.URL.Path)
			wire := gjson.ParseBytes(upstream.lastBody)
			require.JSONEq(t, tt.toolChoice, wire.Get("tool_choice").Raw)
			require.Equal(t, int64(1), wire.Get("tools.#").Int(), string(upstream.lastBody))
			require.Equal(t, "lookup", wire.Get("tools.0.function.name").String())
			require.NotContains(t, string(upstream.lastBody), `"web_search"`)
			require.NotContains(t, string(upstream.lastBody), `"x_search"`)
		})
	}
}

func TestGrokAC52UnsupportedToolChoiceMessagesWire(t *testing.T) {
	tests := []struct {
		name       string
		toolChoice string
		wantChoice bool
	}{
		{name: "named tool with declared function is kept", toolChoice: `{"type":"tool","name":"lookup"}`, wantChoice: true},
		{name: "named tool without declaration is dropped", toolChoice: `{"type":"tool","name":"missing"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"model":"grok-4.5","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}],"tool_choice":` + tt.toolChoice + `}`
			upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_ac52_messages", 1)}
			c, svc, account := setupGrokAC52MatrixAccount(t, upstream)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			_, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(body), "", "")
			require.NoError(t, err)
			require.Len(t, upstream.requests, 1)
			wire := gjson.ParseBytes(upstream.lastBody)
			require.Equal(t, int64(1), wire.Get("tools.#").Int(), string(upstream.lastBody))
			require.Equal(t, "lookup", wire.Get("tools.0.name").String())
			if tt.wantChoice {
				require.JSONEq(t, `{"type":"function","name":"lookup"}`, wire.Get("tool_choice").Raw)
			} else {
				require.False(t, wire.Get("tool_choice").Exists(), string(upstream.lastBody))
			}
		})
	}
}

func TestGrokAC52NonArrayResponsesInputWire(t *testing.T) {
	const tool = `{"type":"function","name":"lookup","parameters":{"type":"object"}}`
	for _, tc := range []struct{ name, input string }{
		{"missing", ""},
		{"string", `"additional_tools"`},
		{"object", `{"type":"additional_tools","tools":[{"type":"web_search"}]}`},
		{"null", `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"grok-4.5","tools":[` + tool + `]`
			if tc.input != "" {
				body += `,"input":` + tc.input
			}
			body += "}"
			upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_ac52_input", 1)}
			c, svc, account := setupGrokAC52MatrixAccount(t, upstream)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			_, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(body), "grok-4.5", false, time.Now())
			require.NoError(t, err)
			require.Len(t, upstream.requests, 1)
			wire := gjson.ParseBytes(upstream.lastBody)
			require.Equal(t, tc.input, wire.Get("input").Raw)
			require.JSONEq(t, `[`+tool+`]`, wire.Get("tools").Raw)
			require.False(t, wire.Get("tool_choice").Exists())
		})
	}
}

func setupGrokAC52MatrixAccount(t *testing.T, upstream *httpUpstreamRecorder) (*gin.Context, *OpenAIGatewayService, *Account) {
	t.Helper()
	_, c, svc, account := setupGrokCompactWire(t, upstream)
	account = grokChatBridgeTestAccount(account.ID)
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{account.ID: account},
	}}
	svc.grokTokenProvider = NewGrokTokenProvider(repo, nil)
	return c, svc, account
}
