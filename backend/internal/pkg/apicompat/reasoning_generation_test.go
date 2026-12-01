package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// GPT-5 and every later generation are reasoning-only: forwarding temperature or
// top_p makes the Responses API reject the request with "Unsupported parameter".
// The check is keyed on the generation number so a new family (gpt-6-astra and
// whatever follows) does not silently fall into the sampling branch.
func TestIsReasoningModelCoversLaterGenerations(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"gpt-6-astra", true},
		{"gpt-6", true},
		{"gpt-7-whatever", true},
		{"gpt-6-sol", true},
		{"gpt-5.5", true},
		{"gpt-5.2", true},
		{"gpt-5", true},
		{"GPT-6-Astra", true},
		{"  gpt-6-astra  ", true},
		{"gpt-4o", false},
		{"gpt-4.1", false},
		{"gpt-image-1", false},
		{"gpt-audio", false},
		{"claude-opus-4-6", false},
		{"gemini-3.1-pro", false},
		{"", false},
	} {
		if got := isReasoningModel(tc.model); got != tc.want {
			t.Errorf("isReasoningModel(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func TestOpenAIModelGeneration(t *testing.T) {
	for _, tc := range []struct {
		model     string
		wantMajor int
		wantOK    bool
	}{
		{"gpt-6-astra", 6, true},
		{"gpt-5.5", 5, true},
		{"gpt-4o", 4, true},
		{"gpt-10-future", 10, true},
		{"gpt-image-1", 0, false},
		{"claude-opus-4-6", 0, false},
		{"", 0, false},
	} {
		major, ok := openAIModelGeneration(tc.model)
		if major != tc.wantMajor || ok != tc.wantOK {
			t.Errorf("openAIModelGeneration(%q) = (%d, %v), want (%d, %v)",
				tc.model, major, ok, tc.wantMajor, tc.wantOK)
		}
	}
}

func TestAnthropicToResponses_SamplingGenerationBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		reasoning   bool
	}{
		{"gpt5", "gpt-5", true},
		{"gpt5_5", "gpt-5.5", true},
		{"gpt6", "gpt-6", true},
		{"astra", "gpt-6-astra", true},
		{"sol", "gpt-6-sol", true},
		{"luna", "gpt-6-luna", true},
		{"case_and_space", "  GPT-7-Future  ", true},
		{"two_digit_generation", "gpt-10-future", true},
		{"gpt4o", "gpt-4o", false},
		{"gpt4_1", "gpt-4.1", false},
		{"image", "gpt-image-1", false},
		{"audio", "gpt-audio", false},
		{"other_provider", "claude-opus-4-6", false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			temperature, topP := 0.7, 0.85
			resp, err := AnthropicToResponses(&AnthropicRequest{
				Model: tc.model, MaxTokens: 1024,
				Messages:    []AnthropicMessage{{Role: "user", Content: json.RawMessage(`"Hello"`)}},
				Temperature: &temperature, TopP: &topP,
			})
			require.NoError(t, err)
			wire, err := json.Marshal(resp)
			require.NoError(t, err)
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(wire, &fields))
			if tc.reasoning {
				require.NotContains(t, fields, "temperature")
				require.NotContains(t, fields, "top_p")
				return
			}
			require.JSONEq(t, "0.7", string(fields["temperature"]))
			require.JSONEq(t, "0.85", string(fields["top_p"]))
		})
	}
}
