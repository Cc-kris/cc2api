package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPrepareBedrockRequestBodyWithTokens_T32FieldsAndBeta(t *testing.T) {
	input := []byte(`{"provider":"claude","metadata":{"user_id":"u"},"model":"claude-opus-4-6","stream":true,"messages":[{"role":"user","content":"hi"}],"context_management":{"edits":[]},"anthropic_beta":["unsupported-beta"]}`)

	result, err := PrepareBedrockRequestBodyWithTokens(input, "us.anthropic.claude-opus-4-6-v1", nil, false)
	require.NoError(t, err)
	assert.False(t, gjson.GetBytes(result, "provider").Exists())
	assert.False(t, gjson.GetBytes(result, "metadata").Exists())
	assert.False(t, gjson.GetBytes(result, "anthropic_beta").Exists())
	assert.False(t, gjson.GetBytes(result, "context_management").Exists())
}

func bedrockAnthropicBetaNames(body []byte) []string {
	arr := gjson.GetBytes(body, "anthropic_beta").Array()
	names := make([]string, len(arr))
	for i, token := range arr {
		names[i] = token.String()
	}
	return names
}

func TestPrepareBedrockRequestBodyWithTokens_T32KeepsSupportedContextManagement(t *testing.T) {
	input := []byte(`{"messages":[{"role":"user","content":"hi"}],"context_management":{"edits":[]}}`)
	result, err := PrepareBedrockRequestBodyWithTokens(input, "us.anthropic.claude-opus-4-6-v1", []string{bedrockContextManagementBetaToken}, false)
	require.NoError(t, err)
	assert.True(t, gjson.GetBytes(result, "context_management").Exists())
	assert.Equal(t, []string{bedrockContextManagementBetaToken}, bedrockAnthropicBetaNames(result))
}
