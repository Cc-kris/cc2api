package admin

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestPlatformLiteLLMProvidersCombinesCatalogWithRegistry(t *testing.T) {
	for platform, want := range map[string][]string{
		service.PlatformAnthropic:   {"anthropic"},
		service.PlatformOpenAI:      {"openai"},
		service.PlatformGemini:      {"gemini", "vertex_ai-language-models", "vertex_ai-embedding-models"},
		service.PlatformAntigravity: {"anthropic"},
		service.PlatformGrok:        {"xai"},
		service.PlatformKimi:        {"moonshot"},
		service.PlatformZhipu:       {"zhipu"},
		service.PlatformDeepSeek:    {"deepseek"},
		service.PlatformMiniMax:     {"minimax"},
		service.PlatformTypeSafe:    {"typesafe"},
	} {
		got, ok := platformLiteLLMProviders(platform)
		require.True(t, ok, platform)
		require.Equal(t, want, got, platform)
	}
	for _, platform := range []string{service.PlatformSeedace, service.PlatformOllama, "unknown"} {
		_, ok := platformLiteLLMProviders(platform)
		require.False(t, ok, platform)
	}
}
