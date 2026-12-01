//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPatchGrokResponsesBody_NormalizesAgentMessageHistory(t *testing.T) {
	body := []byte(`{"model":"grok-4.5","input":[
		{"type":"message","role":"user","content":"start"},
		{"type":"agent_message","author":"/root","recipient":"/root/child","id":"amsg_1","content":[{"type":"input_text","text":"Payload:\n"},{"type":"encrypted_content","encrypted_content":"opaque-fixture=="},{"type":"text","text":" then report "}]},
		{"type":"reasoning","encrypted_content":"keep-reasoning"},
		{"type":"function_call","call_id":"call_fixture","name":"lookup","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_fixture","output":"found"},
		{"type":"agent_message","content":[{"type":"input_image","image_url":"https://fixture.invalid/ignored.png"}]},
		{"type":"agent_message","content":{"text":"ignored"}},
		{"type":"agent_message","content":null},
		{"type":"agent_message","content":"  result\n"},
		{"type":"message","role":"user","content":"continue"}
	]}`)
	patched, err := patchGrokNativeResponsesBody(body, "grok-4.5")
	require.NoError(t, err)
	require.JSONEq(t, `[
		{"type":"message","role":"user","content":"start"},
		{"type":"message","role":"user","content":"Payload:\nopaque-fixture== then report "},
		{"type":"reasoning","encrypted_content":"keep-reasoning"},
		{"type":"function_call","call_id":"call_fixture","name":"lookup","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_fixture","output":"found"},
		{"type":"message","role":"user","content":"  result\n"},
		{"type":"message","role":"user","content":"continue"}
	]`, gjson.GetBytes(patched, "input").Raw)
}

func TestPatchGrokResponsesBody_PairsReplayCallsWithoutConflictingAliases(t *testing.T) {
	body := []byte(`{"input":[
		{"type":"function_call_output","output":"anonymous before call"},
		{"type":"function_call","name":"first","arguments":"{}"},
		{"type":"function_call","id":"fc_alias","call_id":"call_explicit","name":"second","arguments":"{}"},
		{"type":"function_call_output","id":"fc_alias","output":"linked by item alias"},
		{"type":"function_call","id":"fc_conflict","name":"third","arguments":"{}"},
		{"type":"function_call","id":"fc_conflict","name":"fourth","arguments":"{}"},
		{"type":"function_call_output","id":"fc_conflict","output":"ambiguous"},
		{"type":"function_call","call_id":"grok_replay_call_1","name":"fifth","arguments":"{}"},
		{"type":"function_call_output","call_id":"grok_replay_call_1","output":"explicit"},
		{"type":"reasoning","encrypted_content":"opaque","metadata":{"n":9007199254740993}}
	]}`)
	patched, _, err := patchGrokResponsesBodyWithClientTools(body, "grok-4.5")
	require.NoError(t, err)
	items := gjson.GetBytes(patched, "input").Array()
	require.Len(t, items, 10)
	ids := make(map[string]bool)
	for _, index := range []int{1, 2, 4, 5, 6, 7} {
		id := items[index].Get("call_id").String()
		require.NotEmpty(t, id)
		require.False(t, ids[id], "duplicate call identifier: %s", id)
		ids[id] = true
	}
	require.Equal(t, items[1].Get("call_id").String(), items[0].Get("call_id").String())
	require.Equal(t, "call_explicit", items[3].Get("call_id").String())
	require.Equal(t, "grok_replay_call_1", items[8].Get("call_id").String())
	require.Equal(t, "9007199254740993", items[9].Get("metadata.n").Raw)
	require.Equal(t, "opaque", items[9].Get("encrypted_content").String())

	replayed, _, err := patchGrokResponsesBodyWithClientTools(patched, "grok-4.5")
	require.NoError(t, err)
	require.JSONEq(t, string(patched), string(replayed))
}

func TestPatchGrokResponsesBody_ResolvesReplayAliasesBeforeLoweringTools(t *testing.T) {
	body := []byte(`{"tools":[{"type":"custom","name":"apply_patch"},{"type":"tool_search"}],"input":[
		{"type":"function_call_output","output":"anonymous"},
		{"type":"custom_tool_call","id":"ctc_legacy","name":"apply_patch","input":"patch"},
		{"type":"custom_tool_call_output","tool_call_id":"ctc_legacy","output":["ok"]},
		{"type":"tool_search_call","id":"tsc_legacy","arguments":{"query":"repo"}},
		{"type":"tool_search_output","call_id":"tsc_legacy","results":{"groups":["repo"]}},
		{"type":"function_call","call_id":"tsc_legacy","name":"lookup","arguments":"{}"},
		{"type":"function_call_output","call_id":"tsc_legacy","output":"canonical"},
		{"type":"function_call","name":"pending","arguments":"{}"}
	]}`)
	patched, _, err := patchGrokResponsesBodyWithClientTools(body, "grok-4.5")
	require.NoError(t, err)
	items := gjson.GetBytes(patched, "input").Array()
	require.Len(t, items, 8)
	callID := func(i int) string { return items[i].Get("call_id").String() }
	for _, pair := range [][2]int{{1, 2}, {3, 4}, {5, 6}, {7, 0}} {
		require.NotEmpty(t, callID(pair[0]))
		require.Equal(t, callID(pair[0]), callID(pair[1]))
	}
	require.NotEqual(t, callID(3), callID(5), "an item alias must not override a canonical function ID")
	require.Equal(t, "tsc_legacy", callID(6))
	require.Equal(t, "function_call", items[1].Get("type").String())
	require.Equal(t, "function_call", items[3].Get("type").String())
	require.False(t, items[2].Get("tool_call_id").Exists())
	require.JSONEq(t, `["ok"]`, items[2].Get("output").String())
	require.JSONEq(t, `{"groups":["repo"]}`, items[4].Get("output").String())
}

func TestPatchGrokResponsesBody_NormalizesStructuredFunctionReplay(t *testing.T) {
	const input = `"input":[
		{"type":"function_call_output","output":{"before":true,"n":9007199254740993,"empty":null}},
		{"type":"function_call","function":{"name":"lookup","arguments":{"n":9007199254740993,"empty":null}}},
		{"type":"function_call","id":"fc_legacy","call_id":"call_kept","name":"top","arguments":"{}","function":{"name":"nested","arguments":{"unused":true}}},
		{"type":"message","role":"tool","tool_call_id":"fc_legacy","content":[{"n":9007199254740993}]},
		{"type":"function_call_output","name":"send_message_to_thread","output":"standalone"},
		{"type":"custom_tool_call","call_id":"call_custom","name":"apply_patch","input":"patch"},
		{"type":"custom_tool_call_output","call_id":"call_custom","output":"ok"}
	]`
	for _, useWS := range []bool{false, true} {
		name := "native HTTP"
		if useWS {
			name = "WS HTTP bridge"
		}
		t.Run(name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{}
			c, _ := t16GrokContext("/v1/responses")
			svc := &OpenAIGatewayService{httpUpstream: upstream}
			account := t16GrokAPIKeyAccount(4535)
			var err error
			if useWS {
				upstream.resp = grokWSWireReply(t16GrokResponsesSSE("", "grok-4.5"))
				payload := []byte(`{"type":"response.create","model":"grok-4.5",` + input + `}`)
				_, err = svc.proxyOpenAIWSHTTPBridgeTurn(c.Request.Context(), c, account, "fixture-token", payload, len(payload), "grok-4.5", "", "", "", "", 1, func([]byte) error { return nil })
			} else {
				upstream.resp = t16GrokHTTPResponse("application/json", t16GrokResponsesJSON("grok-4.5"))
				body := []byte(`{"model":"grok-4.5",` + input + `}`)
				_, err = svc.forwardGrokResponses(c.Request.Context(), c, account, body, "grok-4.5", false, time.Now())
			}
			require.NoError(t, err)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, "/v1/responses", upstream.lastReq.URL.Path)
			items := gjson.GetBytes(upstream.lastBody, "input").Array()
			require.Len(t, items, 7)
			require.Equal(t, "lookup", items[1].Get("name").String())
			require.False(t, items[1].Get("function").Exists())
			require.JSONEq(t, `{"before":true,"n":9007199254740993,"empty":null}`, items[0].Get("output").String())
			require.JSONEq(t, `{"n":9007199254740993,"empty":null}`, items[1].Get("arguments").String())
			require.Equal(t, "9007199254740993", gjson.Get(items[1].Get("arguments").String(), "n").Raw)
			require.Equal(t, "top", items[2].Get("name").String())
			require.Equal(t, "{}", items[2].Get("arguments").String())
			require.Equal(t, "function_call_output", items[3].Get("type").String())
			require.JSONEq(t, `[{"n":9007199254740993}]`, items[3].Get("output").String())
			require.Equal(t, "9007199254740993", gjson.Get(items[3].Get("output").String(), "0.n").Raw)
			require.False(t, items[3].Get("role").Exists())
			require.False(t, items[3].Get("content").Exists())
			require.Equal(t, "send_message_to_thread", items[4].Get("name").String())
			require.False(t, items[4].Get("call_id").Exists())
			require.Equal(t, "custom_tool_call", items[5].Get("type").String())
			require.Equal(t, "custom_tool_call_output", items[6].Get("type").String())
			require.NotEmpty(t, items[1].Get("call_id").String())
			require.Equal(t, items[1].Get("call_id").String(), items[0].Get("call_id").String())
			require.Equal(t, "call_kept", items[3].Get("call_id").String())
		})
	}
}

func TestPatchGrokResponsesBody_NormalizesMessageReplay(t *testing.T) {
	const history = `[
		{"role":"system","content":"rules"},
		{"type":"message","role":"assistant","id":"msg_partial","content":[{"type":"output_text","text":"done"}]},
		{"type":"reasoning","id":"rs_1","status":"completed","content":null,"summary":[{"type":"summary_text","text":"keep"}],"encrypted_content":"opaque"},
		{"type":"message","role":"assistant","id":"msg_complete","status":"completed","content":[{"type":"output_text","text":"kept"}]},
		{"type":"message","role":"user","call_id":"remove_message","content":"continue"},
		{"type":"image_generation_call","call_id":"remove_image","id":"ig_1","status":"completed"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"mixed"},{"type":"refusal","refusal":"sample"}]},
		{"type":"function_call","call_id":"call_kept","name":"lookup","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_kept","output":"found"},
		"  raw fragment\n", {"type":"input_text","text":" typed fragment "},
		{"type":"output_text","role":"assistant","text":" another reply "},
		{"type":"message","content":"default user"},
		" ", {"type":"text","text":" "}, 3, null
	]`
	const wantHistory = `[
		{"type":"message","role":"system","content":"rules"},
		{"type":"message","role":"assistant","content":"done"},
		{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"keep"}],"encrypted_content":"opaque"},
		{"type":"message","role":"assistant","id":"msg_complete","status":"completed","content":[{"type":"output_text","text":"kept"}]},
		{"type":"message","role":"user","content":"continue"},
		{"type":"image_generation_call","id":"ig_1","status":"completed"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"mixed"},{"type":"refusal","refusal":"sample"}]},
		{"type":"function_call","call_id":"call_kept","name":"lookup","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_kept","output":"found"},
		{"type":"message","role":"user","content":"  raw fragment\n"},
		{"type":"message","role":"user","content":"typed fragment"},
		{"type":"message","role":"assistant","content":"another reply"},
		{"type":"message","role":"user","content":"default user"}
	]`
	const contentHistory = `[
		{"role":"system","content":"   "},
		{"type":"message","role":"user"},
		{"type":"message","role":"user","content":null},
		{"type":"message","role":"user","content":[]},
		{"type":"message","role":"user","content":[" ",{"type":"text","text":false}]},
		{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,"}]},
		{"type":"message","role":"user","content":[
			{"type":" INPUT_TEXT ","text":" "},
			{"type":"input_text","text":"  keep spacing  ","metadata":{"n":9007199254740993}},
			{"type":"input_image","image_url":" ","file_url":"https://fixture.example.invalid/ignored.png"},
			{"type":"input_image","image_url":{"url":"  "}},
			{"type":"input_image","file_id":"file_fixture"},
			{"type":"input_image","file_data":"fixture-image"},
			{"type":"image_url","file_url":{"url":"https://fixture.example.invalid/image.png"}},
			{"type":"input_file","file_id":"file_other"}
		]},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":" "},{"type":"output_text","text":"answer"}]},
		{"type":"message","role":"assistant","id":"msg_complete","status":"completed","content":[{"type":"output_text","text":" "},{"type":"refusal","refusal":"keep"}]}
	]`
	const wantContentHistory = `[
		{"type":"message","role":"user","content":[
			{"type":"input_text","text":"  keep spacing  ","metadata":{"n":9007199254740993}},
			{"type":"input_image","file_id":"file_fixture"},
			{"type":"input_image","file_data":"fixture-image"},
			{"type":"image_url","file_url":{"url":"https://fixture.example.invalid/image.png"}},
			{"type":"input_file","file_id":"file_other"}
		]},
		{"type":"message","role":"assistant","content":"answer"},
		{"type":"message","role":"assistant","id":"msg_complete","status":"completed","content":[{"type":"refusal","refusal":"keep"}]}
	]`
	cases := []struct{ name, input, want string }{
		{"mixed history", history, wantHistory},
		{"message content filtering", contentHistory, wantContentHistory},
		{"single object", `{"role":"user","content":"one","metadata":{"n":9007199254740993}}`, `[{"type":"message","role":"user","content":"one","metadata":{"n":9007199254740993}}]`},
		{"plain prompt", `"  plain prompt  "`, `"  plain prompt  "`},
		{"non-array carrier", `{"type":"additional_tools","tools":[{"type":"web_search"}]}`, `{"type":"additional_tools","tools":[{"type":"web_search"}]}`},
	}
	for _, tc := range cases {
		for _, transport := range []string{"HTTP", "WS"} {
			t.Run(tc.name+"/"+transport, func(t *testing.T) {
				upstream := &httpUpstreamRecorder{}
				c, _ := t16GrokContext("/v1/responses")
				c.Set("api_key", &APIKey{ID: 4216})
				svc := &OpenAIGatewayService{httpUpstream: upstream}
				account := t16GrokAPIKeyAccount(4535)
				body := []byte(`{"model":"grok-4.5","input":` + tc.input + `}`)
				var err error
				if transport == "WS" {
					upstream.resp = grokWSWireReply(t16GrokResponsesSSE("", "grok-4.5"))
					payload := []byte(`{"type":"response.create","model":"grok-4.5","input":` + tc.input + `}`)
					identity, resolveErr := resolveGrokWSCacheIdentity(c, account, payload, "grok-4.5")
					require.NoError(t, resolveErr)
					if tc.name == "non-array carrier" {
						require.Empty(t, identity)
					} else {
						require.NotEmpty(t, identity)
					}
					_, err = svc.proxyOpenAIWSHTTPBridgeTurn(c.Request.Context(), c, account, "fixture-token", payload, len(payload), "grok-4.5", "", "", "", identity, 1, func([]byte) error { return nil })
					require.NoError(t, err)
					require.Equal(t, identity, gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String())
				} else {
					upstream.resp = t16GrokHTTPResponse("application/json", t16GrokResponsesJSON("grok-4.5"))
					_, err = svc.forwardGrokResponses(c.Request.Context(), c, account, body, "grok-4.5", false, time.Now())
					require.NoError(t, err)
				}
				require.Len(t, upstream.requests, 1)
				wire := gjson.GetBytes(upstream.lastBody, "input")
				require.JSONEq(t, tc.want, wire.Raw)
				if tc.name == "non-array carrier" {
					require.False(t, gjson.GetBytes(upstream.lastBody, "tools").Exists())
				}
				switch tc.name {
				case "single object":
					require.Equal(t, "9007199254740993", wire.Get("0.metadata.n").Raw)
				case "message content filtering":
					require.Equal(t, "9007199254740993", wire.Get("0.content.0.metadata.n").Raw)
				}
			})
		}
	}
}

// AC95 T22: xAI ModelInput requires function_call_output.output to be a
// string. Images Shell attaches to a tool reply are lifted into a following
// user message so the media survives and the tool reply stays a plain string.
func TestPatchGrokResponsesBody_LiftsShellToolOutputImages(t *testing.T) {
	body := []byte(`{"model":"grok-4.5","input":[
		{"type":"function_call","call_id":"call_a","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_a","content":"Read image file: /tmp/a.png","images":[{"type":"image","url":"data:image/png;base64,QUE="}]}
	]}`)
	patched, _, err := patchGrokResponsesBodyWithClientTools(body, "grok-4.5")
	require.NoError(t, err)
	require.Equal(t, "message", gjson.GetBytes(patched, "input.2.type").String(),
		"shell output image must be lifted into a following user message")
	require.Equal(t, "user", gjson.GetBytes(patched, "input.2.role").String())
	require.Equal(t, "[Tool output media for call call_a]", gjson.GetBytes(patched, "input.2.content.0.text").String())
	require.Equal(t, "input_image", gjson.GetBytes(patched, "input.2.content.1.type").String())
	require.Equal(t, "data:image/png;base64,QUE=", gjson.GetBytes(patched, "input.2.content.1.image_url").String())

	// The tool reply must remain a plain string output with no private media field.
	require.Equal(t, "function_call_output", gjson.GetBytes(patched, "input.1.type").String())
	require.Equal(t, "Read image file: /tmp/a.png", gjson.GetBytes(patched, "input.1.output").String())
	require.False(t, gjson.GetBytes(patched, "input.1.images").Exists())
}

// Structured Shell output parts (text + input_image) are split: the text stays
// in the tool reply, the media moves to the follow-up user message.
func TestLiftGrokResponsesToolOutputImages_StructuredParts(t *testing.T) {
	body := []byte(`{"input":[
		{"type":"function_call","call_id":"call_b","name":"screenshot","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_b","output":[
			{"type":"input_text","text":"page render"},
			{"type":"input_image","image_url":"data:image/png;base64,Qg=="}
		]}
	]}`)
	patched, err := liftGrokResponsesToolOutputImages(body)
	require.NoError(t, err)
	require.Equal(t, "page render", gjson.GetBytes(patched, "input.1.output").String())
	require.False(t, gjson.GetBytes(patched, "input.1.content").Exists())
	require.Equal(t, "user", gjson.GetBytes(patched, "input.2.role").String())
	require.Equal(t, "[Tool output media for call call_b]", gjson.GetBytes(patched, "input.2.content.0.text").String())
	require.Equal(t, "data:image/png;base64,Qg==", gjson.GetBytes(patched, "input.2.content.1.image_url").String())
}

// Multiple tool replies in a row keep their images grouped by call ID in one
// trailing user message, after all tool outputs.
func TestLiftGrokResponsesToolOutputImages_GroupsConsecutiveReplies(t *testing.T) {
	body := []byte(`{"input":[
		{"type":"function_call","call_id":"call_c","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_c","output":"first","images":[{"url":"data:image/png;base64,QQ=="}]},
		{"type":"function_call","call_id":"call_d","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_d","output":"second","images":[{"url":"data:image/png;base64,Qg=="}]},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"both seen"}]}
	]}`)
	patched, err := liftGrokResponsesToolOutputImages(body)
	require.NoError(t, err)

	// Each tool reply is followed by its own lifted user message, and the
	// original assistant turn stays last.
	require.Equal(t, "message", gjson.GetBytes(patched, "input.2.type").String())
	require.Equal(t, "user", gjson.GetBytes(patched, "input.2.role").String())
	require.Equal(t, "[Tool output media for call call_c]", gjson.GetBytes(patched, "input.2.content.0.text").String())
	require.Equal(t, "data:image/png;base64,QQ==", gjson.GetBytes(patched, "input.2.content.1.image_url").String())
	require.Equal(t, "function_call_output", gjson.GetBytes(patched, "input.4.type").String())
	require.Equal(t, "message", gjson.GetBytes(patched, "input.5.type").String())
	require.Equal(t, "user", gjson.GetBytes(patched, "input.5.role").String())
	require.Equal(t, "[Tool output media for call call_d]", gjson.GetBytes(patched, "input.5.content.0.text").String())
	require.Equal(t, "assistant", gjson.GetBytes(patched, "input.6.role").String(), "assistant message must stay last")
	require.Equal(t, "both seen", gjson.GetBytes(patched, "input.6.content.0.text").String())
}

func TestPatchGrokResponsesBody_OnlyMediaKeepsStringOutputAndParallelOrder(t *testing.T) {
	body := []byte(`{"input":[
		{"type":"function_call","call_id":"call_a","name":"read_file","arguments":"{}"},
		{"type":"function_call","call_id":"call_b","name":"read_file","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_a","output":[{"type":"input_image","image_url":"data:image/png;base64,QQ=="}]},
		{"type":"function_call_output","call_id":"call_b","results":{"images":[{}, {"url":"data:image/png;base64,"}, "data:image/png;base64,Qg=="],"text":"second"}},
		{"type":"message","role":"user","content":"continue"}
	]}`)
	patched, _, err := patchGrokResponsesBodyWithClientTools(body, "grok-4.5")
	require.NoError(t, err)
	require.Equal(t, "function_call_output", gjson.GetBytes(patched, "input.2.type").String())
	require.Equal(t, "(empty)", gjson.GetBytes(patched, "input.2.output").String())
	require.Equal(t, "function_call_output", gjson.GetBytes(patched, "input.3.type").String())
	require.JSONEq(t, `{"text":"second"}`, gjson.GetBytes(patched, "input.3.output").String())
	require.False(t, gjson.GetBytes(patched, "input.3.results").Exists())
	require.Equal(t, "user", gjson.GetBytes(patched, "input.4.role").String())
	require.Equal(t, "[Tool output media for call call_a]", gjson.GetBytes(patched, "input.4.content.0.text").String())
	require.Equal(t, "data:image/png;base64,QQ==", gjson.GetBytes(patched, "input.4.content.1.image_url").String())
	require.Equal(t, "[Tool output media for call call_b]", gjson.GetBytes(patched, "input.4.content.2.text").String())
	require.Equal(t, "data:image/png;base64,Qg==", gjson.GetBytes(patched, "input.4.content.3.image_url").String())
	require.Len(t, gjson.GetBytes(patched, "input.4.content").Array(), 4)
	require.Equal(t, "continue", gjson.GetBytes(patched, "input.5.content").String())
}

func TestPatchGrokResponsesBody_LiftsRoleToolImageWithoutImagesField(t *testing.T) {
	body := []byte(`{"input":[
		{"type":"function_call","call_id":"call_a","name":"read_file","arguments":"{}"},
		{"role":"tool","tool_call_id":"call_a","content":[{"type":"text","text":"read"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ=="}}]}
	]}`)
	patched, _, err := patchGrokResponsesBodyWithClientTools(body, "grok-4.5")
	require.NoError(t, err)
	require.Equal(t, "function_call_output", gjson.GetBytes(patched, "input.1.type").String())
	require.Equal(t, "call_a", gjson.GetBytes(patched, "input.1.call_id").String())
	require.Equal(t, "read", gjson.GetBytes(patched, "input.1.output").String())
	require.Equal(t, "[Tool output media for call call_a]", gjson.GetBytes(patched, "input.2.content.0.text").String())
	require.Equal(t, "data:image/png;base64,QQ==", gjson.GetBytes(patched, "input.2.content.1.image_url").String())
}

// Bodies without tool output media must be returned untouched, including the
// empty base64 placeholders Grok emits for redacted attachments.
func TestLiftGrokResponsesToolOutputImages_NoOpWithoutMedia(t *testing.T) {
	plain := []byte(`{"input":[{"type":"message","role":"user","content":"hello"}]}`)
	patched, err := liftGrokResponsesToolOutputImages(plain)
	require.NoError(t, err)
	require.Equal(t, string(plain), string(patched))

	placeholder := []byte(`{"input":[{"type":"function_call_output","call_id":"call_e","output":"text","images":[{"url":"data:image/png;base64,"}]}]}`)
	patched, err = liftGrokResponsesToolOutputImages(placeholder)
	require.NoError(t, err)
	require.Equal(t, string(placeholder), string(patched),
		"empty base64 placeholder must not produce a lifted message")
}
