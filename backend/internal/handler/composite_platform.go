package handler

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Bind after routing so Messages can apply the policy after protocol conversion.
func withOpenAIReasoningEffortPolicyForRequest(ctx context.Context, apiKey *service.APIKey) context.Context {
	maxEffort, mappings, overLimit, ok := openAIReasoningEffortPolicyForRequest(ctx, apiKey)
	if !ok {
		return ctx
	}
	return service.WithOpenAIReasoningEffortPolicy(ctx, maxEffort, mappings, overLimit)
}

// compositeRequestedPublicModel returns the alias that must remain visible in
// usage_logs while ordinary groups keep the historical empty-field behavior.
func compositeRequestedPublicModel(apiKey *service.APIKey, requestedModel string) string {
	if apiKey == nil || apiKey.Group == nil || apiKey.Group.Platform != service.PlatformComposite {
		return ""
	}
	return requestedModel
}
