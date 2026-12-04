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

func solCodexDescriptor(t *testing.T) map[string]any {
	t.Helper()
	var descriptor map[string]any
	require.NoError(t, json.Unmarshal(openai.CodexGPT61SolMetadata, &descriptor))
	return descriptor
}

func TestGPT61SolIdentityAndEffortCatalog(t *testing.T) {
	require.Contains(t, openai.DefaultModelIDs(), "gpt-6.1-sol")

	for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
		model := "openai/GPT-6.1-Sol-" + effort
		require.True(t, openai.IsGPT61SolModelSpelling(model), model)
		require.Equal(t, "gpt-6.1-sol", normalizeCodexModel(model), model)
		require.Equal(t, "gpt-6.1-sol", normalizeKnownOpenAICodexModel(model), model)
		require.NoError(t, openai.ValidateGPT61SolReasoningEffort(model, effort), model)
		require.NoError(t, validateGPT61SolCompatRequest([]byte(`{"reasoning":{"effort":"`+effort+`"}}`), model), model)
	}

	for _, model := range []string{"gpt-6.1-sol", "openai/GPT-6.1-Sol-openai-compact", "openai/gpt_6.1_sol"} {
		require.True(t, openai.IsGPT61SolModelSpelling(model), model)
		require.Equal(t, "gpt-6.1-sol", normalizeKnownOpenAICodexModel(model), model)
	}

	for _, model := range []string{"gpt-6.1-terra", "gpt-5.6-sol", "gpt-6.1-sol-pro", "gpt-6.1-sol-ultra", "gpt-6.1-sol-preview"} {
		require.False(t, openai.IsGPT61SolModelSpelling(model), model)
	}

	descriptor := solCodexDescriptor(t)
	require.Equal(t, "GPT-6.1-Sol", descriptor["display_name"])
	require.Equal(t, "low", descriptor["default_reasoning_level"])
	var efforts []string
	for _, level := range descriptor["supported_reasoning_levels"].([]any) {
		efforts = append(efforts, level.(map[string]any)["effort"].(string))
	}
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra"}, efforts)
	require.Equal(t, float64(272000), descriptor["context_window"])
	require.Equal(t, float64(872000), descriptor["max_context_window"])
}

func TestGPT61SolRejectsDisabledReasoning(t *testing.T) {
	require.True(t, openai.IsGPT61SolModelSpelling("openai/GPT-6.1-Sol-minimal"))
	require.Equal(t, "gpt-6.1-sol", normalizeKnownOpenAICodexModel("gpt-6.1-sol-none"))

	var err error
	for _, body := range []string{
		`{"reasoning":{"effort":"minimal"}}`,
		`{"reasoning":{"effort":"none"}}`,
		`{"reasoning_effort":"MINIMAL"}`,
		`{"output_config":{"effort":"none"}}`,
		`{"model":"gpt-6.1-sol-minimal"}`,
		`{"thinking":{"type":"disabled"}}`,
	} {
		err = validateGPT61SolCompatRequest([]byte(body), "gpt-6.1-sol")
		require.ErrorContains(t, err, "gpt-6.1-sol does not support reasoning effort", body)
	}
	for _, body := range []string{`{"reasoning":{"effort":"low"}}`, `{"model":"gpt-6.1-sol-max"}`, ``} {
		require.NoError(t, validateGPT61SolCompatRequest([]byte(body), "gpt-6.1-sol"), body)
	}

	// Non-Sol models are left alone even with a minimal suffix.
	require.NoError(t, validateGPT61SolCompatRequest([]byte(`{"reasoning":{"effort":"minimal"}}`), "gpt-5.4"))
}

func TestGPT61SolCompatModelNormalization(t *testing.T) {
	require.Equal(t, "gpt-6.1-sol", NormalizeOpenAICompatRequestedModel("openai/GPT-6.1-Sol-high"))

	req := &apicompat.AnthropicRequest{Model: "gpt-6.1-sol-max"}
	applyOpenAICompatModelNormalization(req)
	require.Equal(t, "gpt-6.1-sol", req.Model)
	require.NotNil(t, req.OutputConfig)
	require.Equal(t, "max", req.OutputConfig.Effort)

	// The compact spelling is not an effort suffix; it is left for the later
	// normalizeCodexModel mapping instead of being split here.
	compact := &apicompat.AnthropicRequest{Model: "gpt-6.1-sol-openai-compact"}
	applyOpenAICompatModelNormalization(compact)
	require.Equal(t, "gpt-6.1-sol-openai-compact", compact.Model)
	require.Nil(t, compact.OutputConfig)

	explicit := &apicompat.AnthropicRequest{Model: "gpt-6.1-sol-high", OutputConfig: &apicompat.AnthropicOutputConfig{Effort: "low"}}
	applyOpenAICompatModelNormalization(explicit)
	require.Equal(t, "gpt-6.1-sol", explicit.Model)
	require.Equal(t, "low", explicit.OutputConfig.Effort)
}

func TestGPT61SolCompatPromptCacheKeyEnabled(t *testing.T) {
	for _, model := range []string{"gpt-6.1-sol", "openai/GPT-6.1-Sol-max", "gpt-6.1-sol-none"} {
		require.True(t, shouldAutoInjectPromptCacheKeyForCompat(model), model)
	}
	require.False(t, shouldAutoInjectPromptCacheKeyForCompat("gpt-6.1-sol-preview"))

	req := &apicompat.ChatCompletionsRequest{
		Model:    "gpt-6.1-sol",
		Messages: []apicompat.ChatMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	first := deriveCompatPromptCacheKey(req, "gpt-6.1-sol")
	require.NotEmpty(t, first)
	require.Equal(t, first, deriveCompatPromptCacheKey(req, "openai/GPT-6.1-Sol-high"))
	require.NotEqual(t, first, deriveCompatPromptCacheKey(req, "gpt-5.4"))
}

func newSolValidationAccount(accountType, mappedModel string) *Account {
	return &Account{
		ID:          1,
		Platform:    PlatformOpenAI,
		Type:        accountType,
		Credentials: map[string]any{"model_mapping": map[string]any{"public": mappedModel}},
	}
}

func TestGPT61SolEntryValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newContext := func() (*gin.Context, *httptest.ResponseRecorder) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(""))
		return c, recorder
	}

	t.Run("chat raw entry rejects none", func(t *testing.T) {
		c, recorder := newContext()
		body := []byte(`{"model":"public","reasoning_effort":"none","messages":[{"role":"user","content":"hi"}]}`)
		_, err := (&OpenAIGatewayService{}).forwardAsRawChatCompletions(context.Background(), c, newSolValidationAccount(AccountTypeAPIKey, "gpt-6.1-sol"), body, "")
		require.ErrorContains(t, err, "gpt-6.1-sol does not support reasoning effort")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})

	t.Run("chat responses entry rejects minimal model suffix", func(t *testing.T) {
		c, recorder := newContext()
		body := []byte(`{"model":"gpt-6.1-sol-minimal","messages":[{"role":"user","content":"hi"}]}`)
		_, err := (&OpenAIGatewayService{}).forwardAsChatCompletions(context.Background(), c, newSolValidationAccount(AccountTypeOAuth, "gpt-6.1-sol"), body, "", "", false)
		require.ErrorContains(t, err, "gpt-6.1-sol does not support reasoning effort")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})

	t.Run("chat raw entry rejects tools without Responses", func(t *testing.T) {
		c, recorder := newContext()
		body := []byte(`{"model":"public","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{}}}]}`)
		_, err := (&OpenAIGatewayService{}).forwardAsRawChatCompletions(context.Background(), c, newSolValidationAccount(AccountTypeAPIKey, "gpt-6.1-sol"), body, "")
		require.ErrorContains(t, err, "gpt-6.1-sol requires Responses for tool calls")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})

	t.Run("messages raw fallback rejects tools without Responses", func(t *testing.T) {
		c, recorder := newContext()
		body := []byte(`{"model":"public","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":{"type":"object"}}]}`)
		_, err := (&OpenAIGatewayService{}).forwardAnthropicViaRawChatCompletions(context.Background(), c, newSolValidationAccount(AccountTypeAPIKey, "gpt-6.1-sol"), body, "")
		require.ErrorContains(t, err, "gpt-6.1-sol requires Responses for tool calls")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})

	t.Run("anthropic messages entry rejects none effort", func(t *testing.T) {
		c, _ := newContext()
		body := []byte(`{"model":"public","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"none"}}`)
		_, err := (&OpenAIGatewayService{}).ForwardAsAnthropic(context.Background(), c, newSolValidationAccount(AccountTypeOAuth, "gpt-6.1-sol"), body, "", "")
		require.ErrorContains(t, err, "gpt-6.1-sol does not support reasoning effort")
	})

	t.Run("responses chat fallback rejects minimal effort", func(t *testing.T) {
		c, recorder := newContext()
		body := []byte(`{"model":"public","input":"hi","reasoning_effort":"minimal"}`)
		_, err := (&OpenAIGatewayService{}).forwardResponsesViaRawChatCompletions(context.Background(), c, newSolValidationAccount(AccountTypeAPIKey, "gpt-6.1-sol"), body)
		require.ErrorContains(t, err, "gpt-6.1-sol does not support reasoning effort")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})
}
