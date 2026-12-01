package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIOAuthModelForeignPrefixBoundaries(t *testing.T) {
	for _, tt := range []struct {
		model   string
		allowed bool
	}{
		{"qwen-omni", false}, {" QWEN2-VL ", false}, {"org/Qwen3-Coder", false}, {"qwen4-test", false},
		{"qwen", true}, {"qwen2", true}, {"qwen3coder", true}, {"QWEN4Preview", true},
		{"llama-vision", false}, {"LLAMA2-70B", false}, {"org/Llama3-Instruct", false},
		{"llama", true}, {"llama2", true}, {"LLAMA3Coder", true},
		{"DeepSeek-V4", false}, {"Org/DEEPSEEK-V4", false}, {"deepseekcoder", true}, {"DeepSeek", true},
		{"unrelated-deepseek-v4", true}, {"gpt-5.5", false}, {"gpt-5.4", true},
	} {
		t.Run(tt.model, func(t *testing.T) {
			account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			require.Equal(t, tt.allowed, account.IsModelSupported(tt.model))
		})
	}

	const model = "DeepSeek-V4"
	explicitMapping := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{
		"model_mapping": map[string]any{model: "gpt-5.4"},
	}}
	require.True(t, explicitMapping.IsModelSupported(model))
	require.False(t, explicitMapping.IsModelSupported("qwen-omni"))
	passthrough := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{"openai_passthrough": true}}
	require.True(t, passthrough.IsModelSupported(model))
	require.True(t, (&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}).IsModelSupported(model))
}
