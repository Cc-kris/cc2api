package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// V13-R34 + V07-T51 (commit 6043810ad) guard: client and tool-output text MUST
// NOT be silently truncated or rewritten. Upstreams own text-length rejection
// so clients and Ops preserve explicit upstream errors.
func TestV13R34_NoTruncationGuard_PreservesOversizedInputs(t *testing.T) {
	// Exceed openAIResponsesInputTextMaxChars on ASCII, multi-byte UTF-8 CJK,
	// and tool-output shapes to prove truncateOpenAIResponsesInputText remains
	// a strict no-op.
	oversizedASCII := strings.Repeat("a", openAIResponsesInputTextMaxChars+32)
	oversizedUTF8 := strings.Repeat("中", 256*1024) + "🚀tail"

	t.Run("string input is never mutated", func(t *testing.T) {
		reqBody := map[string]any{
			"model": "gpt-5.4",
			"input": oversizedASCII,
		}
		changed := truncateOpenAIResponsesInputText(reqBody)
		require.False(t, changed)
		require.Equal(t, oversizedASCII, reqBody["input"])
	})

	t.Run("message content and tool outputs are never truncated", func(t *testing.T) {
		reqBody := map[string]any{
			"model": "gpt-5.4",
			"input": []any{
				map[string]any{
					"type": "message",
					"role": "user",
					"content": []any{
						map[string]any{"type": "input_text", "text": oversizedUTF8},
					},
				},
				map[string]any{
					"type":    "function_call_output",
					"call_id": "call_big",
					"output":  oversizedASCII,
				},
				map[string]any{
					"type":    "custom_tool_call_output",
					"call_id": "call_utf8",
					"output": []any{
						map[string]any{"type": "input_text", "text": oversizedUTF8},
					},
				},
			},
		}

		changed := truncateOpenAIResponsesInputText(reqBody)
		require.False(t, changed)

		items := reqBody["input"].([]any)
		msgContent := items[0].(map[string]any)["content"].([]any)
		require.Equal(t, oversizedUTF8, msgContent[0].(map[string]any)["text"])
		require.Equal(t, oversizedASCII, items[1].(map[string]any)["output"])
		customParts := items[2].(map[string]any)["output"].([]any)
		require.Equal(t, oversizedUTF8, customParts[0].(map[string]any)["text"])
	})

	t.Run("raw body precheck never signals truncation", func(t *testing.T) {
		rawBody := make([]byte, 0, len(oversizedASCII)+64)
		rawBody = append(rawBody, `{"model":"gpt-5.4","input":"`...)
		rawBody = append(rawBody, oversizedASCII...)
		rawBody = append(rawBody, `"}`...)
		require.False(t, openAIResponsesInputMayNeedTruncation(rawBody))
		require.False(t, openAIResponsesInputMayNeedTruncation([]byte(`{"input":[{"type":"function_call_output","output":"`+oversizedUTF8+`"}]}`)))
	})
}
