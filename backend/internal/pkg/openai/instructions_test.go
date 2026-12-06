package openai

import (
	"strings"
	"testing"
)

func firstInstructionLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// CodexBaseInstructionsForModel 应按模型返回对应的真实 Codex base prompt。
// 上游参考：00d68ff6df336bec2da673ac55acae000e88e58e
func TestCodexBaseInstructionsForModel(t *testing.T) {
	cases := []struct {
		model    string
		wantHead string
	}{
		{"gpt-6-astra", "You are Codex, an agent based on GPT-6"},
		{"gpt-6", "You are Codex, an agent based on GPT-6"},
		{"openai/gpt-6-astra", "You are Codex, an agent based on GPT-6"},
		{"OPENAI/GPT-6_ASTRA", "You are Codex, an agent based on GPT-6"},
		{"gpt-6-astra-2026-09-01", "You are Codex, an agent based on GPT-6"},
		{"gpt-5-codex", "You are Codex, based on GPT-5"},
		{"gpt-5.3-codex", "You are Codex, based on GPT-5"},
		{"gpt-5.3-codex-spark", "You are Codex, based on GPT-5"},
		{"gpt-5.1-codex-max", "You are Codex, based on GPT-5"},
		{"gpt-5.2-codex", "You are Codex, based on GPT-5"},
		{"gpt-5.5-codex", "You are Codex, based on GPT-5"}, // codex 优先于 5.5 前缀
		{"gpt-5.5", "You are Codex, a coding agent based on GPT-5"},
		{"gpt-5.2", "You are GPT-5.2 running in the Codex CLI"},
		{"gpt-5.1", "You are GPT-5.1 running in the Codex CLI"},
		{"openai/gpt-5.2", "You are GPT-5.2 running in the Codex CLI"},
		{"gpt5.2", "You are GPT-5.2 running in the Codex CLI"},
		{"GPT-5.2", "You are GPT-5.2 running in the Codex CLI"},
		{"openai/gpt-5.1", "You are GPT-5.1 running in the Codex CLI"},
		{"gpt5.1", "You are GPT-5.1 running in the Codex CLI"},
		{"OPENAI/GPT-5.5", "You are Codex, a coding agent based on GPT-5"},
		{"gpt5.5", "You are Codex, a coding agent based on GPT-5"},
		{"openai/gpt-5.5-codex", "You are Codex, based on GPT-5"},
		{"gpt-5", "You are Codex, a coding agent based on GPT-5"},   // 回退到最新（GPT-5.5）
		{"gpt-5.4", "You are Codex, a coding agent based on GPT-5"}, // 未单独维护 → 最新
		{"gpt-5.3", "You are Codex, a coding agent based on GPT-5"}, // 未单独维护 → 最新
		{"some-unknown-model", "You are Codex, a coding agent based on GPT-5"},
		{"", "You are Codex, a coding agent based on GPT-5"}, // 回退到最新
	}
	for _, c := range cases {
		got := strings.TrimSpace(CodexBaseInstructionsForModel(c.model))
		if got == "" {
			t.Errorf("model %q: got empty instructions", c.model)
			continue
		}
		if !strings.HasPrefix(got, c.wantHead) {
			t.Errorf("model %q: got prefix %q, want %q", c.model, firstInstructionLine(got), c.wantHead)
		}
	}
}

// 专用 prompt 文件意外为空白时，选择链必须继续前进并最终落到 DefaultInstructions，
// 任何模型都不得得到空 instructions。
func TestCodexBaseInstructionsForModelFallsBackWhenPromptFilesBlank(t *testing.T) {
	orig55, orig52, orig51 := instructionsGPT55, instructionsGPT52, instructionsGPT51
	origAstra := instructionsGPT6Astra
	t.Cleanup(func() {
		instructionsGPT55, instructionsGPT52, instructionsGPT51 = orig55, orig52, orig51
		instructionsGPT6Astra = origAstra
	})

	blankAll := func() {
		instructionsGPT55, instructionsGPT52, instructionsGPT51 = "", " \n\t ", "\n"
	}
	assertNeverEmpty := func(t *testing.T, model string) string {
		t.Helper()
		got := CodexBaseInstructionsForModel(model)
		if strings.TrimSpace(got) == "" {
			t.Fatalf("model %q: got empty instructions", model)
		}
		return got
	}

	t.Run("latest blank falls back to default", func(t *testing.T) {
		instructionsGPT55 = "  \n\t"
		if got := assertNeverEmpty(t, "gpt-5.5"); got != DefaultInstructions {
			t.Errorf("gpt-5.5 blank prompt: got %q, want DefaultInstructions", firstInstructionLine(got))
		}
		if got := assertNeverEmpty(t, "gpt-5.4"); got != DefaultInstructions {
			t.Errorf("gpt-5.4 blank latest prompt: got %q, want DefaultInstructions", firstInstructionLine(got))
		}
	})

	t.Run("version prompt blank falls through to latest", func(t *testing.T) {
		instructionsGPT55 = "latest-prompt"
		instructionsGPT52 = "  "
		if got := assertNeverEmpty(t, "gpt-5.2"); got != "latest-prompt" {
			t.Errorf("gpt-5.2 blank prompt: got %q, want latest", got)
		}
		instructionsGPT51 = ""
		if got := assertNeverEmpty(t, "gpt-5.1"); got != "latest-prompt" {
			t.Errorf("gpt-5.1 blank prompt: got %q, want latest", got)
		}
	})

	t.Run("all dedicated prompts blank falls back to default", func(t *testing.T) {
		blankAll()
		for _, model := range []string{"gpt-5.5", "gpt-5.4", "gpt-5.3", "gpt-5.2", "gpt-5.1", "gpt-5", "", "unknown-model"} {
			if got := assertNeverEmpty(t, model); got != DefaultInstructions {
				t.Errorf("model %q: got %q, want DefaultInstructions", model, firstInstructionLine(got))
			}
		}
	})

	t.Run("codex models keep the original prompt", func(t *testing.T) {
		blankAll()
		for _, model := range []string{"gpt-5.5-codex", "gpt-5.2-codex", "gpt-5-codex"} {
			if got := assertNeverEmpty(t, model); got != DefaultInstructions {
				t.Errorf("model %q: got %q, want the original Codex prompt", model, firstInstructionLine(got))
			}
		}
	})

	t.Run("blank Astra prompt falls through to latest", func(t *testing.T) {
		instructionsGPT6Astra = "  \n\t"
		if got := assertNeverEmpty(t, "gpt-6-astra"); got != latestCodexInstructions() {
			t.Errorf("gpt-6-astra blank prompt: got %q, want latest", firstInstructionLine(got))
		}
	})
}
