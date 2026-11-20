package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// TestV06AC146AntigravityCompatToolContinuation sends a synthetic prior tool call and its
// result, then checks the continuation request that reaches the controlled Gemini upstream.
// The upstream is a fixture: no tool runs, no OAuth refresh, no real provider or tokens.
func TestV06AC146AntigravityCompatToolContinuation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = ac146StreamModel
	const completed = `data: {"response":{"responseId":"continuation-fixture","candidates":[{"content":{"parts":[{"text":"continued answer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":21,"candidatesTokenCount":4}}}` + "\n\n"

	for _, tc := range []struct {
		name, path, body, textPath string
		handle                     func(*GatewayHandler, *gin.Context)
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
		for _, mode := range []struct {
			name   string
			stream bool
		}{{"buffered", false}, {"streaming", true}} {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				steps := []streamBillingUpstreamStep{{body: completed}}
				w, h, upstream := ac146StreamServe(t, tc.path, tc.handle, steps,
					`{"model":"`+model+`","stream":`+strconv.FormatBool(mode.stream)+`,`+tc.body+`,"max_tokens":256}`)

				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				if mode.stream {
					assertAC146ContinuedStream(t, tc.path, w.Body.String())
				} else {
					require.True(t, gjson.Valid(w.Body.String()), "one complete JSON response should be written")
					require.Equal(t, "continued answer", gjson.Get(w.Body.String(), tc.textPath).String())
				}

				// Exactly one upstream call, carrying the prior call/result pair by name.
				require.Equal(t, 1, h.upstream.callCount(1471))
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
				require.EqualValues(t, 1471, logs[0].AccountID)
				require.Equal(t, 21, logs[0].InputTokens)
				require.Equal(t, 4, logs[0].OutputTokens)
				_, billingCalls := h.billing.snapshot()
				require.Equal(t, 1, billingCalls)
			})
		}
	}
}

func assertAC146ContinuedStream(t *testing.T, path, body string) {
	t.Helper()
	frames := requireExactSSEFrames(t, body)
	var text strings.Builder
	var terminals int
	for i, frame := range frames {
		if path == "/v1/chat/completions" {
			if frame == "data: [DONE]" {
				terminals++
				require.Equal(t, len(frames)-1, i)
				continue
			}
			payload := strings.TrimPrefix(frame, "data: ")
			require.True(t, gjson.Valid(payload))
			text.WriteString(gjson.Get(payload, "choices.0.delta.content").String())
			continue
		}
		lines := strings.Split(frame, "\n")
		require.Len(t, lines, 2)
		payload := strings.TrimPrefix(lines[1], "data: ")
		require.True(t, gjson.Valid(payload))
		typ := gjson.Get(payload, "type").String()
		require.Equal(t, "event: "+typ, lines[0])
		require.NotEqual(t, "response.failed", typ)
		switch typ {
		case "response.output_text.delta":
			text.WriteString(gjson.Get(payload, "delta").String())
		case "response.completed":
			terminals++
			require.Equal(t, len(frames)-1, i)
		}
	}
	require.Equal(t, 1, terminals)
	require.Equal(t, "continued answer", text.String())
}
