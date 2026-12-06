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

// normalizeOpenAIParallelToolCallsWithoutTools drops an explicit
// parallel_tool_calls flag when the request carries no tools. Upstream rejects
// the combination even though it is semantically a no-op.
func normalizeOpenAIParallelToolCallsWithoutTools(body []byte) ([]byte, bool, error) {
	if len(body) == 0 || !gjson.GetBytes(body, "parallel_tool_calls").Exists() {
		return body, false, nil
	}
	tools := gjson.GetBytes(body, "tools")
	if tools.IsArray() && len(tools.Array()) > 0 {
		return body, false, nil
	}
	normalized, err := sjson.DeleteBytes(body, "parallel_tool_calls")
	if err != nil {
		return body, false, fmt.Errorf("normalize parallel_tool_calls without tools: %w", err)
	}
	return normalized, true, nil
}

// normalizeOpenAIAPIKeyStoreFalseReasoningReplay rewrites reasoning history
// that an API-key upstream rejects when it cannot store responses. The rewrite
// is limited to an explicit store=false (or a compact request that is known to
// use it) and leaves every other field, including previous_response_id,
// byte-identical.
func normalizeOpenAIAPIKeyStoreFalseReasoningReplay(body []byte, knownStoreFalse bool) ([]byte, bool, error) {
	if !knownStoreFalse && gjson.GetBytes(body, "store").Type != gjson.False {
		return body, false, nil
	}
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return body, false, nil
	}

	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return body, false, fmt.Errorf("normalize API-key store=false reasoning replay: %w", err)
	}
	items, ok := reqBody["input"].([]any)
	if !ok {
		return body, false, nil
	}
	filtered := make([]any, 0, len(items))
	changed := false
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			filtered = append(filtered, rawItem)
			continue
		}
		typ := strings.TrimSpace(firstNonEmptyString(item["type"]))
		id := strings.TrimSpace(firstNonEmptyString(item["id"]))
		switch typ {
		case "reasoning":
			encryptedContent, hasEncryptedContent := item["encrypted_content"].(string)
			if !hasEncryptedContent || strings.TrimSpace(encryptedContent) == "" {
				changed = true
				continue
			}
			if strings.HasPrefix(id, "rs_") {
				delete(item, "id")
				changed = true
			}
			if summary, ok := item["summary"]; !ok || summary == nil {
				item["summary"] = []any{}
				changed = true
			}
		case "item_reference":
			if strings.HasPrefix(id, "rs_") {
				changed = true
				continue
			}
		}
		if shouldStripOpenAIResponsesNonPairCallID(typ) {
			if _, hasCallID := item["call_id"]; hasCallID {
				delete(item, "call_id")
				changed = true
			}
		}
		filtered = append(filtered, item)
	}
	if !changed {
		return body, false, nil
	}
	reqBody["input"] = filtered
	normalized, err := marshalOpenAIUpstreamJSON(reqBody)
	if err != nil {
		return body, false, fmt.Errorf("serialize API-key store=false reasoning replay: %w", err)
	}
	return normalized, true, nil
}

// validateGPT61SolCompatRequest runs after model mapping, before conversion can
// discard unsupported explicit effort selections or disabled thinking.
func validateGPT61SolCompatRequest(body []byte, model string) error {
	if !openai.IsGPT61SolModelSpelling(model) {
		return nil
	}
	for _, path := range []string{"reasoning.effort", "reasoning_effort", "output_config.effort"} {
		if err := openai.ValidateGPT61SolReasoningEffort(model, gjson.GetBytes(body, path).String()); err != nil {
			return err
		}
	}
	if gjson.GetBytes(body, "thinking.type").String() == "disabled" {
		return openai.ValidateGPT61SolReasoningEffort(model, "none")
	}
	requestedModel := gjson.GetBytes(body, "model").String()
	for _, effort := range []string{"none", "minimal"} {
		if strings.HasSuffix(strings.ToLower(requestedModel), "-"+effort) {
			return openai.ValidateGPT61SolReasoningEffort(model, effort)
		}
	}
	return nil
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
