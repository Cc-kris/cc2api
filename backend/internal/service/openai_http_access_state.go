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

// isOpenAIUpstreamAccessStateError recognizes provider-side credential state
// failures from explicit structured fields. Valid JSON is never scanned as a
// blob because it may contain echoed user input with the same words.
func isOpenAIUpstreamAccessStateError(upstreamMsg string, body []byte) bool {
	matchCode := func(value string) bool {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "deactivated_workspace" {
			return true
		}
		for _, subject := range []string{"workspace", "account", "organization", "org"} {
			for _, state := range []string{"deactivated", "disabled", "suspended"} {
				if value == subject+"_"+state || value == state+"_"+subject {
					return true
				}
			}
		}
		return false
	}
	matchMessage := func(value string) bool {
		value = strings.ToLower(strings.TrimSpace(value))
		for _, subject := range []string{"workspace", "account", "organization", "org"} {
			for _, state := range []string{"deactivated", "disabled", "suspended"} {
				if strings.Contains(value, subject+" is "+state) ||
					strings.Contains(value, subject+" has been "+state) ||
					strings.Contains(value, subject+" "+state) {
					return true
				}
			}
		}
		return false
	}

	if matchMessage(upstreamMsg) {
		return true
	}
	if len(body) == 0 {
		return false
	}
	if !gjson.ValidBytes(body) {
		return matchMessage(string(body)) || matchCode(string(body))
	}
	for _, path := range []string{"error.code", "response.error.code", "detail.code", "code"} {
		if matchCode(gjson.GetBytes(body, path).String()) {
			return true
		}
	}
	for _, path := range []string{"error.message", "response.error.message", "detail.message", "detail", "message"} {
		if matchMessage(gjson.GetBytes(body, path).String()) {
			return true
		}
	}
	return false
}

func isOpenAIAccountAccessState(account *Account, body []byte) bool {
	return account != nil && account.Platform == PlatformOpenAI && hasOpenAIHTTPAccessStateCode(body) &&
		!isUserContentRejectionBody(body) && !isOpenAIContextWindowErrorLocal("", body)
}

func isOpenAIStreamAccountAccessState(account *Account, body []byte) bool {
	return isOpenAIAccountAccessState(account, body) && streamSemanticFailure(body) == 0
}

// handleOpenAIHTTPAccessState handles HTTP error responses on the OpenAI
// Responses forwarding path, except for the separate team-owned 402 contract.
func (s *OpenAIGatewayService) handleOpenAIHTTPAccessState(ctx context.Context, c *gin.Context, account *Account, resp *http.Response, body []byte, passthrough bool) error {
	if !isOpenAIAccountAccessState(account, body) || IsOpenAITeamWorkspaceDeactivated(resp.StatusCode, body) {
		return nil
	}
	if openAIUnarySSEAlreadyCommitted(c) {
		return fmt.Errorf("upstream access-state failure after response commitment: %d", resp.StatusCode)
	}
	return s.newOpenAIAccountAccessStateFailover(ctx, c, account, resp.StatusCode, resp.Header.Get("x-request-id"), passthrough)
}

// Callers must verify the structured code and downstream commitment before
// applying account-wide state. Never persist or return the upstream free text.
func (s *OpenAIGatewayService) newOpenAIAccountAccessStateFailover(ctx context.Context, c *gin.Context, account *Account, status int, requestID string, passthrough bool) *UpstreamFailoverError {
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
		ProxyID:   opsUpstreamProxyID(account),
		ProxyName: opsUpstreamProxyName(account),
		Platform:  account.Platform, AccountID: account.ID, AccountName: account.Name,
		UpstreamStatusCode: status, UpstreamRequestID: requestID,
		Passthrough: passthrough, Kind: "failover", Message: openAIHTTPAccessStateMessage,
	})
	return &UpstreamFailoverError{
		StatusCode: status,
		Scope:      GatewayFailureScopeAccount, Reason: openAIHTTPAccessStateReason,
	}
}
