package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC114MalformedHistoricalArgumentsSkipOnlyTheirOwnPair(t *testing.T) {
	input := json.RawMessage(`[
		{"type":"message","role":"user","content":"measure"},
		{"type":"function_call","name":"measure","call_id":"call_bad","arguments":"{\"qty\":"},
		{"type":"function_call_output","call_id":"call_bad","output":"discard this result"},
		{"type":"function_call","name":"measure","call_id":"call_empty","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_empty","output":"keep this result"},
		{"type":"function_call","name":"measure","call_id":"call_good","arguments":"{\"qty\":9007199254740993}"},
		{"type":"function_call_output","call_id":"call_good","output":"keep exact measurement"},
		{"type":"message","role":"user","content":"follow up"}
	]`)
	request, err := ResponsesToChatCompletionsRequest(&ResponsesRequest{Model: "fixture-model", Input: input})
	require.NoError(t, err)
	encoded, err := json.Marshal(request)
	require.NoError(t, err)
	wire := gjson.ParseBytes(encoded)
	require.NotContains(t, string(encoded), "call_bad")
	require.NotContains(t, string(encoded), "discard this result")
	calls := make(map[string]string)
	outputs := make(map[string]string)
	for _, message := range wire.Get("messages").Array() {
		for _, call := range message.Get("tool_calls").Array() {
			calls[call.Get("id").String()] = call.Get("function.arguments").String()
		}
		if message.Get("role").String() == "tool" {
			outputs[message.Get("tool_call_id").String()] = message.Get("content").String()
		}
	}
	require.Equal(t, map[string]string{"call_empty": `{}`, "call_good": `{"qty":9007199254740993}`}, calls)
	require.Equal(t, map[string]string{"call_empty": "keep this result", "call_good": "keep exact measurement"}, outputs)
	require.True(t, wire.Get(`messages.#(content=="follow up")`).Exists())
}
