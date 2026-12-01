package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

func TestCleanGeminiNativeThoughtSignatures_ReplacesNestedThoughtSignatures(t *testing.T) {
	input := []byte(`{
		"contents": [
			{
				"role": "user",
				"parts": [{"text": "hello"}]
			},
			{
				"role": "model",
				"parts": [
					{"text": "thinking", "thought": true, "thoughtSignature": "sig_1"},
					{"functionCall": {"name": "toolA", "args": {"k": "v"}}, "thoughtSignature": "sig_2"}
				]
			}
		],
		"cachedContent": {
			"parts": [{"text": "cached", "thoughtSignature": "sig_3"}]
		},
		"signature": "keep_me"
	}`)

	cleaned := CleanGeminiNativeThoughtSignatures(input)

	var got map[string]any
	require.NoError(t, json.Unmarshal(cleaned, &got))

	require.NotContains(t, string(cleaned), `"thoughtSignature":"sig_1"`)
	require.NotContains(t, string(cleaned), `"thoughtSignature":"sig_2"`)
	require.NotContains(t, string(cleaned), `"thoughtSignature":"sig_3"`)
	require.Contains(t, string(cleaned), `"thoughtSignature":"`+antigravity.DummyThoughtSignature+`"`)
	require.Contains(t, string(cleaned), `"signature":"keep_me"`)
}

func TestCleanGeminiNativeThoughtSignatures_InvalidJSONReturnsOriginal(t *testing.T) {
	input := []byte(`{"contents":[invalid-json]}`)

	cleaned := CleanGeminiNativeThoughtSignatures(input)

	require.Equal(t, input, cleaned)
}

func TestCleanGeminiNativeThoughtSignatures_PreservesNoopBytes(t *testing.T) {
	for _, body := range []string{
		` { "contents": [ {"text":"thoughtSignature", "id":9007199254740993} ] } `,
		`{"thoughtSignature" : "` + antigravity.DummyThoughtSignature + `", "scale" : 1.2300e-4}`,
		`{"thoughtSignature":"old"} {"trailing":true}`,
	} {
		require.Equal(t, body, string(CleanGeminiNativeThoughtSignatures([]byte(body))))
	}
}

func TestCleanGeminiNativeThoughtSignatures_EscapedKeyAndExactNumbers(t *testing.T) {
	// Build the JSON escape explicitly so the fixture does not contain a literal key.
	body := []byte(`{"parts":[{"thought` + string(byte(92)) + `u0053ignature":"old", "id":9007199254740993, "scale":1.2300e-4}]}`)
	out := string(CleanGeminiNativeThoughtSignatures(body))
	require.Contains(t, out, `"thoughtSignature":"`+antigravity.DummyThoughtSignature+`"`)
	require.Contains(t, out, `"id":9007199254740993`)
	require.Contains(t, out, `"scale":1.2300e-4`)
}

func TestReplaceThoughtSignaturesRecursive_OnlyReplacesTargetField(t *testing.T) {
	input := map[string]any{
		"thoughtSignature": "sig_root",
		"signature":        "keep_signature",
		"nested": []any{
			map[string]any{
				"thoughtSignature": "sig_nested",
				"signature":        "keep_nested_signature",
			},
		},
	}

	require.True(t, replaceThoughtSignaturesRecursive(input))
	require.False(t, replaceThoughtSignaturesRecursive(input), "existing marker needs no rewrite")
	require.Equal(t, antigravity.DummyThoughtSignature, input["thoughtSignature"])
	require.Equal(t, "keep_signature", input["signature"])

	nested, ok := input["nested"].([]any)
	require.True(t, ok)
	nestedMap, ok := nested[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, antigravity.DummyThoughtSignature, nestedMap["thoughtSignature"])
	require.Equal(t, "keep_nested_signature", nestedMap["signature"])
}
