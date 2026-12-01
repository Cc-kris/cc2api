//go:build unit

package service

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// AC95 T23 / R15: Grok Shell sends local images as tool output media. xAI's
// ModelInput requires function_call_output.output to be a string, so the media
// must leave the tool reply and reappear in one following user input_image turn.
// These tests assert the behaviour at the production outbound boundary: the
// Grok HTTP Responses path (forwardGrokResponses) and the Responses WS->HTTP
// bridge (proxyOpenAIWSHTTPBridgeTurn). Everything is a synthetic in-memory
// transport; no provider, network or credential is involved.

const grokShellImageHTTPReply = `{"id":"resp_shell_image","object":"response","model":"grok-4.5","output":[],"usage":{"input_tokens":4,"output_tokens":1}}`

func grokShellImageBridgeReply() *http.Response {
	return grokWSWireReply(`data: {"type":"response.completed","response":{"id":"resp_shell_image","status":"completed","usage":{"input_tokens":4,"output_tokens":1}}}` + "\n\n")
}

// grokShellImageHTTPWire runs one request through the production Grok Responses
// HTTP path and returns the captured upstream recorder.
func grokShellImageHTTPWire(t *testing.T, body string) (*httpUpstreamRecorder, *Account) {
	t.Helper()
	upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, grokShellImageHTTPReply)}
	_, c, svc, account := setupGrokCompactWire(t, upstream)
	c.Request.URL.Path = "/v1/responses"
	_, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(body), "grok", false, time.Now())
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 1, "exactly one upstream attempt")
	return upstream, account
}

// grokShellImageBridgeWire runs one turn through the production Responses
// WS->HTTP bridge and returns the captured upstream recorder.
func grokShellImageBridgeWire(t *testing.T, payload string) *httpUpstreamRecorder {
	t.Helper()
	upstream := &httpUpstreamRecorder{resp: grokShellImageBridgeReply()}
	_, c, svc, account := setupGrokCompactWire(t, upstream)
	_, err := svc.proxyOpenAIWSHTTPBridgeTurn(
		c.Request.Context(), c, account, "fixture-token", []byte(payload), len(payload),
		"grok-4.5", "", "", "", "", 1, func([]byte) error { return nil },
	)
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 1, "exactly one bridged upstream request")
	return upstream
}

// Shell-style reply: parallel calls, each reply carries text plus one image.
// Wire order must be: both function_call, both function_call_output as strings,
// one lifted user message grouping both call IDs in arrival order, then the
// client's following user turn last.
func TestForwardGrokResponsesShellToolOutputImageWire(t *testing.T) {
	const body = `{"model":"grok","input":[
		{"type":"function_call","call_id":"call_a","name":"read_file","arguments":"{}"},
		{"type":"function_call","call_id":"call_b","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_a","content":"Read image file: /tmp/a.png","images":[{"type":"image","url":"data:image/png;base64,QUE="}]},
		{"type":"function_call_output","call_id":"call_b","content":"Read image file: /tmp/b.png","images":[{"type":"image","url":"data:image/png;base64,Qg=="}]},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}
	]}`
	upstream, _ := grokShellImageHTTPWire(t, body)
	wire := upstream.lastBody
	input := gjson.GetBytes(wire, "input")

	require.Equal(t, int64(6), input.Get("#").Int(), "two tool replies plus one lifted media turn")

	// Call IDs and their pairing survive untouched.
	require.Equal(t, "call_a", input.Get("0.call_id").String())
	require.Equal(t, "call_b", input.Get("1.call_id").String())
	require.Equal(t, "call_a", input.Get("2.call_id").String())
	require.Equal(t, "call_b", input.Get("3.call_id").String())
	require.Equal(t, "function_call_output", input.Get("2.type").String())
	require.Equal(t, "function_call_output", input.Get("3.type").String())

	// Text preservation: the reply text stays in the tool output, as a JSON
	// string (xAI rejects structured output), and no private media field leaks.
	for index, want := range []string{"Read image file: /tmp/a.png", "Read image file: /tmp/b.png"} {
		field := input.Get(string(rune('2'+index)) + ".output")
		require.Equal(t, gjson.String, field.Type, "function_call_output.output must be a string")
		require.Equal(t, want, field.String())
	}
	require.False(t, input.Get("2.images").Exists())
	require.False(t, input.Get("3.images").Exists())
	require.False(t, input.Get("2.content").Exists())
	require.NotContains(t, string(wire), `"images"`, "no media field survives on the wire")

	// Legal image ordering: media lands after all tool replies, grouped by call
	// ID, in one user message, each label immediately before its image.
	lifted := input.Get("4")
	require.Equal(t, "message", lifted.Get("type").String())
	require.Equal(t, "user", lifted.Get("role").String())
	require.Equal(t, int64(4), lifted.Get("content.#").Int())
	expected := [][2]string{
		{"input_text", "[Tool output media for call call_a]"},
		{"input_image", "data:image/png;base64,QUE="},
		{"input_text", "[Tool output media for call call_b]"},
		{"input_image", "data:image/png;base64,Qg=="},
	}
	for index, want := range expected {
		part := lifted.Get("content." + string(rune('0'+index)))
		require.Equal(t, want[0], part.Get("type").String(), "content.%d type", index)
		if want[0] == "input_text" {
			require.Equal(t, want[1], part.Get("text").String(), "content.%d label", index)
		} else {
			require.Equal(t, want[1], part.Get("image_url").String(), "content.%d image", index)
		}
	}

	// The client's own turn stays last and is not absorbed by the lifted turn.
	require.Equal(t, "user", input.Get("5.role").String())
	require.Equal(t, "continue", input.Get("5.content.0.text").String())
}

// Structured Shell output parts (text + input_image) are split in place: the
// text stays in the tool reply, the media moves to the follow-up user turn.
func TestForwardGrokResponsesShellStructuredToolOutputWire(t *testing.T) {
	const body = `{"model":"grok","input":[
		{"type":"function_call","call_id":"call_b","name":"screenshot","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_b","output":[
			{"type":"input_text","text":"page render"},
			{"type":"input_image","image_url":"data:image/png;base64,Qg=="}
		]}
	]}`
	upstream, _ := grokShellImageHTTPWire(t, body)
	input := gjson.GetBytes(upstream.lastBody, "input")

	require.Equal(t, int64(3), input.Get("#").Int())
	require.Equal(t, "function_call_output", input.Get("1.type").String())
	require.Equal(t, "call_b", input.Get("1.call_id").String())
	require.Equal(t, gjson.String, input.Get("1.output").Type)
	require.Equal(t, "page render", input.Get("1.output").String(), "text part is preserved")
	require.False(t, input.Get("1.content").Exists())

	require.Equal(t, "user", input.Get("2.role").String())
	require.Equal(t, "[Tool output media for call call_b]", input.Get("2.content.0.text").String())
	require.Equal(t, "data:image/png;base64,Qg==", input.Get("2.content.1.image_url").String())
}

// Invalid and empty media never reach xAI: empty base64 placeholders, empty
// objects and blank URLs are dropped. Text is preserved and a valid sibling is
// still lifted. When every attachment is invalid the body is left untouched.
func TestForwardGrokResponsesShellToolOutputImageInvalidWire(t *testing.T) {
	const mixed = `{"model":"grok","input":[
		{"type":"function_call","call_id":"call_e","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_e","output":"kept text","images":[{"url":"data:image/png;base64,"},{},{"url":""},{"url":"data:image/png;base64,QQ=="}]}
	]}`
	upstream, _ := grokShellImageHTTPWire(t, mixed)
	input := gjson.GetBytes(upstream.lastBody, "input")
	require.Equal(t, int64(3), input.Get("#").Int())
	require.Equal(t, "kept text", input.Get("1.output").String())
	require.False(t, input.Get("1.images").Exists())
	require.Equal(t, int64(2), input.Get("2.content.#").Int(), "only the valid image is lifted")
	require.Equal(t, "[Tool output media for call call_e]", input.Get("2.content.0.text").String())
	require.Equal(t, "data:image/png;base64,QQ==", input.Get("2.content.1.image_url").String())
	require.NotContains(t, string(upstream.lastBody), "base64,\"",
		"no empty base64 data URI may be forwarded")

	const allInvalid = `{"model":"grok","input":[
		{"type":"function_call","call_id":"call_f","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_f","output":"text only","images":[{"url":"data:image/png;base64,"},{},{"url":""}]}
	]}`
	upstream, _ = grokShellImageHTTPWire(t, allInvalid)
	input = gjson.GetBytes(upstream.lastBody, "input")
	require.JSONEq(t, gjson.Get(allInvalid, "input").Raw, input.Raw,
		"an all-invalid media reply must not rewrite the input")
	require.NotContains(t, string(upstream.lastBody), "Tool output media")
}

// Negative case: an ordinary Responses request (no tool output media) is passed
// through with its turns intact and no synthetic turn injected.
func TestForwardGrokResponsesPlainRequestNoLiftWire(t *testing.T) {
	const body = `{"model":"grok","input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},
		{"type":"function_call","call_id":"call_plain","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_plain","output":"plain text output"}
	]}`
	upstream, _ := grokShellImageHTTPWire(t, body)
	input := gjson.GetBytes(upstream.lastBody, "input")

	require.JSONEq(t, gjson.Get(body, "input").Raw, input.Raw, "plain request input is unchanged")
	require.NotContains(t, string(upstream.lastBody), "Tool output media")
	require.NotContains(t, string(upstream.lastBody), "input_image")
}

// The Responses WS->HTTP bridge applies the same Grok normalizer on outbound:
// Shell media must not be stringified into the tool output there either.
func TestGrokWSHTTPBridgeShellToolOutputImageWire(t *testing.T) {
	const payload = `{"type":"response.create","model":"grok-4.5","input":[
		{"type":"function_call","call_id":"call_ws","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_ws","output":"ws image text","images":[{"url":"data:image/png;base64,QQ=="}]}
	]}`
	upstream := grokShellImageBridgeWire(t, payload)
	input := gjson.GetBytes(upstream.lastBody, "input")

	require.Equal(t, int64(3), input.Get("#").Int())
	require.Equal(t, "call_ws", input.Get("1.call_id").String())
	require.Equal(t, gjson.String, input.Get("1.output").Type)
	require.Equal(t, "ws image text", input.Get("1.output").String())
	require.False(t, input.Get("1.images").Exists())
	require.Equal(t, "user", input.Get("2.role").String())
	require.Equal(t, "[Tool output media for call call_ws]", input.Get("2.content.0.text").String())
	require.Equal(t, "data:image/png;base64,QQ==", input.Get("2.content.1.image_url").String())
}

// Bridge negative case: a plain Responses.create turn keeps its shape.
func TestGrokWSHTTPBridgePlainRequestNoLiftWire(t *testing.T) {
	const payload = `{"type":"response.create","model":"grok-4.5","input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"plain"}]}
	]}`
	upstream := grokShellImageBridgeWire(t, payload)
	wire := string(upstream.lastBody)
	require.False(t, strings.Contains(wire, "Tool output media"))
	require.False(t, strings.Contains(wire, "input_image"))
	require.JSONEq(t, gjson.Get(payload, "input").Raw, gjson.GetBytes(upstream.lastBody, "input").Raw)
}
