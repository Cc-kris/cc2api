package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAdaptResponsesClientTools_LowersDeclarationsHistoryChoiceAndNamespaces(t *testing.T) {
	req := map[string]any{
		"tools": []any{
			map[string]any{"type": "custom", "name": "exec", "format": map[string]any{"type": "grammar"}},
			map[string]any{"type": "tool_search"},
			map[string]any{"type": "namespace", "name": "team", "tools": []any{map[string]any{"type": "function", "name": "send"}}},
		},
		"tool_choice": map[string]any{"type": "custom", "name": "exec"},
		"input": []any{
			map[string]any{"type": "custom_tool_call", "id": "ctc_client", "call_id": "c1", "name": "exec", "input": "dir"},
			map[string]any{"type": "custom_tool_call_output", "id": "ctco_client", "call_id": "c1", "output": "ok"},
			map[string]any{"type": "tool_search_call", "id": "tsc_client", "call_id": "s1", "arguments": map[string]any{"query": "git"}},
			map[string]any{"type": "tool_search_output", "id": "tso_client", "call_id": "s1", "output": map[string]any{"groups": []string{"git"}}},
			map[string]any{"type": "function_call", "call_id": "n1", "namespace": "team", "name": "send", "arguments": "{}"},
		},
	}

	mapping, changed, err := AdaptResponsesClientTools(req)
	require.NoError(t, err)
	require.True(t, changed)
	require.True(t, mapping.CustomTools["exec"])
	require.True(t, mapping.ToolSearch)
	require.Equal(t, ResponsesNamespaceName{Namespace: "team", Name: "send"}, mapping.NamespaceTools["team__send"])

	tools := requireResponsesClientToolValue[[]any](t, req["tools"])
	require.Len(t, tools, 3)
	exec := requireResponsesClientToolValue[map[string]any](t, tools[0])
	require.Equal(t, "function", exec["type"])
	parameters := requireResponsesClientToolValue[json.RawMessage](t, exec["parameters"])
	require.JSONEq(t, customToolInputSchema, string(parameters))
	search := requireResponsesClientToolValue[map[string]any](t, tools[1])
	require.Equal(t, toolSearchProxyName, search["name"])
	namespaceTool := requireResponsesClientToolValue[map[string]any](t, tools[2])
	require.Equal(t, "team__send", namespaceTool["name"])

	choice := requireResponsesClientToolValue[map[string]any](t, req["tool_choice"])
	require.Equal(t, "function", choice["type"])
	input := requireResponsesClientToolValue[[]any](t, req["input"])
	customCall := requireResponsesClientToolValue[map[string]any](t, input[0])
	require.Equal(t, "function_call", customCall["type"])
	require.Equal(t, "fc_client", customCall["id"])
	require.JSONEq(t, `{"input":"dir"}`, requireResponsesClientToolValue[string](t, customCall["arguments"]))
	customOutput := requireResponsesClientToolValue[map[string]any](t, input[1])
	require.Equal(t, "function_call_output", customOutput["type"])
	require.NotContains(t, customOutput, "id")
	searchCall := requireResponsesClientToolValue[map[string]any](t, input[2])
	require.Equal(t, "function_call", searchCall["type"])
	require.Equal(t, "fc_client", searchCall["id"])
	require.Equal(t, toolSearchProxyName, searchCall["name"])
	require.JSONEq(t, `{"query":"git"}`, requireResponsesClientToolValue[string](t, searchCall["arguments"]))
	searchOutput := requireResponsesClientToolValue[map[string]any](t, input[3])
	require.Equal(t, "function_call_output", searchOutput["type"])
	require.NotContains(t, searchOutput, "id")
	require.JSONEq(t, `{"groups":["git"]}`, requireResponsesClientToolValue[string](t, searchOutput["output"]))
	namespaceCall := requireResponsesClientToolValue[map[string]any](t, input[4])
	require.Equal(t, "team__send", namespaceCall["name"])
}

func requireResponsesClientToolValue[T any](t *testing.T, value any) T {
	t.Helper()
	typed, ok := value.(T)
	require.True(t, ok, "unexpected value type %T", value)
	return typed
}

func TestAdaptResponsesClientToolsWithInheritedMapping(t *testing.T) {
	mapping := ResponsesClientToolMapping{CustomTools: map[string]bool{"exec": true}}
	req := map[string]any{
		"input": []any{
			map[string]any{"type": "custom_tool_call", "id": "ctc_old", "call_id": "call_1", "name": "exec", "input": "pwd"},
			map[string]any{"type": "custom_tool_call_output", "id": "ctco_old", "call_id": "call_1", "output": "ok"},
		},
	}
	gotMapping, changed, err := AdaptResponsesClientToolsWithInheritedMapping(req, mapping)
	require.NoError(t, err)
	require.True(t, changed)
	require.True(t, gotMapping.CustomTools["exec"])
	input := requireResponsesClientToolValue[[]any](t, req["input"])
	call := requireResponsesClientToolValue[map[string]any](t, input[0])
	require.Equal(t, "function_call", call["type"])
	require.Equal(t, "fc_old", call["id"])
	require.Equal(t, "call_1", call["call_id"])
	output := requireResponsesClientToolValue[map[string]any](t, input[1])
	require.Equal(t, "function_call_output", output["type"])
	require.NotContains(t, output, "id")
	require.Equal(t, "call_1", output["call_id"])

	// An explicit empty declaration replaces session-level tools and mapping.
	explicit := map[string]any{"tools": []any{}, "input": []any{
		map[string]any{"type": "custom_tool_call", "call_id": "call_2", "name": "exec", "input": "pwd"},
	}}
	gotMapping, changed, err = AdaptResponsesClientToolsWithInheritedMapping(explicit, mapping)
	require.NoError(t, err)
	require.False(t, changed)
	require.Empty(t, gotMapping.CustomTools)
	require.Equal(t, "custom_tool_call", requireResponsesClientToolValue[map[string]any](t, requireResponsesClientToolValue[[]any](t, explicit["input"])[0])["type"])
}

func TestAdaptResponsesClientToolsWithInheritedMapping_LowersFollowupHistoryWithoutTools(t *testing.T) {
	req := map[string]any{
		"input": []any{
			map[string]any{
				"type": "custom_tool_call", "name": "exec",
				"call_id": "call_1", "input": "pwd",
			},
			map[string]any{
				"type": "custom_tool_call_output", "call_id": "call_1",
				"id":     "ctco_client_output_1",
				"output": []any{map[string]any{"type": "input_text", "text": "ok"}},
			},
		},
	}
	inherited := ResponsesClientToolMapping{CustomTools: map[string]bool{"exec": true}}

	mapping, changed, err := AdaptResponsesClientToolsWithInheritedMapping(req, inherited)

	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, inherited, mapping)
	items := requireResponsesClientToolValue[[]any](t, req["input"])
	call := requireResponsesClientToolValue[map[string]any](t, items[0])
	require.Equal(t, "function_call", call["type"])
	require.JSONEq(t, `{"input":"pwd"}`, requireResponsesClientToolValue[string](t, call["arguments"]))
	require.NotContains(t, call, "input")
	output := requireResponsesClientToolValue[map[string]any](t, items[1])
	require.Equal(t, "function_call_output", output["type"])
	require.NotContains(t, output, "id")
	require.Equal(t, []any{map[string]any{"type": "input_text", "text": "ok"}}, output["output"])
}

func TestAdaptResponsesClientToolsWithInheritedMapping_ExplicitToolsReplaceInheritedMapping(t *testing.T) {
	inherited := ResponsesClientToolMapping{CustomTools: map[string]bool{"exec": true}}

	t.Run("explicit empty tools clears inherited mapping", func(t *testing.T) {
		req := map[string]any{
			"tools": []any{},
			"input": []any{map[string]any{
				"type": "custom_tool_call", "name": "exec", "input": "pwd",
			}},
		}

		mapping, changed, err := AdaptResponsesClientToolsWithInheritedMapping(req, inherited)

		require.NoError(t, err)
		require.False(t, changed)
		require.Empty(t, mapping)
		require.Equal(t, "custom_tool_call", requireResponsesClientToolValue[map[string]any](t, requireResponsesClientToolValue[[]any](t, req["input"])[0])["type"])
	})

	t.Run("explicit malformed tools replaces inherited mapping", func(t *testing.T) {
		req := map[string]any{
			"tools": "malformed",
			"input": []any{map[string]any{
				"type": "custom_tool_call", "name": "exec", "input": "pwd",
			}},
		}

		mapping, changed, err := AdaptResponsesClientToolsWithInheritedMapping(req, inherited)

		require.NoError(t, err)
		require.False(t, changed)
		require.Empty(t, mapping)
		require.Equal(t, "custom_tool_call", requireResponsesClientToolValue[map[string]any](t, requireResponsesClientToolValue[[]any](t, req["input"])[0])["type"])
	})

	t.Run("explicit new tools replaces inherited mapping", func(t *testing.T) {
		req := map[string]any{
			"tools": []any{map[string]any{"type": "custom", "name": "other"}},
			"input": []any{
				map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "c1", "input": "pwd"},
				map[string]any{"type": "custom_tool_call", "name": "other", "call_id": "c2", "input": "ls"},
			},
		}

		mapping, changed, err := AdaptResponsesClientToolsWithInheritedMapping(req, inherited)

		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, ResponsesClientToolMapping{CustomTools: map[string]bool{"other": true}}, mapping)
		items := requireResponsesClientToolValue[[]any](t, req["input"])
		require.Equal(t, "custom_tool_call", requireResponsesClientToolValue[map[string]any](t, items[0])["type"])
		require.Equal(t, "function_call", requireResponsesClientToolValue[map[string]any](t, items[1])["type"])
	})
}

func TestAdaptResponsesClientTools_NormalizesCustomToolOutput(t *testing.T) {
	tests := []struct {
		name       string
		output     any
		wantOutput any
	}{
		{
			name: "supported content parts remain an array",
			output: []any{
				map[string]any{"type": "input_text", "text": "ok"},
				map[string]any{"type": "input_image", "image_url": "https://example.com/image.png"},
				map[string]any{"type": "input_file", "file_id": "file_123"},
			},
			wantOutput: []any{
				map[string]any{"type": "input_text", "text": "ok"},
				map[string]any{"type": "input_image", "image_url": "https://example.com/image.png"},
				map[string]any{"type": "input_file", "file_id": "file_123"},
			},
		},
		{name: "ordinary object is stringified", output: map[string]any{"ok": true}, wantOutput: `{"ok":true}`},
		{name: "arbitrary array is stringified", output: []any{"ok"}, wantOutput: `["ok"]`},
		{name: "empty array is stringified", output: []any{}, wantOutput: `[]`},
		{name: "mixed array is stringified", output: []any{map[string]any{"type": "input_text", "text": "ok"}, "bad"}, wantOutput: `[{"text":"ok","type":"input_text"},"bad"]`},
		{name: "unknown content type is stringified", output: []any{map[string]any{"type": "output_text", "text": "bad"}}, wantOutput: `[{"text":"bad","type":"output_text"}]`},
		{name: "whitespace-padded content type is stringified", output: []any{map[string]any{"type": " input_text ", "text": "bad"}}, wantOutput: `[{"text":"bad","type":" input_text "}]`},
		{name: "missing content type is stringified", output: []any{map[string]any{"text": "bad"}}, wantOutput: `[{"text":"bad"}]`},
		{name: "non-string content type is stringified", output: []any{map[string]any{"type": 1}}, wantOutput: `[{"type":1}]`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := map[string]any{
				"tools": []any{map[string]any{"type": "custom", "name": "exec"}},
				"input": []any{map[string]any{
					"type": "custom_tool_call_output", "call_id": "call_1", "output": tc.output,
				}},
			}

			_, changed, err := AdaptResponsesClientTools(req)
			require.NoError(t, err)
			require.True(t, changed)
			item := requireResponsesClientToolValue[map[string]any](t, requireResponsesClientToolValue[[]any](t, req["input"])[0])
			require.Equal(t, "function_call_output", item["type"])
			require.Equal(t, tc.wantOutput, item["output"])
		})
	}
}

func TestAdaptResponsesClientTools_RemovesDeferredFlagsWhenToolSearchIsLowered(t *testing.T) {
	req := map[string]any{
		"tools": []any{
			map[string]any{"type": "tool_search"},
			map[string]any{"type": "function", "name": "shell", "defer_loading": true},
			map[string]any{"type": "function", "name": "apply_patch"},
		},
	}

	_, changed, err := AdaptResponsesClientTools(req)
	require.NoError(t, err)
	require.True(t, changed)
	tools := requireResponsesClientToolValue[[]any](t, req["tools"])
	require.Equal(t, toolSearchProxyName, requireResponsesClientToolValue[map[string]any](t, tools[0])["name"])
	require.NotContains(t, requireResponsesClientToolValue[map[string]any](t, tools[1]), "defer_loading")
}

func TestStripResponsesDeferredToolFlags_PreservesFlagsWithBuiltInToolSearch(t *testing.T) {
	tools := []any{
		map[string]any{"type": "tool_search"},
		map[string]any{"type": "function", "name": "shell", "defer_loading": true},
	}

	require.False(t, stripResponsesDeferredToolFlags(tools))
	require.Equal(t, true, requireResponsesClientToolValue[map[string]any](t, tools[1])["defer_loading"])
}

func TestAdaptResponsesClientTools_RejectsAmbiguousNames(t *testing.T) {
	cases := []map[string]any{
		{"tools": []any{map[string]any{"type": "custom", "name": "same"}, map[string]any{"type": "function", "name": "same"}}},
		{"tools": []any{map[string]any{"type": "tool_search"}, map[string]any{"type": "function", "name": "tool_search"}}},
		{"tools": []any{map[string]any{"type": "function", "name": "team__send"}, map[string]any{"type": "namespace", "name": "team", "tools": []any{map[string]any{"type": "function", "name": "send"}}}}},
	}
	for _, req := range cases {
		_, _, err := AdaptResponsesClientTools(req)
		require.Error(t, err)
	}
}

func TestRestoreResponsesClientToolPayload_RestoresClientAndNamespaceCalls(t *testing.T) {
	mapping := ResponsesClientToolMapping{
		CustomTools: map[string]bool{"exec": true}, ToolSearch: true,
		NamespaceTools: map[string]ResponsesNamespaceName{"team__send": {Namespace: "team", Name: "send"}},
	}
	payload := []byte(`{"id":"resp","output":[{"type":"function_call","id":"i1","call_id":"c1","name":"exec","arguments":"{\"input\":\"dir\"}","namespace":"ignore"},{"type":"function_call","id":"i2","call_id":"s1","name":"tool_search","arguments":"{\"query\":\"git\"}"},{"type":"function_call","id":"i3","call_id":"n1","name":"team__send","arguments":"{}"}]}`)

	restored, changed, err := RestoreResponsesClientToolPayload(payload, mapping)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"id":"resp","output":[{"type":"custom_tool_call","id":"i1","call_id":"c1","name":"exec","input":"dir"},{"type":"tool_search_call","id":"i2","call_id":"s1","execution":"client","arguments":{"query":"git"}},{"type":"function_call","id":"i3","call_id":"n1","name":"send","namespace":"team","arguments":"{}"}]}`, string(restored))
}

func TestRestoreResponsesClientToolPayload_PreservesUnknownNumbers(t *testing.T) {
	for _, tc := range []struct {
		name, wireName, restoredType string
		mapping                      ResponsesClientToolMapping
	}{
		{"custom tool", "exec", "custom_tool_call", ResponsesClientToolMapping{CustomTools: map[string]bool{"exec": true}}},
		{"namespace", "team__send", "function_call", ResponsesClientToolMapping{NamespaceTools: map[string]ResponsesNamespaceName{"team__send": {Namespace: "team", Name: "send"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(`{"future":{"large_id":9007199254740993},"output":[{"type":"function_call","name":"` + tc.wireName + `","arguments":"{}","opaque_id":-9007199254740993}]}`)
			restored, changed, err := RestoreResponsesClientToolPayload(payload, tc.mapping)
			require.NoError(t, err)
			require.True(t, changed)
			response := gjson.ParseBytes(restored)
			require.Equal(t, tc.restoredType, response.Get("output.0.type").String())
			require.Equal(t, "9007199254740993", response.Get("future.large_id").Raw)
			require.Equal(t, "-9007199254740993", response.Get("output.0.opaque_id").Raw)

			invalid := append(payload, []byte(` {}`)...)
			restored, changed, err = RestoreResponsesClientToolPayload(invalid, tc.mapping)
			require.Error(t, err)
			require.False(t, changed)
			require.Equal(t, invalid, restored)
		})
	}
}

func TestResponsesClientToolStreamRestorer_CustomToolBuffersWrapperAndSequences(t *testing.T) {
	restorer := NewResponsesClientToolStreamRestorer(ResponsesClientToolMapping{CustomTools: map[string]bool{"exec": true}})
	added := restorer.Restore(ResponsesStreamEvent{Type: "response.output_item.added", SequenceNumber: 7, OutputIndex: 0, Item: &ResponsesOutput{Type: "function_call", ID: "i1", CallID: "c1", Name: "exec", Status: "in_progress"}})
	require.Len(t, added, 1)
	require.Equal(t, 7, added[0].SequenceNumber)
	require.Equal(t, "custom_tool_call", added[0].Item.Type)
	require.Empty(t, restorer.Restore(ResponsesStreamEvent{Type: "response.function_call_arguments.delta", SequenceNumber: 8, ItemID: "i1", Delta: `{"input":"di`}))
	done := restorer.Restore(ResponsesStreamEvent{Type: "response.function_call_arguments.done", SequenceNumber: 9, ItemID: "i1", CallID: "c1", Name: "exec", Arguments: `{"input":"dir"}`})
	require.Len(t, done, 2)
	require.Equal(t, 8, done[0].SequenceNumber)
	require.Equal(t, "response.custom_tool_call_input.delta", done[0].Type)
	require.Equal(t, "dir", done[0].Delta)
	require.Equal(t, 9, done[1].SequenceNumber)
	require.Equal(t, "response.custom_tool_call_input.done", done[1].Type)
	require.Equal(t, "dir", done[1].Input)
	closed := restorer.Restore(ResponsesStreamEvent{Type: "response.output_item.done", SequenceNumber: 10, OutputIndex: 0, Item: &ResponsesOutput{Type: "function_call", ID: "i1", CallID: "c1", Name: "exec", Arguments: `{"input":"dir"}`, Status: "completed"}})
	require.Equal(t, 10, closed[0].SequenceNumber)
	require.Equal(t, "custom_tool_call", closed[0].Item.Type)
	require.Equal(t, "dir", closed[0].Item.Input)
}

func TestResponsesClientToolStreamRestorer_ToolSearchAndFunction(t *testing.T) {
	restorer := NewResponsesClientToolStreamRestorer(ResponsesClientToolMapping{ToolSearch: true})
	search := restorer.Restore(ResponsesStreamEvent{Type: "response.output_item.added", SequenceNumber: 0, OutputIndex: 0, Item: &ResponsesOutput{Type: "function_call", ID: "s1", CallID: "c1", Name: "tool_search", Status: "in_progress"}})
	require.Equal(t, "tool_search_call", search[0].Item.Type)
	require.Empty(t, restorer.Restore(ResponsesStreamEvent{Type: "response.function_call_arguments.delta", SequenceNumber: 1, ItemID: "s1", Delta: `{"query":"git"}`}))
	require.Empty(t, restorer.Restore(ResponsesStreamEvent{Type: "response.function_call_arguments.done", SequenceNumber: 2, ItemID: "s1", Arguments: `{"query":"git"}`}))
	closed := restorer.Restore(ResponsesStreamEvent{Type: "response.output_item.done", SequenceNumber: 3, OutputIndex: 0, Item: &ResponsesOutput{Type: "function_call", ID: "s1", CallID: "c1", Name: "tool_search", Status: "completed"}})
	require.Equal(t, 1, closed[0].SequenceNumber)
	require.Equal(t, "tool_search_call", closed[0].Item.Type)
	require.JSONEq(t, `{"query":"git"}`, string(toolSearchCallArgumentsJSON(closed[0].Item.Arguments)))

	function := restorer.Restore(ResponsesStreamEvent{Type: "response.function_call_arguments.done", SequenceNumber: 4, ItemID: "plain", Name: "plain", Arguments: "{}"})
	require.Len(t, function, 1)
	require.Equal(t, "response.function_call_arguments.done", function[0].Type)
	require.Equal(t, 2, function[0].SequenceNumber)
}

func TestResponsesClientToolStreamRestorer_RestoresNamespaceLifecycle(t *testing.T) {
	restorer := NewResponsesClientToolStreamRestorer(ResponsesClientToolMapping{
		NamespaceTools: map[string]ResponsesNamespaceName{
			"browser__open": {Namespace: "browser", Name: "open"},
		},
	})

	added, changed, err := restorer.RestoreEvent([]byte(`{"type":"response.output_item.added","sequence_number":4,"output_index":0,"item":{"type":"function_call","id":"i1","call_id":"c1","name":"browser__open","arguments":"","status":"in_progress"}}`))
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, added, 1)
	require.Equal(t, "open", gjson.GetBytes(added[0], "item.name").String())
	require.Equal(t, "browser", gjson.GetBytes(added[0], "item.namespace").String())

	delta, changed, err := restorer.RestoreEvent([]byte(`{"type":"response.function_call_arguments.delta","sequence_number":5,"output_index":0,"item_id":"i1","name":"browser__open","delta":"{\"url\":"}`))
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, delta, 1)
	require.Equal(t, "open", gjson.GetBytes(delta[0], "name").String())

	done, changed, err := restorer.RestoreEvent([]byte(`{"type":"response.function_call_arguments.done","sequence_number":6,"output_index":0,"item_id":"i1","name":"browser__open","arguments":"{}"}`))
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, done, 1)
	require.Equal(t, "open", gjson.GetBytes(done[0], "name").String())
}

func TestResponsesClientToolStreamRestorer_ResequencePreservesUnknownNumbers(t *testing.T) {
	restorer := NewResponsesClientToolStreamRestorer(ResponsesClientToolMapping{CustomTools: map[string]bool{"exec": true}})
	_, _, err := restorer.RestoreEvent([]byte(`{"type":"response.created","sequence_number":4}`))
	require.NoError(t, err)
	payload := []byte(`{"type":"response.completed","sequence_number":7,"response":{"output":[{"type":"function_call","name":"exec","arguments":"{}"}]},"future":{"large_id":9007199254740993}}`)
	events, changed, err := restorer.RestoreEvent(payload)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, events, 1)
	restored := gjson.ParseBytes(events[0])
	require.Equal(t, int64(5), restored.Get("sequence_number").Int())
	require.Equal(t, "custom_tool_call", restored.Get("response.output.0.type").String())
	require.Equal(t, "9007199254740993", restored.Get("future.large_id").Raw)
}

func TestResponsesClientToolStreamRestorer_RawEventsPreserveUnknownFieldsAndOutputFallback(t *testing.T) {
	restorer := NewResponsesClientToolStreamRestorer(ResponsesClientToolMapping{CustomTools: map[string]bool{"exec": true}})
	passthrough, changed, err := restorer.RestoreEvent([]byte(`{"type":"response.created","sequence_number":4,"response":{"id":"r"},"upstream_extension":{"keep":true}}`))
	require.NoError(t, err)
	require.False(t, changed)
	require.Len(t, passthrough, 1)
	require.Contains(t, string(passthrough[0]), `"upstream_extension":{"keep":true}`)

	restorer.Restore(ResponsesStreamEvent{Type: "response.output_item.added", SequenceNumber: 5, OutputIndex: 9, Item: &ResponsesOutput{Type: "function_call", ID: "item", CallID: "call", Name: "exec"}})
	// Some upstreams omit every tool identity field on later argument chunks.
	require.Empty(t, restorer.Restore(ResponsesStreamEvent{Type: "response.function_call_arguments.delta", SequenceNumber: 6, OutputIndex: 9, Delta: `{"input":"pwd"}`}))
	done := restorer.Restore(ResponsesStreamEvent{Type: "response.function_call_arguments.done", SequenceNumber: 7, OutputIndex: 9})
	require.Len(t, done, 2)
	require.Equal(t, "pwd", done[1].Input)
}

func TestResponsesClientToolStreamRestorer_TerminalEventsRestoreOutput(t *testing.T) {
	mapping := ResponsesClientToolMapping{
		CustomTools: map[string]bool{"exec": true},
		ToolSearch:  true,
		NamespaceTools: map[string]ResponsesNamespaceName{
			"team__send": {Namespace: "team", Name: "send"},
		},
	}

	for _, eventType := range []string{"response.done", "response.cancelled", "response.canceled"} {
		t.Run(eventType+" restores custom_tool_call tool_search_call and namespace output", func(t *testing.T) {
			restorer := NewResponsesClientToolStreamRestorer(mapping)
			_, _, err := restorer.RestoreEvent([]byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_term","status":"in_progress","output":[]}}`))
			require.NoError(t, err)

			payload := []byte(`{"type":"` + eventType + `","sequence_number":4,"response":{"id":"resp_term","status":"completed","output":[{"type":"function_call","id":"fc_custom_1","call_id":"call_custom_1","name":"exec","arguments":"{\"input\":\"pwd\"}","status":"completed"},{"type":"function_call","id":"fc_search_1","call_id":"call_search_1","name":"tool_search","arguments":"{\"query\":\"git\"}","status":"completed"},{"type":"function_call","id":"fc_ns_1","call_id":"call_ns_1","name":"team__send","arguments":"{\"msg\":\"hi\"}","status":"completed"}]},"future":{"large_id":9007199254740993}}`)
			events, changed, err := restorer.RestoreEvent(payload)
			require.NoError(t, err)
			require.True(t, changed)
			require.Len(t, events, 1)

			restored := gjson.ParseBytes(events[0])
			require.Equal(t, eventType, restored.Get("type").String())
			require.Equal(t, int64(1), restored.Get("sequence_number").Int())
			require.Equal(t, "9007199254740993", restored.Get("future.large_id").Raw)

			customOut := restored.Get("response.output.0")
			require.Equal(t, "custom_tool_call", customOut.Get("type").String())
			require.Equal(t, "ctc_custom_1", customOut.Get("id").String())
			require.Equal(t, "call_custom_1", customOut.Get("call_id").String())
			require.Equal(t, "exec", customOut.Get("name").String())
			require.Equal(t, "pwd", customOut.Get("input").String())
			require.False(t, customOut.Get("arguments").Exists())

			searchOut := restored.Get("response.output.1")
			require.Equal(t, "tool_search_call", searchOut.Get("type").String())
			require.Equal(t, "tsc_search_1", searchOut.Get("id").String())
			require.Equal(t, "call_search_1", searchOut.Get("call_id").String())
			require.Equal(t, "client", searchOut.Get("execution").String())
			require.Equal(t, "git", searchOut.Get("arguments.query").String())
			require.False(t, searchOut.Get("name").Exists())

			nsOut := restored.Get("response.output.2")
			require.Equal(t, "function_call", nsOut.Get("type").String())
			require.Equal(t, "fc_ns_1", nsOut.Get("id").String())
			require.Equal(t, "call_ns_1", nsOut.Get("call_id").String())
			require.Equal(t, "send", nsOut.Get("name").String())
			require.Equal(t, "team", nsOut.Get("namespace").String())
		})

		t.Run(eventType+" without client tools passes through unchanged", func(t *testing.T) {
			restorer := NewResponsesClientToolStreamRestorer(mapping)
			payload := []byte(`{"type":"` + eventType + `","sequence_number":0,"response":{"id":"resp_empty","output":[]}}`)
			events, changed, err := restorer.RestoreEvent(payload)
			require.NoError(t, err)
			require.False(t, changed)
			require.Len(t, events, 1)
			require.Equal(t, string(payload), string(events[0]))
		})
	}
}
