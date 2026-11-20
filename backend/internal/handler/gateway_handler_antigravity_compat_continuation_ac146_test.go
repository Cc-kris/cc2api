package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestV06AC146AntigravityCompatToolContinuation sends a synthetic prior tool call and its
// result, then checks the continuation request that reaches the controlled Gemini upstream.
// The upstream is a fixture: no tool runs, no OAuth refresh, no real provider or tokens.
func TestV06AC146AntigravityCompatToolContinuation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "gemini-3.1-pro-high"
	const completed = `data: {"response":{"responseId":"continuation-fixture","candidates":[{"content":{"parts":[{"text":"continued answer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":21,"candidatesTokenCount":4}}}` + "\n\n"

	for _, tc := range []struct {
		name, path, body, textPath, wantCall string
		handle                               func(*GatewayHandler, *gin.Context)
	}{
		{
			name: "chat completions",
			path: "/v1/chat/completions",
			body: `"messages":[` +
				`{"role":"user","content":"look up fixture"},` +
				`{"role":"assistant","content":null,"tool_calls":[{"id":"call_fixture","type":"function","function":{"name":"fixture_lookup","arguments":"{\"q\":\"fixture-query\"}"}}]},` +
				`{"role":"tool","tool_call_id":"call_fixture","content":"fixture-result"}` +
				`]`,
			textPath: "choices.0.message.content",
			handle:   (*GatewayHandler).ChatCompletions,
		},
		{
			name: "responses",
			path: "/v1/responses",
			body: `"input":[` +
				`{"type":"message","role":"user","content":"look up fixture"},` +
				`{"type":"function_call","call_id":"call_fixture","name":"fixture_lookup","arguments":"{\"q\":\"fixture-query\"}"},` +
				`{"type":"function_call_output","call_id":"call_fixture","output":"fixture-result"}` +
				`]`,
			textPath: "output.0.content.0.text",
			handle:   (*GatewayHandler).Responses,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newStreamBillingAccount(1463, 0, 1)
			account.Platform, account.Type = service.PlatformAntigravity, service.AccountTypeOAuth
			account.Credentials = map[string]any{
				"access_token":  "synthetic-ac146-access-token",
				"project_id":    "fixture-project",
				"model_mapping": map[string]any{model: model},
			}
			h := newStreamBillingHarness(t, false, []*service.Account{account}, map[int64][]streamBillingUpstreamStep{
				account.ID: {{body: completed}},
			})
			t.Cleanup(h.cleanup)
			h.group.Platform = service.PlatformAntigravity
			provider := service.NewAntigravityTokenProvider(nil, nil, nil)
			upstream := &ac146AntigravityUpstream{streamBillingUpstream: h.upstream}
			settings := service.NewSettingService(nil, nil)
			h.handler.antigravityGatewayService = service.NewAntigravityGatewayService(nil, nil, nil, provider, nil, upstream, settings, nil)

			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"model":"`+model+`","stream":false,`+tc.body+`,"max_tokens":256}`))
			req.Header.Set("Content-Type", "application/json")
			ctx := context.WithValue(req.Context(), ctxkey.Group, h.apiKey.Group)
			c.Request = req.WithContext(context.WithValue(ctx, ctxkey.RequestID, "ac146-continuation-request"))
			c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
			tc.handle(h.handler, c)

			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.True(t, gjson.Valid(w.Body.String()), "one complete JSON response should be written")
			require.Equal(t, "continued answer", gjson.Get(w.Body.String(), tc.textPath).String())

			// Exactly one upstream call, carrying the prior call/result pair by name.
			require.Equal(t, 1, h.upstream.callCount(account.ID))
			require.Len(t, upstream.requests, 1)
			sent := gjson.ParseBytes(upstream.requests[0].body)
			contents := sent.Get("request.contents")
			require.Equal(t, int64(3), contents.Get("#").Int(), contents.Raw)
			require.Equal(t, "user", contents.Get("0.role").String())
			require.Equal(t, "model", contents.Get("1.role").String())
			require.Equal(t, "fixture_lookup", contents.Get("1.parts.0.functionCall.name").String())
			require.Equal(t, "fixture-query", contents.Get("1.parts.0.functionCall.args.q").String())
			require.Equal(t, "user", contents.Get("2.role").String())
			require.Equal(t, "fixture_lookup", contents.Get("2.parts.0.functionResponse.name").String())
			require.Contains(t, contents.Get("2.parts.0.functionResponse").Raw, "fixture-result")
			require.False(t, contents.Get("1.parts.0.functionCall.id").Exists())
			require.False(t, contents.Get("2.parts.0.functionResponse.id").Exists())

			// One client request yields one usage record and one billing charge.
			logs := h.usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, account.ID, logs[0].AccountID)
			require.Equal(t, 21, logs[0].InputTokens)
			require.Equal(t, 4, logs[0].OutputTokens)
			_, billingCalls := h.billing.snapshot()
			require.Equal(t, 1, billingCalls)
		})
	}
}
