package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	openAIHTTPAccessStateReason  GatewayFailureReason = "openai_access_state"
	openAIHTTPAccessStateMessage                      = "OpenAI upstream account or workspace is unavailable"
)

func hasOpenAIHTTPAccessStateCode(body []byte) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	for _, path := range [...]string{"error.code", "response.error.code", "detail.code", "code"} {
		code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, path).String()))
		for _, subject := range [...]string{"workspace", "account", "organization", "org"} {
			for _, state := range [...]string{"deactivated", "disabled", "suspended"} {
				if code == subject+"_"+state || code == state+"_"+subject {
					return true
				}
			}
		}
	}
	return false
}

// handleOpenAIHTTPAccessState handles only HTTP error responses on the OpenAI
// Responses forwarding path. In-stream terminals and the team-owned 402 path
// have separate contracts. Upstream free text is never persisted here.
func (s *OpenAIGatewayService) handleOpenAIHTTPAccessState(ctx context.Context, c *gin.Context, account *Account, resp *http.Response, body []byte, passthrough bool) error {
	if account.Platform != PlatformOpenAI || !hasOpenAIHTTPAccessStateCode(body) ||
		IsOpenAITeamWorkspaceDeactivated(resp.StatusCode, body) || isUserContentRejectionBody(body) ||
		isOpenAIContextWindowErrorLocal("", body) {
		return nil
	}
	if openAIUnarySSEAlreadyCommitted(c) {
		return fmt.Errorf("upstream access-state failure after response commitment: %d", resp.StatusCode)
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	limit := s.rateLimitService
	if limit == nil || limit.accountRepo == nil || limit.runtimeBlocker != s {
		s.BlockAccountScheduling(account, time.Time{}, string(openAIHTTPAccessStateReason))
	}
	if limit != nil && limit.accountRepo != nil {
		limit.handleAuthError(stateCtx, account, openAIHTTPAccessStateMessage)
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
		UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: resp.Header.Get("x-request-id"),
		Passthrough: passthrough, Kind: "failover", Message: openAIHTTPAccessStateMessage,
	})
	return &UpstreamFailoverError{
		StatusCode: resp.StatusCode,
		Scope:      GatewayFailureScopeAccount, Reason: openAIHTTPAccessStateReason,
	}
}
