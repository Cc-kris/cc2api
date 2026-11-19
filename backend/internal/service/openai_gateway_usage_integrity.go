package service

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	GrokMissingUsageReason  GatewayFailureReason = "grok_missing_usage"
	GrokMissingUsageMessage                      = "Grok upstream returned a successful chat completion without billable usage"
)

func hasBillableGrokChatUsage(usage OpenAIUsage) bool {
	return usage.InputTokens > 0 || usage.OutputTokens > 0 ||
		usage.CacheCreationInputTokens > 0 || usage.CacheReadInputTokens > 0
}

func requiresBillableGrokChatUsage(account *Account, models ...string) bool {
	if account != nil && account.IsGrok() {
		return true
	}
	for _, model := range models {
		if i := strings.LastIndexByte(model, '/'); i >= 0 {
			model = model[i+1:]
		}
		model = strings.ToLower(strings.TrimSpace(model))
		if model == "grok" || strings.HasPrefix(model, "grok-") {
			return true
		}
	}
	return false
}

// A role, finish, or detail-only usage frame is not a reason to commit a
// Grok stream. Real content still streams live; an explicit error also passes.
func canReleaseChatPrelude(detector *openAIChatSilentRefusalDetector, requireUsage bool, usage OpenAIUsage) bool {
	if !requireUsage || hasBillableGrokChatUsage(usage) {
		return detector.ShouldReleaseClientOutput()
	}
	return detector.sawContent || detector.sawToolCall || detector.sawFunctionCall || detector.sawReasoning || detector.sawError
}

func newGrokMissingUsageFailoverError(c *gin.Context, account *Account, requestID string) *UpstreamFailoverError {
	setOpsUpstreamError(c, http.StatusBadGateway, GrokMissingUsageMessage, "")
	event := OpsUpstreamErrorEvent{
		Platform: PlatformGrok, UpstreamStatusCode: http.StatusBadGateway,
		UpstreamRequestID: requestID, Kind: "failover", Message: GrokMissingUsageMessage,
	}
	if account != nil {
		event.Platform, event.AccountID, event.AccountName = account.Platform, account.ID, account.Name
	}
	appendOpsUpstreamError(c, event)
	return &UpstreamFailoverError{
		StatusCode: http.StatusBadGateway, Reason: GrokMissingUsageReason,
		ClientMessage: GrokMissingUsageMessage, SameAccountRetryBudgetExhausted: true,
	}
}
