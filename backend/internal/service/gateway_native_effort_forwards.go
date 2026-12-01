package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// nativeMessagesReasoningEffort observes the final Anthropic request fields
// without adding an effort to the upstream body when only thinking is enabled.
func nativeMessagesReasoningEffort(req *apicompat.AnthropicRequest, model string) *string {
	if req.OutputConfig != nil {
		if effort := NormalizeClaudeOutputEffort(req.OutputConfig.Effort); effort != nil {
			return effort
		}
	}
	if req.Thinking == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(req.Thinking.Type)) {
	case "enabled", "adaptive":
	default:
		return nil
	}

	model = strings.ToLower(strings.TrimSpace(model))
	// DeepSeek supplies explicit effort; do not infer it from the thinking flag.
	if strings.HasPrefix(model, "deepseek-") {
		return nil
	}
	// Recognize the bare Kimi aliases for accounting only. The shared protocol
	// classifier also governs thinking-block filters, which this must not change.
	if model != "k3" && model != "k3-256k" && ResolveThinkingProtocol(model) != ThinkingProtocolPassbackRequired {
		return nil
	}
	effort := "high"
	return &effort
}

var glmEffortSeparators = strings.NewReplacer("-", "", "_", "", " ", "")

func normalizeGLMEffortToken(raw string) string {
	return glmEffortSeparators.Replace(strings.ToLower(strings.TrimSpace(raw)))
}

// glmChatEffort translates only the outbound wire effort. The Chat result's
// effort keeps the client's normalized value for existing accounting.
func glmChatEffort(raw string, is53 bool) string {
	switch normalizeGLMEffortToken(raw) {
	case "low":
		if is53 {
			return "low"
		}
		return "high"
	case "medium", "high":
		return "high"
	case "xhigh", "extrahigh", "max", "ultracode":
		return "max"
	default:
		return raw
	}
}

func isGLMFamilyModel(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "glm-")
}

func normalizeGLMChatRequestEffort(body []byte, model string) []byte {
	if !isGLMFamilyModel(model) {
		return body
	}
	path := "reasoning.effort"
	effort := gjson.GetBytes(body, path)
	if strings.TrimSpace(effort.String()) == "" {
		path = "reasoning_effort"
		effort = gjson.GetBytes(body, path)
	}
	if effort.Type != gjson.String {
		return body
	}
	if mapped := glmChatEffort(effort.Str, isGLM53Model(model)); mapped != effort.Str {
		if modified, err := sjson.SetBytes(body, path, mapped); err == nil {
			return modified
		}
	}
	return body
}
