package service

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// shouldPreserveOpenAIResponsesNoneReasoningEffort reports whether an explicit
// reasoning.effort=none is a real client choice rather than a catalog-only
// placeholder that compatibility normalization may remove.
func shouldPreserveOpenAIResponsesNoneReasoningEffort(account *Account) bool {
	if account == nil {
		return false
	}
	if account.IsOpenAIPassthroughEnabled() || account.IsOpenAIOAuthLike() {
		return true
	}
	if !account.IsOpenAIApiKey() {
		return false
	}
	// Match the endpoint the native Responses request builder actually uses,
	// including protocol-specific overrides of the legacy base_url.
	baseURL := account.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolResponses)
	if baseURL == "" {
		return true
	}
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	return err == nil && strings.EqualFold(strings.TrimSuffix(parsed.Hostname(), "."), "api.openai.com")
}

// filterOpenAIResponsesNoneReasoningEffortForAccount edits only catalog-only
// none values on custom native API-key upstreams, without re-encoding the body.
func filterOpenAIResponsesNoneReasoningEffortForAccount(account *Account, body []byte) ([]byte, bool, error) {
	if !account.IsOpenAIApiKey() || shouldPreserveOpenAIResponsesNoneReasoningEffort(account) {
		return body, false, nil
	}

	out := body
	changed := false
	for _, path := range []string{"reasoning.effort", "reasoning_effort"} {
		effort := gjson.GetBytes(out, path)
		if effort.Type != gjson.String || !strings.EqualFold(strings.TrimSpace(effort.String()), "none") {
			continue
		}
		// Leave malformed requests to the normal decoder rather than repairing
		// them as a side effect of deleting a field.
		if !changed && !gjson.ValidBytes(body) {
			return body, false, nil
		}
		next, err := sjson.DeleteBytes(out, path)
		if err != nil {
			return body, false, fmt.Errorf("strip %s none placeholder: %w", path, err)
		}
		out, changed = next, true
	}
	if changed {
		if reasoning := gjson.GetBytes(out, "reasoning"); reasoning.IsObject() && len(reasoning.Map()) == 0 {
			next, err := sjson.DeleteBytes(out, "reasoning")
			if err != nil {
				return body, false, fmt.Errorf("strip empty reasoning object: %w", err)
			}
			out = next
		}
	}
	return out, changed, nil
}

// validateGPT61TerraCompatRequest runs after model mapping, before conversion
// can discard an unsupported explicit effort selection or disabled thinking.
// GPT-6.1 Terra publishes none through max; minimal is not on its scale.
func validateGPT61TerraCompatRequest(body []byte, model string) error {
	if !openai.IsGPT61TerraModelSpelling(model) {
		return nil
	}
	for _, path := range []string{"reasoning.effort", "reasoning_effort", "output_config.effort"} {
		if err := openai.ValidateGPT61TerraReasoningEffort(model, gjson.GetBytes(body, path).String()); err != nil {
			return err
		}
	}
	if gjson.GetBytes(body, "thinking.type").String() == "disabled" {
		return openai.ValidateGPT61TerraReasoningEffort(model, "none")
	}
	requestedModel := gjson.GetBytes(body, "model").String()
	for _, effort := range []string{"none", "minimal"} {
		if strings.HasSuffix(strings.ToLower(requestedModel), "-"+effort) {
			return openai.ValidateGPT61TerraReasoningEffort(model, effort)
		}
	}
	return nil
}
