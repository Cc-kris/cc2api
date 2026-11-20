package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Synthetic declarative items only. No tool is executed.

// A retained id on an unknown item type is a real item. The reference keeps it,
// while the typed custom call and its output get ctc_1 and both survive.
func TestApplyCodexOAuthTransform_RetainedRealItemIDCollidingWithReferenceStaysUnchanged(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-5.2",
		"input": []any{
			map[string]any{"type": "future_item", "id": "call_1", "payload": "keep"},
			map[string]any{"type": "custom_tool_call", "call_id": "call_1", "name": "shell", "input": "pwd"},
			map[string]any{"type": "custom_tool_call_output", "call_id": "call_1", "output": "ok"},
			map[string]any{"type": "item_reference", "id": "call_1"},
		},
		"tool_choice": "auto",
	}

	applyCodexOAuthTransform(reqBody, false, false)

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 4)
	real, ok := input[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "call_1", real["id"], "retained unknown-type item id must survive")
	require.Equal(t, "keep", real["payload"])
	call := input[1].(map[string]any)
	require.Equal(t, "ctc_1", call["call_id"])
	require.Equal(t, "ctc_1", input[2].(map[string]any)["call_id"])
	ref := input[3].(map[string]any)
	require.Equal(t, "call_1", ref["id"], "reference matching a real item id must not be rewritten")
}

// An id with a constrained prefix that is invalid is stripped by the id rule,
// so it does not count as a real item. The reference maps to the typed call.
func TestApplyCodexOAuthTransform_StrippedInvalidItemIDIsNotRealForReferences(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-5.2",
		"input": []any{
			map[string]any{"type": "message", "id": "call_1", "role": "user", "content": []any{}},
			map[string]any{"type": "custom_tool_call", "call_id": "call_1", "name": "shell", "input": "pwd"},
			map[string]any{"type": "item_reference", "id": "call_1"},
		},
		"tool_choice": "auto",
	}

	applyCodexOAuthTransform(reqBody, false, false)

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 3)
	require.Equal(t, "ctc_1", input[2].(map[string]any)["id"])
}

// With call_id missing, the filter uses id as the call id. A whitespace-padded
// reference still matches that call after trimming.
func TestApplyCodexOAuthTransform_CallIDFallbackFromIDMapsWhitespaceReference(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-5.2",
		"input": []any{
			map[string]any{"type": "custom_tool_call", "id": "call_1", "name": "shell", "input": "pwd"},
			map[string]any{"type": "custom_tool_call_output", "call_id": "call_1", "output": "ok"},
			map[string]any{"type": "item_reference", "id": " call_1 "},
		},
		"tool_choice": "auto",
	}

	applyCodexOAuthTransform(reqBody, false, false)

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 3)
	require.Equal(t, "ctc_1", input[0].(map[string]any)["call_id"])
	require.Equal(t, "ctc_1", input[1].(map[string]any)["call_id"])
	require.Equal(t, "ctc_1", input[2].(map[string]any)["id"])
}

// Preserve mode keeps valid call ids as sent. The reference maps to that same id.
func TestApplyCodexOAuthTransform_PreserveCallIDsKeepsValidReferencePairing(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-5.2",
		"input": []any{
			map[string]any{"type": "custom_tool_call", "call_id": "call_1", "name": "shell", "input": "pwd"},
			map[string]any{"type": "custom_tool_call_output", "call_id": "call_1", "output": "ok"},
			map[string]any{"type": "item_reference", "id": "call_1"},
		},
		"tool_choice": "auto",
	}

	applyCodexOAuthTransformWithOptions(reqBody, codexOAuthTransformOptions{PreserveToolCallIDs: true})

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 3)
	require.Equal(t, "call_1", input[0].(map[string]any)["call_id"])
	require.Equal(t, "call_1", input[1].(map[string]any)["call_id"])
	require.Equal(t, "call_1", input[2].(map[string]any)["id"])
}
