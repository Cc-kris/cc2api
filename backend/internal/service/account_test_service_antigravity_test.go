//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func decodeAntigravityTestPayloadT38(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(raw, &payload))
	return payload
}

func TestAntigravityBuildGeminiTestRequest_UsesPromptAndOutputRoomT38(t *testing.T) {
	svc := &AntigravityGatewayService{}
	for _, tc := range []struct{ prompt, want string }{{"hello there", "hello there"}, {"", "hi"}, {"   ", "hi"}} {
		raw, err := svc.buildGeminiTestRequestWithPrompt("project", "gemini-4-argon-high", tc.prompt)
		require.NoError(t, err)
		payload := decodeAntigravityTestPayloadT38(t, raw)
		request := payload["request"].(map[string]any)
		contents := request["contents"].([]any)
		parts := contents[0].(map[string]any)["parts"].([]any)
		require.Equal(t, tc.want, parts[0].(map[string]any)["text"])
		generation := request["generationConfig"].(map[string]any)
		require.EqualValues(t, 256, generation["maxOutputTokens"])
		require.EqualValues(t, antigravityTestMaxOutputTokens, generation["maxOutputTokens"])
	}
}

func TestAntigravityBuildClaudeTestRequest_UsesPromptAndOutputRoomT38(t *testing.T) {
	svc := &AntigravityGatewayService{}
	for _, tc := range []struct{ prompt, want string }{{"hello there", "hello there"}, {"", "hi"}, {"  ", "hi"}} {
		raw, err := svc.buildClaudeTestRequest("project", "claude-sonnet-4-6", tc.prompt)
		require.NoError(t, err)
		payload := decodeAntigravityTestPayloadT38(t, raw)
		request := payload["request"].(map[string]any)
		contents := request["contents"].([]any)
		parts := contents[0].(map[string]any)["parts"].([]any)
		require.Equal(t, tc.want, parts[0].(map[string]any)["text"])
		generation := request["generationConfig"].(map[string]any)
		require.EqualValues(t, 256, generation["maxOutputTokens"])
	}
}

func TestAntigravityConnectionTestModelRoutingT38(t *testing.T) {
	require.True(t, shouldUseAntigravityGeminiTestRequest("gemini-alias", "gemini-4-argon-high"))
	require.False(t, shouldUseAntigravityGeminiTestRequest("gemini-alias", "claude-sonnet-4-6"))
	require.False(t, shouldUseAntigravityGeminiTestRequest("claude-sonnet-4-6", "claude-sonnet-4-6"))
}
