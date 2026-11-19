package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV06AC126ChatFallbackDiscoveryParity(t *testing.T) {
	const declarations = `[{"type":"tool_search"},{"type":"function","name":"inspect","parameters":{"type":"object"}}]`
	const resultTools = `[{"type":"function","name":"inspect","parameters":{"type":"object"}},{"type":"custom","name":"note"},{"type":"namespace","name":"workspace","tools":[{"type":"function","name":"list","parameters":{"type":"object"}}]}]`
	for _, tc := range []struct {
		name, tools, output string
		want                []string
		conflict            bool
	}{
		{"completed/dedupe/types", declarations, `{"status":"completed","execution":"client","tools":` + resultTools + `}`, []string{"tool_search", "inspect", "note", "workspace__list"}, false},
		{"legacy without status", declarations, `{"tools":` + resultTools + `}`, []string{"tool_search", "inspect", "note", "workspace__list"}, false},
		{"pending not admitted", declarations, `{"status":"in_progress","tools":` + resultTools + `}`, []string{"tool_search", "inspect"}, false},
		{"no search declaration", `[{"type":"function","name":"inspect"}]`, `{"status":"completed","tools":` + resultTools + `}`, []string{"inspect"}, false},
		{"conflicting definition", declarations, `{"status":"completed","tools":[{"type":"function","name":"inspect","parameters":{"type":"string"}}]}`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output map[string]any
			require.NoError(t, json.Unmarshal([]byte(tc.output), &output))
			output["type"], output["call_id"] = "tool_search_output", "call_fixture"
			var declarations []any
			require.NoError(t, json.Unmarshal([]byte(tc.tools), &declarations))
			request := map[string]any{"model": "gpt-5", "tools": declarations, "input": []any{
				map[string]any{"type": "tool_search_call", "call_id": "call_fixture", "arguments": map[string]any{"query": "workspace"}}, output,
			}}
			encoded, err := json.Marshal(request)
			require.NoError(t, err)
			var req ResponsesRequest
			require.NoError(t, json.Unmarshal(encoded, &req))

			nativeMapping, _, nativeErr := AdaptResponsesClientTools(request)
			fallback, fallbackErr := EffectiveResponsesTools(&req)
			chat, chatErr := ResponsesToChatCompletionsRequest(&req)
			if tc.conflict {
				require.ErrorContains(t, nativeErr, "conflicts")
				require.EqualError(t, fallbackErr, nativeErr.Error())
				require.ErrorContains(t, chatErr, "conflicts")
				return
			}
			require.NoError(t, nativeErr)
			require.NoError(t, fallbackErr)
			require.NoError(t, chatErr)
			nativeJSON, err := json.Marshal(request["tools"])
			require.NoError(t, err)
			var native []ResponsesTool
			require.NoError(t, json.Unmarshal(nativeJSON, &native))
			nativeNames := make([]string, 0, len(native))
			for _, tool := range native {
				require.Equal(t, "function", tool.Type)
				nativeNames = append(nativeNames, tool.Name)
			}
			require.Equal(t, tc.want, nativeNames)
			require.Equal(t, HasToolSearchTool(fallback), nativeMapping.ToolSearch)
			require.Equal(t, CustomToolNames(fallback), nativeMapping.CustomTools)
			lowered := make([]string, 0, len(chat.Tools))
			for _, tool := range chat.Tools {
				lowered = append(lowered, tool.Function.Name)
			}
			require.Equal(t, tc.want, lowered)
		})
	}
}
