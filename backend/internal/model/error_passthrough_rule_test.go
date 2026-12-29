package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAllPlatformsIncludesEveryConcretePlatform(t *testing.T) {
	require.ElementsMatch(t, []string{
		"anthropic",
		"openai",
		"gemini",
		"antigravity",
		"grok",
		"kimi",
		"zhipu",
		"deepseek",
		"minimax",
		"command_code",
		"cline",
		"typesafe",
		"opencode_go",
	}, AllPlatforms())
	require.NotContains(t, AllPlatforms(), "seedace")
	require.NotContains(t, AllPlatforms(), "ollama")
}
