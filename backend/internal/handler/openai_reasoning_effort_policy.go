package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Only OpenAI itself supports the V07 effort values, not every provider
// that happens to share the OpenAI gateway protocol.
func openAIReasoningEffortPolicyForRequest(ctx context.Context, apiKey *service.APIKey) (string, []service.ReasoningEffortMapping, string, bool) {
	if effectiveGatewayGroupPlatform(ctx, apiKey) != service.PlatformOpenAI {
		return "", nil, "", false
	}
	group := apiKey.Group
	if group.MaxReasoningEffort == "" && len(group.ReasoningEffortMappings) == 0 {
		return "", nil, "", false
	}
	return group.MaxReasoningEffort, group.ReasoningEffortMappings, group.MaxReasoningEffortOverLimit, true
}

// applyOpenAIReasoningEffortPolicyForRequest applies the group policy to an
// inbound body. It returns the rewritten body, whether it changed, and an
// error when the group denies an over-limit explicit effort.
func applyOpenAIReasoningEffortPolicyForRequest(c *gin.Context, apiKey *service.APIKey, body []byte) ([]byte, bool, error) {
	ctx := context.Background()
	if c != nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	maxEffort, mappings, overLimit, ok := openAIReasoningEffortPolicyForRequest(ctx, apiKey)
	if !ok {
		return body, false, nil
	}
	capped, changed, err := service.ApplyOpenAIReasoningEffortPolicy(body, maxEffort, mappings, overLimit)
	if err != nil {
		return body, false, err
	}
	return capped, changed, nil
}

// respondOpenAIReasoningEffortPolicyError reports a deny-mode rejection. The
// request is rejected with HTTP 400, as the V07 acceptance matrix requires.
func respondOpenAIReasoningEffortPolicyError(c *gin.Context, err error, write func(*gin.Context, int, string, string)) {
	var overLimit *service.ReasoningEffortOverLimitError
	if !errors.As(err, &overLimit) {
		write(c, http.StatusInternalServerError, "api_error", "reasoning effort policy failed")
		return
	}
	service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalPolicyDenied)
	write(c, http.StatusBadRequest, "invalid_request_error", overLimit.Error())
}
