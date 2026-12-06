package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func terraCodexDescriptor(t *testing.T) map[string]any {
	t.Helper()
	var descriptor map[string]any
	require.NoError(t, json.Unmarshal(openai.CodexGPT61TerraMetadata, &descriptor))
	return descriptor
}

func terraOfficialInstructions(t *testing.T) string {
	t.Helper()
	var descriptor struct {
		ModelMessages struct {
			InstructionsTemplate string `json:"instructions_template"`
		} `json:"model_messages"`
	}
	require.NoError(t, json.Unmarshal(openai.CodexGPT61TerraMetadata, &descriptor))
	require.NotEmpty(t, descriptor.ModelMessages.InstructionsTemplate)
	return descriptor.ModelMessages.InstructionsTemplate
}

func TestGPT61TerraIdentityAndEffortCatalog(t *testing.T) {
	require.Contains(t, openai.DefaultModelIDs(), "gpt-6.1-terra")

	for _, effort := range []string{"none", "low", "medium", "high", "xhigh", "max"} {
		model := "openai/GPT-6.1-Terra-" + effort
		require.True(t, openai.IsGPT61TerraModelSpelling(model), model)
		require.Equal(t, "gpt-6.1-terra", normalizeCodexModel(model), model)
		require.Equal(t, "gpt-6.1-terra", normalizeKnownOpenAICodexModel(model), model)
		require.NoError(t, openai.ValidateGPT61ReasoningEffort(model, effort), model)
		require.NoError(t, validateGPT61TerraCompatRequest([]byte(`{"reasoning":{"effort":"`+effort+`"}}`), model), model)
	}

	for _, model := range []string{"gpt-6.1-terra", "openai/GPT-6.1-Terra-openai-compact", "openai/gpt_6.1_terra"} {
		require.True(t, openai.IsGPT61TerraModelSpelling(model), model)
		require.Equal(t, "gpt-6.1-terra", normalizeKnownOpenAICodexModel(model), model)
	}

	for _, model := range []string{"gpt-6.1-sol", "gpt-5.6-terra", "gpt-6.1-terra-pro", "gpt-6.1-terra-ultra", "gpt-6.1-terra-preview"} {
		require.False(t, openai.IsGPT61TerraModelSpelling(model), model)
	}

	descriptor := terraCodexDescriptor(t)
	require.Equal(t, "GPT-6.1 Terra", descriptor["display_name"])
	require.Equal(t, "low", descriptor["default_reasoning_level"])
	var efforts []string
	for _, level := range descriptor["supported_reasoning_levels"].([]any) {
		efforts = append(efforts, level.(map[string]any)["effort"].(string))
	}
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra"}, efforts)
	require.Equal(t, float64(500000), descriptor["context_window"])
	require.Equal(t, float64(872000), descriptor["max_context_window"])
}

func TestGPT61TerraBaseInstructionsOfficialTemplate(t *testing.T) {
	official := terraOfficialInstructions(t)
	for _, model := range []string{"gpt-6.1-terra", "openai/GPT-6.1-Terra-high", "gpt-6.1-terra-openai-compact"} {
		require.Equal(t, official, openai.CodexBaseInstructionsForModel(model), model)
	}
	require.NotEqual(t, openai.CodexBaseInstructionsForModel("gpt-5.5"), official)
}

func TestGPT61TerraRejectsMinimalEffort(t *testing.T) {
	require.True(t, openai.IsGPT61TerraModelSpelling("openai/GPT-6.1-Terra-minimal"))
	require.Equal(t, "gpt-6.1-terra", normalizeKnownOpenAICodexModel("gpt-6.1-terra-minimal"))

	var err error
	for _, body := range []string{
		`{"reasoning":{"effort":"minimal"}}`,
		`{"reasoning_effort":"MINIMAL"}`,
		`{"output_config":{"effort":"minimal"}}`,
		`{"model":"gpt-6.1-terra-minimal"}`,
	} {
		err = validateGPT61TerraCompatRequest([]byte(body), "gpt-6.1-terra")
		require.ErrorContains(t, err, "gpt-6.1-terra does not support reasoning effort", body)
	}
	for _, body := range []string{`{"model":"gpt-6.1-terra-none"}`, `{"thinking":{"type":"disabled"}}`, `{"reasoning":{"effort":"none"}}`} {
		require.NoError(t, validateGPT61TerraCompatRequest([]byte(body), "gpt-6.1-terra"), body)
	}

	// Non-Terra models are left alone even with a minimal suffix.
	require.NoError(t, validateGPT61TerraCompatRequest([]byte(`{"reasoning":{"effort":"minimal"}}`), "gpt-5.4"))

	_, err = apicompat.ChatCompletionsToResponses(&apicompat.ChatCompletionsRequest{Model: "gpt-6.1-terra", ReasoningEffort: "minimal"})
	require.ErrorContains(t, err, "gpt-6.1-terra does not support reasoning effort")

	_, err = apicompat.AnthropicToResponses(&apicompat.AnthropicRequest{
		Model:        "gpt-6.1-terra",
		OutputConfig: &apicompat.AnthropicOutputConfig{Effort: "minimal"},
	})
	require.ErrorContains(t, err, "gpt-6.1-terra does not support reasoning effort")
}

func TestGPT61TerraCompatPromptCacheKeyEnabled(t *testing.T) {
	for _, model := range []string{"gpt-6.1-terra", "openai/GPT-6.1-Terra-max", "gpt-6.1-terra-none"} {
		require.True(t, shouldAutoInjectPromptCacheKeyForCompat(model), model)
	}
	require.False(t, shouldAutoInjectPromptCacheKeyForCompat("gpt-6.1-terra-preview"))

	req := &apicompat.ChatCompletionsRequest{
		Model:    "gpt-6.1-terra",
		Messages: []apicompat.ChatMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	first := deriveCompatPromptCacheKey(req, "gpt-6.1-terra")
	require.NotEmpty(t, first)
	require.Equal(t, first, deriveCompatPromptCacheKey(req, "openai/GPT-6.1-Terra-high"))
	require.NotEqual(t, first, deriveCompatPromptCacheKey(req, "gpt-5.4"))
}

func TestGPT61TerraAPIKeyManifestFields(t *testing.T) {
	body := convertOpenAIModelListToCodexManifest([]byte(`{"object":"list","data":[{"id":"gpt-6.1-terra","owned_by":"openai"}]}`))
	var envelope struct {
		Models []map[string]any `json:"models"`
	}
	require.NoError(t, json.Unmarshal(body, &envelope))
	require.Len(t, envelope.Models, 1)

	m := envelope.Models[0]
	require.Equal(t, "gpt-6.1-terra", m["slug"])
	require.Equal(t, "GPT-6.1 Terra", m["display_name"])
	require.Equal(t, "low", m["default_reasoning_level"])
	require.Equal(t, true, m["use_responses_lite"])
	require.Equal(t, "code_mode_only", m["tool_mode"])
	require.EqualValues(t, 500000, m["context_window"])
	require.EqualValues(t, 872000, m["max_context_window"])

	var efforts []string
	for _, level := range m["supported_reasoning_levels"].([]any) {
		efforts = append(efforts, level.(map[string]any)["effort"].(string))
	}
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra"}, efforts)

	// Non-Terra entries keep the conservative fallback values instead of Terra's
	// published descriptor. T12b restored the complete upstream descriptor
	// contract, which always carries these (Terra-only) fields.
	plain := convertOpenAIModelListToCodexManifest([]byte(`{"object":"list","data":[{"id":"gpt-5.4","owned_by":"openai"}]}`))
	var plainEnvelope struct {
		Models []map[string]any `json:"models"`
	}
	require.NoError(t, json.Unmarshal(plain, &plainEnvelope))
	require.Len(t, plainEnvelope.Models, 1)
	require.Contains(t, plainEnvelope.Models[0], "context_window")
	require.EqualValues(t, 272000, plainEnvelope.Models[0]["context_window"])
	require.Contains(t, plainEnvelope.Models[0], "tool_mode")
	require.Nil(t, plainEnvelope.Models[0]["tool_mode"])
}

func newTerraValidationAccount(accountType, mappedModel string) *Account {
	return &Account{
		ID:          1,
		Platform:    PlatformOpenAI,
		Type:        accountType,
		Credentials: map[string]any{"model_mapping": map[string]any{"public": mappedModel}},
	}
}

func TestGPT61TerraEntryValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newContext := func() (*gin.Context, *httptest.ResponseRecorder) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
		return c, recorder
	}

	t.Run("chat raw entry rejects minimal", func(t *testing.T) {
		c, recorder := newContext()
		body := []byte(`{"model":"public","reasoning_effort":"minimal","messages":[{"role":"user","content":"hi"}]}`)
		_, err := (&OpenAIGatewayService{}).forwardAsRawChatCompletions(context.Background(), c, newTerraValidationAccount(AccountTypeAPIKey, "gpt-6.1-terra"), body, "")
		require.ErrorContains(t, err, "gpt-6.1-terra does not support reasoning effort")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})

	t.Run("chat responses entry rejects minimal model suffix", func(t *testing.T) {
		c, recorder := newContext()
		body := []byte(`{"model":"gpt-6.1-terra-minimal","messages":[{"role":"user","content":"hi"}]}`)
		_, err := (&OpenAIGatewayService{}).forwardAsChatCompletions(context.Background(), c, newTerraValidationAccount(AccountTypeOAuth, "gpt-6.1-terra"), body, "", "", false)
		require.ErrorContains(t, err, "gpt-6.1-terra does not support reasoning effort")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})

	t.Run("messages raw fallback rejects minimal effort", func(t *testing.T) {
		c, recorder := newContext()
		body := []byte(`{"model":"public","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"minimal"}}`)
		_, err := (&OpenAIGatewayService{}).forwardAnthropicViaRawChatCompletions(context.Background(), c, newTerraValidationAccount(AccountTypeAPIKey, "gpt-6.1-terra"), body, "")
		require.ErrorContains(t, err, "gpt-6.1-terra does not support reasoning effort")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})

	t.Run("anthropic messages entry rejects minimal effort", func(t *testing.T) {
		c, _ := newContext()
		body := []byte(`{"model":"public","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"minimal"}}`)
		_, err := (&OpenAIGatewayService{}).ForwardAsAnthropic(context.Background(), c, newTerraValidationAccount(AccountTypeOAuth, "gpt-6.1-terra"), body, "", "")
		require.ErrorContains(t, err, "gpt-6.1-terra does not support reasoning effort")
	})

	t.Run("responses chat fallback rejects minimal effort", func(t *testing.T) {
		c, recorder := newContext()
		body := []byte(`{"model":"public","input":"hi","reasoning_effort":"minimal"}`)
		_, err := (&OpenAIGatewayService{}).forwardResponsesViaRawChatCompletions(context.Background(), c, newTerraValidationAccount(AccountTypeAPIKey, "gpt-6.1-terra"), body)
		require.ErrorContains(t, err, "gpt-6.1-terra does not support reasoning effort")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})
}

func TestGPT61TerraAPIKeyKeepsLongContextPricing(t *testing.T) {
	pricing := &ModelPricing{
		InputPricePerToken:             1e-6,
		OutputPricePerToken:            2e-6,
		LongContextInputThreshold:      200000,
		LongContextInputMultiplier:     2,
		LongContextOutputMultiplier:    1.5,
		LongContextCacheReadMultiplier: 2,
	}
	billing := &BillingService{}
	tokens := UsageTokens{InputTokens: 300000, OutputTokens: 1000}

	require.True(t, billing.shouldApplySessionLongContextPricing(tokens, pricing))
	breakdown := billing.computeTokenBreakdown(pricing, tokens, 1, "", true)
	require.InDelta(t, 300000*1e-6*2, breakdown.InputCost, 1e-12)
	require.InDelta(t, 1000*2e-6*1.5, breakdown.OutputCost, 1e-12)

	// Below the threshold the same Terra pricing stays at the base rate.
	short := billing.computeTokenBreakdown(pricing, UsageTokens{InputTokens: 100000, OutputTokens: 1000}, 1, "", true)
	require.InDelta(t, 100000*1e-6, short.InputCost, 1e-12)
}
