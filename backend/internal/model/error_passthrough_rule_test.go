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
		"typesafe",
	}, AllPlatforms())
	require.NotContains(t, AllPlatforms(), "seedace")
	require.NotContains(t, AllPlatforms(), "ollama")
}
