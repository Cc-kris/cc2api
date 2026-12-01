package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// AC95 T22: a client tool_search_output that carries discovered tools but no
// output must be lowered to a function_call_output whose output string is the
// serialized tools payload. Grok/ModelInput rejects the private tools/status/
// execution fields, so they are dropped once the value is encoded.
func TestAdaptResponsesClientTools_StringifiesToolSearchDiscoveryOutput(t *testing.T) {
	requestJSON := `{
		"tools":[{"type":"tool_search"}],
		"input":[
			{"type":"tool_search_call","id":"tsc_client","call_id":"call_search","arguments":{"query":"codex app"},"execution":"client","status":"completed"},
			{"type":"tool_search_output","id":"tso_client","call_id":"call_search","execution":"client","status":"completed","tools":[
				{"type":"namespace","name":"codex_app","tools":[{"type":"function","name":"load_workspace_dependencies","description":"Load workspace dependencies","parameters":{"type":"object","properties":{},"additionalProperties":false}}]}
			]}
		]
	}`
	var req map[string]any
	require.NoError(t, json.Unmarshal([]byte(requestJSON), &req))
	_, changed, err := AdaptResponsesClientTools(req)
	require.NoError(t, err)
	require.True(t, changed)

	input, ok := req["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 2)
	output, ok := input[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "function_call_output", output["type"])
	require.NotContains(t, output, "tools")
	require.NotContains(t, output, "status")
	require.NotContains(t, output, "execution")

	outputText, ok := output["output"].(string)
	require.True(t, ok, "discovered tools must be lowered into a string output")
	require.JSONEq(t, `[{"type":"namespace","name":"codex_app","tools":[{"type":"function","name":"load_workspace_dependencies","description":"Load workspace dependencies","parameters":{"type":"object","properties":{},"additionalProperties":false}}]}]`, outputText)
}

// Edge matrix for the same lowering: preexisting output wins, an empty tools
// array is a valid empty string output, malformed values stay visibly
// malformed rather than silently disappearing.
func TestAdaptResponsesClientTools_ToolSearchOutputEdgeCases(t *testing.T) {
	unencodableOutput := make(chan struct{})
	tests := []struct {
		name             string
		item             map[string]any
		wantOutput       any
		wantOutputExists bool
		wantPrivateKeys  []string
		wantExactOutput  bool
	}{
		{
			name:             "absent tools and output remains visibly malformed",
			item:             map[string]any{"type": "tool_search_output", "call_id": "call_empty", "status": "completed"},
			wantOutputExists: false,
			wantPrivateKeys:  []string{"status"},
		},
		{
			name: "preexisting string output wins",
			item: map[string]any{
				"type": "tool_search_output", "call_id": "call_legacy", "output": "legacy",
				"tools": []any{map[string]any{"type": "function", "name": "ignored"}}, "execution": "client",
			},
			wantOutput:       "legacy",
			wantOutputExists: true,
			wantExactOutput:  true,
		},
		{
			name: "preexisting object output is serialized",
			item: map[string]any{
				"type": "tool_search_output", "call_id": "call_object", "output": map[string]any{"groups": []any{"github"}},
				"tools": []any{map[string]any{"type": "function", "name": "ignored"}},
			},
			wantOutput:       `{"groups":["github"]}`,
			wantOutputExists: true,
			wantExactOutput:  true,
		},
		{
			name: "unencodable preexisting output remains visibly malformed",
			item: map[string]any{
				"type": "tool_search_output", "call_id": "call_bad_output", "output": unencodableOutput,
				"tools": []any{map[string]any{"type": "function", "name": "retained"}}, "status": "completed", "execution": "client",
			},
			wantOutput:       unencodableOutput,
			wantOutputExists: true,
			wantPrivateKeys:  []string{"tools", "status", "execution"},
		},
		{
			name: "empty tools array is a valid empty output",
			item: map[string]any{
				"type": "tool_search_output", "call_id": "call_empty_tools",
				"tools": []any{}, "status": "completed", "execution": "client",
			},
			wantOutput:       `[]`,
			wantOutputExists: true,
			wantExactOutput:  true,
		},
		{
			name: "non-array tools value is serialized directly",
			item: map[string]any{
				"type": "tool_search_output", "call_id": "call_malformed",
				"tools": map[string]any{"unexpected": true}, "status": "completed", "execution": "client",
			},
			wantOutput:       `{"unexpected":true}`,
			wantOutputExists: true,
			wantExactOutput:  true,
		},
		{
			name: "unencodable tools remains visibly malformed",
			item: map[string]any{
				"type": "tool_search_output", "call_id": "call_unencodable", "tools": make(chan struct{}), "status": "completed",
			},
			wantOutputExists: false,
			wantPrivateKeys:  []string{"tools", "status"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := map[string]any{
				"tools": []any{map[string]any{"type": "tool_search"}},
				"input": []any{tt.item},
			}
			_, changed, err := AdaptResponsesClientTools(req)
			require.NoError(t, err)
			require.True(t, changed)
			input := requireResponsesClientToolValue[[]any](t, req["input"])
			output := requireResponsesClientToolValue[map[string]any](t, input[0])
			require.Equal(t, "function_call_output", output["type"])
			actualOutput, outputExists := output["output"]
			require.Equal(t, tt.wantOutputExists, outputExists)
			if tt.wantOutputExists {
				require.Equal(t, tt.wantOutput, actualOutput)
			}
			if tt.wantExactOutput {
				require.Equal(t, map[string]any{
					"type":    "function_call_output",
					"call_id": output["call_id"],
					"output":  tt.wantOutput,
				}, output)
			}
			if len(tt.wantPrivateKeys) > 0 {
				for _, key := range tt.wantPrivateKeys {
					require.Contains(t, output, key)
				}
			} else {
				require.NotContains(t, output, "tools")
				require.NotContains(t, output, "status")
				require.NotContains(t, output, "execution")
			}
		})
	}
}
