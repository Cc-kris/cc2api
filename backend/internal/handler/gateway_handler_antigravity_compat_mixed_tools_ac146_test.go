package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC146AntigravityCompatResponsesStreamWithMixedToolDeclarations(t *testing.T) {
	const body = `{"model":"` + ac146StreamModel + `","stream":true,"input":"hello","tools":[` +
		`{"type":"function","name":"fixture_function","parameters":{"type":"object","properties":{}}},` +
		`{"type":"web_search"},{"type":"code_execution"}]}`
	// The in-process upstream only returns text and usage; no declared tool is executed.
	steps := []streamBillingUpstreamStep{{body: ac146StreamTextChunk + ac146StreamFinalChunk}}
	w, h, upstream := ac146StreamServe(t, "/v1/responses", (*GatewayHandler).Responses, steps, body)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
	require.Equal(t, []string{"/v1internal:streamGenerateContent"}, upstream.paths)
	require.Len(t, h.upstream.requests, 1)
	request := h.upstream.requests[0]
	require.True(t, gjson.ValidBytes(request.body))
	tools := gjson.GetBytes(request.body, "request.tools")
	require.True(t, tools.IsArray(), "outgoing tools: %s", tools.Raw)
	var functions []string
	var search, codeExecution bool
	for _, tool := range tools.Array() {
		for _, decl := range tool.Get("functionDeclarations").Array() {
			functions = append(functions, decl.Get("name").String())
		}
		search = search || tool.Get("googleSearch").IsObject()
		codeExecution = codeExecution || tool.Get("codeExecution").IsObject()
	}
	require.Equal(t, []string{"fixture_function"}, functions)
	require.True(t, search, "web_search must become googleSearch")
	require.True(t, codeExecution, "code_execution must remain a built-in")
	require.Equal(t, gjson.True, gjson.GetBytes(request.body, "request.toolConfig.includeServerSideToolInvocations").Type)

	frames := requireExactSSEFrames(t, w.Body.String())
	var text strings.Builder
	var completed int
	for i, frame := range frames {
		lines := strings.Split(frame, "\n")
		require.Len(t, lines, 2, "frame %d", i)
		require.True(t, strings.HasPrefix(lines[1], "data: "), "frame %d", i)
		payload := strings.TrimPrefix(lines[1], "data: ")
		require.True(t, gjson.Valid(payload), "frame %d", i)
		typ := gjson.Get(payload, "type").String()
		require.Equal(t, "event: "+typ, lines[0])
		switch typ {
		case "response.output_text.delta":
			text.WriteString(gjson.Get(payload, "delta").String())
		case "response.completed":
			completed++
			require.Equal(t, len(frames)-1, i, "completion must be terminal")
		case "response.failed", "response.incomplete", "error":
			t.Fatalf("unexpected failure event: %s", frame)
		}
	}
	require.Equal(t, "Hello", text.String())
	require.Equal(t, 1, completed)

	applied, calls := h.billing.snapshot()
	require.Equal(t, 1, calls)
	require.Len(t, applied, 1)
	charge := applied[0]
	require.Equal(t, request.accountID, charge.AccountID)
	require.Equal(t, 8, charge.InputTokens)
	require.Equal(t, 3, charge.OutputTokens)
	require.Positive(t, charge.BalanceCost)
	logs := h.usage.snapshot()
	require.Len(t, logs, 1)
	require.Equal(t, charge.RequestID, logs[0].RequestID)
	require.Equal(t, charge.AccountID, logs[0].AccountID)
	require.Equal(t, charge.InputTokens, logs[0].InputTokens)
	require.Equal(t, charge.OutputTokens, logs[0].OutputTokens)
}
