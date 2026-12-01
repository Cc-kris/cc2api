package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Exercise the request adapters and downstream wire, never a provider or a tool.
func TestAnthropicCompatToolFragmentsAndCompactSSE(t *testing.T) {
	const model = "claude-sonnet-4-5"
	const toolName = "lookup_weather"
	const callID = "toolu_weather_fixture"
	const arguments = `{"city":"Zürich"}`
	const spaced = `event: message_start
data: {"type":"message_start","message":{"id":"msg_tool_fixture","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","usage":{"input_tokens":11}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_weather_fixture","name":"lookup_weather","input":{ }}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}

event: ping
data: {"type":"ping"}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"Zürich\"}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":4}}

event: message_stop
data: {"type":"message_stop"}

`
	compact := strings.NewReplacer("event: ", "event:", "data: ", "data:").Replace(spaced)
	const tool = `"name":"lookup_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`
	for _, tc := range []struct {
		name, path, input string
		chat              bool
	}{
		{"chat", "/v1/chat/completions", `"messages":[{"role":"user","content":"What is the weather?"}],"tools":[{"type":"function","function":{` + tool + `}}]`, true},
		{"responses", "/v1/responses", `"input":"What is the weather?","tools":[{"type":"function",` + tool + `}]`, false},
	} {
		for _, framing := range []struct{ name, body string }{{"spaced", spaced}, {"compact", compact}} {
			for _, stream := range []bool{false, true} {
				t.Run(tc.name+"/"+framing.name+"/stream="+strconv.FormatBool(stream), func(t *testing.T) {
					upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(framing.body)),
					}}
					account := newAnthropicAPIKeyAccountForTest()
					account.Credentials["base_url"] = "https://anthropic-tool-fixture.invalid"
					svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
					body := `{"model":"` + model + `",` + tc.input + `,"stream":` + strconv.FormatBool(stream) + `}`
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
					forward := svc.ForwardAsResponses
					if tc.chat {
						forward = svc.ForwardAsChatCompletions
					}
					result, err := forward(c.Request.Context(), c, account, []byte(body), nil)
					require.Equal(t, 1, upstream.calls)
					require.Equal(t, http.MethodPost, upstream.lastReq.Method)
					require.Equal(t, "https://anthropic-tool-fixture.invalid/v1/messages?beta=true", upstream.lastReq.URL.String())
					require.True(t, gjson.GetBytes(upstream.lastBody, "stream").Bool())
					require.Equal(t, toolName, gjson.GetBytes(upstream.lastBody, "tools.0.name").String())
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, 11, result.Usage.InputTokens)
					require.Equal(t, 4, result.Usage.OutputTokens)
					require.Equal(t, http.StatusOK, rec.Code)
					wire := rec.Body.String()
					if !stream {
						require.True(t, gjson.Valid(wire), wire)
						path, idField, nameField, argField := "output", "call_id", "name", "arguments"
						if tc.chat {
							path, idField, nameField, argField = "choices.0.message.tool_calls", "id", "function.name", "function.arguments"
						}
						calls := gjson.Get(wire, path).Array()
						require.Len(t, calls, 1)
						require.Equal(t, callID, calls[0].Get(idField).String())
						require.Equal(t, toolName, calls[0].Get(nameField).String())
						require.Equal(t, arguments, calls[0].Get(argField).String())
						return
					}
					assertAnthropicCompatToolFragmentStream(t, wire, tc.chat, callID, toolName, arguments)
				})
			}
		}
	}
}

func assertAnthropicCompatToolFragmentStream(t *testing.T, wire string, chat bool, callID, toolName, arguments string) {
	t.Helper()
	var fragments []string
	var itemID string
	announced, finished, done, argumentsDone, pings := 0, 0, 0, 0, 0
	for _, line := range strings.Split(wire, "\n") {
		if line == ": ping" {
			require.True(t, chat, "Responses does not forward Anthropic ping")
			require.Len(t, fragments, 1, "the heartbeat stays between tool fragments")
			pings++
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		if data == "[DONE]" {
			require.Equal(t, 1, finished)
			done++
			continue
		}
		require.True(t, gjson.Valid(data), data)
		event := gjson.Parse(data)
		if chat {
			choice := event.Get("choices.0")
			if choice.Get("finish_reason").String() == "tool_calls" {
				require.Len(t, fragments, 2)
				finished++
			}
			for _, call := range choice.Get("delta.tool_calls").Array() {
				require.True(t, call.Get("index").Exists())
				require.Zero(t, call.Get("index").Int())
				if id := call.Get("id").String(); id != "" {
					announced++
					require.Equal(t, callID, id)
					require.Equal(t, toolName, call.Get("function.name").String())
					require.Empty(t, call.Get("function.arguments").String(), "the initial empty Anthropic input must not prefix the JSON fragments")
				} else {
					require.Equal(t, 1, announced)
					require.False(t, call.Get("function.name").Exists())
					fragments = append(fragments, call.Get("function.arguments").String())
				}
			}
			continue
		}
		switch event.Get("type").String() {
		case "response.output_item.added":
			announced++
			itemID = event.Get("item.id").String()
			require.NotEmpty(t, itemID)
			require.Equal(t, callID, event.Get("item.call_id").String())
			require.Equal(t, toolName, event.Get("item.name").String())
			require.Empty(t, event.Get("item.arguments").String(), "the initial empty Anthropic input must not prefix the JSON fragments")
		case "response.function_call_arguments.delta", "response.function_call_arguments.done":
			require.Equal(t, 1, announced)
			require.True(t, event.Get("output_index").Exists())
			require.Zero(t, event.Get("output_index").Int())
			require.Equal(t, itemID, event.Get("item_id").String())
			require.Equal(t, callID, event.Get("call_id").String())
			if event.Get("type").String() == "response.function_call_arguments.done" {
				require.Len(t, fragments, 2)
				require.Equal(t, arguments, event.Get("arguments").String())
				argumentsDone++
			} else {
				fragments = append(fragments, event.Get("delta").String())
			}
		case "response.completed":
			require.Equal(t, 1, argumentsDone)
			finished++
			require.Equal(t, itemID, event.Get("response.output.0.id").String())
			require.Equal(t, callID, event.Get("response.output.0.call_id").String())
			require.Equal(t, arguments, event.Get("response.output.0.arguments").String())
		case "ping", "response.failed", "response.incomplete":
			t.Fatalf("unexpected downstream SSE event: %s", data)
		}
	}
	require.Equal(t, []string{`{"city":`, `"Zürich"}`}, fragments, "the empty opening delta is not forwarded")
	require.Equal(t, 1, announced)
	require.Equal(t, 1, finished)
	if chat {
		require.Equal(t, 1, pings)
		require.Equal(t, 1, done)
	} else {
		require.Zero(t, pings)
		require.Zero(t, done)
	}
}
