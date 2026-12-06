package service

import (
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/stretchr/testify/require"
)

// AC136: the synthesized default prompt follows the model family selected
// after upstream model mapping, while explicit client instructions are never
// overwritten. Upstream reference: 00d68ff6df336bec2da673ac55acae000e88e58e.
func TestV07AC136InstructionsSelectedAfterModelMapping(t *testing.T) {
	account := &Account{Type: AccountTypeOAuth}
	for _, tc := range []struct {
		requestModel string
		mappedModel  string
		wantHead     string
	}{
		{"openai/gpt-5.5", "gpt-5.5", "You are Codex, a coding agent based on GPT-5"},
		{"gpt-5.5-high", "gpt-5.5", "You are Codex, a coding agent based on GPT-5"},
		{"gpt5.2", "gpt-5.2", "You are GPT-5.2 running in the Codex CLI"},
		{"gpt-5.2-xhigh", "gpt-5.2", "You are GPT-5.2 running in the Codex CLI"},
	} {
		t.Run(tc.requestModel, func(t *testing.T) {
			mapped := normalizeOpenAIModelForUpstream(account, tc.requestModel)
			require.Equal(t, tc.mappedModel, mapped)
			got := strings.TrimSpace(defaultCodexSynthInstructions(mapped))
			require.True(t, strings.HasPrefix(got, tc.wantHead), "first line: %q", firstInstructionLineForTest(got))
		})
	}

	// The selector itself still distinguishes every non-Codex version when it
	// receives that model directly.
	for _, tc := range []struct{ model, wantHead string }{
		{"gpt-5.5", "You are Codex, a coding agent based on GPT-5"},
		{"gpt-5.2", "You are GPT-5.2 running in the Codex CLI"},
		{"gpt-5.1", "You are GPT-5.1 running in the Codex CLI"},
	} {
		got := strings.TrimSpace(defaultCodexSynthInstructions(tc.model))
		require.True(t, strings.HasPrefix(got, tc.wantHead), "model %s: %q", tc.model, firstInstructionLineForTest(got))
	}

	// A Codex variant must win over the version prefix: the original Codex
	// prompt is selected, not the GPT-5.5 text.
	for _, codexModel := range []string{"gpt-5.5-codex", "gpt-5.2-codex", "gpt-5.1-codex-max"} {
		reqBody := map[string]any{
			"model": codexModel,
			"input": []any{map[string]any{"role": "user", "content": "hi"}},
		}
		applyCodexOAuthTransform(reqBody, false, false)
		instructions, ok := reqBody["instructions"].(string)
		require.True(t, ok)
		require.True(t, strings.HasPrefix(strings.TrimSpace(instructions), "You are Codex, based on GPT-5"),
			"model %s: %q", codexModel, firstInstructionLineForTest(instructions))
	}
}

func TestV07AC136ExplicitClientInstructionsArePreserved(t *testing.T) {
	for _, explicit := range []string{"client-owned instructions", "  padded client text  "} {
		reqBody := map[string]any{
			"model":        "gpt-5.5",
			"instructions": explicit,
			"input": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}

		applyCodexOAuthTransform(reqBody, false, false)

		require.Equal(t, explicit, reqBody["instructions"])
	}
}

// AC137: GPT-5.3/5.4, bare GPT-5 and unknown/empty models fall back to the
// latest maintained prompt (GPT-5.5) instead of GPT-5.1 or the Codex prompt.
func TestV07AC137OlderAndUnknownModelsUseLatestInstructions(t *testing.T) {
	latest := strings.TrimSpace(openai.CodexBaseInstructionsForModel("gpt-5.5"))
	require.NotEmpty(t, latest)

	for _, model := range []string{"gpt-5.3", "gpt-5.4", "gpt-5", "unknown-model", ""} {
		t.Run(model, func(t *testing.T) {
			reqBody := map[string]any{
				"model": model,
				"input": []any{
					map[string]any{"role": "user", "content": "hi"},
				},
			}

			applyCodexOAuthTransform(reqBody, false, false)

			instructions, ok := reqBody["instructions"].(string)
			require.True(t, ok)
			require.Equal(t, latest, strings.TrimSpace(instructions))
			require.NotEqual(t, strings.TrimSpace(openai.DefaultInstructions), strings.TrimSpace(instructions))
		})
	}
}

func firstInstructionLineForTest(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
