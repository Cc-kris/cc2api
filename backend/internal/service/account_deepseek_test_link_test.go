package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildOpenAIResponsesURLForPlatformDeepSeekHasNoV1(t *testing.T) {
	t.Parallel()

	require.Equal(t, "https://token.example.com/responses",
		buildOpenAIResponsesURLForPlatform(PlatformDeepSeek, "https://token.example.com"))
	require.Equal(t, "https://token.example.com/v1/responses",
		buildOpenAIResponsesURLForPlatform(PlatformDeepSeek, "https://token.example.com/v1"))
	require.Equal(t, "https://api.deepseek.com/responses",
		buildOpenAIResponsesURLForPlatform(PlatformDeepSeek, "https://api.deepseek.com"))
}

func TestBuildOpenAIResponsesURLForPlatformOthersKeepV1(t *testing.T) {
	t.Parallel()

	require.Equal(t, "https://api.openai.com/v1/responses",
		buildOpenAIResponsesURLForPlatform(PlatformOpenAI, "https://api.openai.com"))
	require.Equal(t, "https://api.moonshot.cn/v1/responses",
		buildOpenAIResponsesURLForPlatform(PlatformKimi, "https://api.moonshot.cn"))
}
