package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// This status describes the event for rule matching and Ops, not account health
// or retry policy. The surrounding HTTP response may still be 200.
func openAIResponseFailedRuleStatus(payload []byte, source gjson.Result, message string) int {
	if isOpenAIContextWindowErrorLocal(message, payload) {
		return http.StatusBadRequest
	}
	for _, path := range openAIStreamErrorStatusPaths {
		if status := int(gjson.GetBytes(payload, path).Int()); status >= 400 && status <= 599 {
			return status
		}
	}
	code := strings.ToLower(source.Get("code").String())
	kind := strings.ToLower(source.Get("type").String())
	text := code + " " + kind + " " + strings.ToLower(message)
	switch {
	case strings.Contains(text, "rate_limit"):
		return http.StatusTooManyRequests
	case strings.Contains(text, "authentication"), strings.Contains(text, "unauthorized"), strings.Contains(text, "invalid_api_key"):
		return http.StatusUnauthorized
	case strings.Contains(text, "permission"), strings.Contains(text, "forbidden"), strings.Contains(text, "access denied"):
		return http.StatusForbidden
	case strings.Contains(kind, "invalid_request"), strings.Contains(code, "invalid_request"):
		return http.StatusBadRequest
	case code == "server_is_overloaded", code == "slow_down":
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadGateway
	}
}

type openAIResponseFailedRuleMatch struct {
	status        int
	kind, message string
}

func matchOpenAIResponseFailedRule(c *gin.Context, account *Account, passthrough bool, requestID string, payload []byte) (openAIResponseFailedRuleMatch, bool) {
	if account == nil || getBoundErrorPassthroughService(c) == nil {
		return openAIResponseFailedRuleMatch{}, false
	}
	source := gjson.GetBytes(payload, "response.error")
	if !source.IsObject() {
		source = gjson.GetBytes(payload, "error")
	}
	message := extractOpenAISSEErrorMessage(payload)
	if message == "" {
		message = "Upstream response failed"
	}
	normalized := gin.H{"message": message}
	for _, key := range []string{"type", "code", "param"} {
		if value := strings.TrimSpace(source.Get(key).String()); value != "" {
			normalized[key] = sanitizeUpstreamErrorMessage(value)
		}
	}
	body, _ := json.Marshal(gin.H{"error": normalized})
	semanticStatus := openAIResponseFailedRuleStatus(payload, source, message)
	status, kind, clientMessage, matched := applyErrorPassthroughRule(c, account.Platform, semanticStatus, body, http.StatusBadGateway, "upstream_error", message)
	if !matched {
		return openAIResponseFailedRuleMatch{}, false
	}
	setOpsUpstreamError(c, semanticStatus, message, "")
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{Platform: account.Platform, AccountID: account.ID, AccountName: account.Name, ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account), UpstreamStatusCode: semanticStatus, UpstreamRequestID: requestID, Passthrough: passthrough, Kind: "http_error", Message: message})
	if clientMessage == "" {
		clientMessage = message
	}
	return openAIResponseFailedRuleMatch{status, kind, clientMessage}, true
}

func (m openAIResponseFailedRuleMatch) err() error {
	return fmt.Errorf("upstream response failed: %s", m.message)
}

func writeOpenAIResponseFailedRule(c *gin.Context, account *Account, passthrough bool, requestID string, payload []byte, write func(*gin.Context, int, string, string)) error {
	if c == nil || c.Writer == nil || c.Writer.Written() || IsResponseCommitted(c) {
		return nil
	}
	if match, ok := matchOpenAIResponseFailedRule(c, account, passthrough, requestID, payload); ok {
		MarkResponseCommitted(c)
		c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		write(c, match.status, match.kind, match.message)
		err := match.err()
		if isOpenAIContextWindowError("", payload) {
			return wrapOpenAIContextWindowError(err)
		}
		return err
	}
	return nil
}

// Compatibility streams that already sent output cannot change HTTP status.
// Emit a single mapped protocol error event instead of a second JSON reply.
func writeOpenAICompatResponseFailedRule(c *gin.Context, account *Account, requestID string, payload []byte, anthropic bool, write func(*gin.Context, int, string, string)) error {
	if !c.Writer.Written() {
		return writeOpenAIResponseFailedRule(c, account, false, requestID, payload, write)
	}
	if !isEventStreamResponse(c.Writer.Header()) || IsResponseCommitted(c) {
		return nil
	}
	match, ok := matchOpenAIResponseFailedRule(c, account, false, requestID, payload)
	if !ok {
		return nil
	}
	body := gin.H{"error": gin.H{"type": match.kind, "message": match.message}}
	if anthropic {
		body["type"] = "error"
		_, _ = fmt.Fprint(c.Writer, "event: error\n")
	}
	encoded, _ := json.Marshal(body)
	MarkResponseCommitted(c)
	if _, err := fmt.Fprintf(c.Writer, "data: %s\n\n", encoded); err == nil {
		c.Writer.Flush()
	}
	err := match.err()
	if isOpenAIContextWindowError("", payload) {
		return wrapOpenAIContextWindowError(err)
	}
	return err
}
