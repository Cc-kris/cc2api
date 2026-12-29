package service

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type openAICompactFallbackSignal struct {
	payload []byte
	message string
}

func (e *openAICompactFallbackSignal) Error() string {
	if e == nil || strings.TrimSpace(e.message) == "" {
		return "upstream compact request failed"
	}
	return e.message
}

func asOpenAICompactFallbackSignal(err error) (*openAICompactFallbackSignal, bool) {
	var signal *openAICompactFallbackSignal
	ok := errors.As(err, &signal)
	return signal, ok && signal != nil
}

func isExplicitOpenAICompactContext(c *gin.Context) bool {
	return isOpenAIResponsesCompactPath(c) || isOpenAINativeCompactionV2(c)
}

func newOpenAICompactFallbackSignal(c *gin.Context, payload []byte, message string) error {
	if !isExplicitOpenAICompactContext(c) || !isOpenAICompactModelFailure(http.StatusBadRequest, payload) {
		return nil
	}
	return &openAICompactFallbackSignal{
		payload: append([]byte(nil), payload...),
		message: sanitizeUpstreamErrorMessage(strings.TrimSpace(message)),
	}
}

func isExplicitOpenAICompactRequest(c *gin.Context, body []byte) bool {
	return isOpenAIResponsesCompactPath(c) || HasCompactionTriggerInInput(body)
}

// compactFallbackTarget uses only an explicit mapping on this OpenAI account.
func compactFallbackTarget(c *gin.Context, account *Account, requestedModel string, body []byte, alreadyRetried bool) string {
	return compactFallbackTargetWithDefault(c, account, requestedModel, body, alreadyRetried, "")
}

func (s *OpenAIGatewayService) resolveOpenAICompactFallbackTarget(c *gin.Context, account *Account, requestedModel string, body []byte, alreadyRetried bool) string {
	defaultFallback := ""
	if s != nil && s.cfg != nil {
		defaultFallback = strings.TrimSpace(s.cfg.Gateway.OpenAICompactModel)
	}
	return compactFallbackTargetWithDefault(c, account, requestedModel, body, alreadyRetried, defaultFallback)
}

func compactFallbackTargetWithDefault(c *gin.Context, account *Account, requestedModel string, body []byte, alreadyRetried bool, defaultFallback string) string {
	if alreadyRetried || account == nil || !account.IsOpenAI() || c == nil || c.Writer == nil ||
		c.Writer.Written() || IsResponseCommitted(c) || !isExplicitOpenAICompactRequest(c, body) {
		return ""
	}
	current := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if current == "" {
		return ""
	}
	candidate := ""
	if mapped, matched := account.ResolveCompactMappedModel(strings.TrimSpace(requestedModel)); matched {
		candidate = strings.TrimSpace(mapped)
	} else if defaultFallback = strings.TrimSpace(defaultFallback); defaultFallback != "" {
		candidate = strings.TrimSpace(resolveOpenAIAccountUpstreamModelForRequest(account, defaultFallback, false))
	}
	if candidate == "" || strings.EqualFold(candidate, current) ||
		isRetiredOpenAISubscriptionModel(account, candidate) || isOpenAIImageGenerationModel(candidate) {
		return ""
	}
	return candidate
}

func isOpenAIContextWindowErrorLocal(message string, body []byte) bool {
	return isOpenAIContextWindowError(message, body)
}

func isOpenAICompactModelFailure(statusCode int, body []byte) bool {
	// Do not scan the raw body (which may echo the request), or treat auth,
	// rate-limit or server errors as evidence that this model is unsuitable.
	if (statusCode != http.StatusBadRequest && statusCode != http.StatusNotFound) || !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.ParseBytes(body)
	failure := root.Get("response.error")
	if !failure.Exists() || failure.Type == gjson.Null {
		failure = root.Get("error")
	}
	if !failure.Exists() || failure.Type == gjson.Null {
		// Responses SSE can carry a bare, typed error with no envelope.
		if root.Get("type").String() == "error" {
			failure = root
		} else {
			return root.Get("response.status").String() == "failed" || root.Get("status").String() == "failed"
		}
	}
	if !failure.IsObject() {
		return false
	}
	// A positive code or type is stronger evidence than free-form text. For
	// an unknown specific failure, preserve it rather than retrying on a phrase.
	for _, field := range []string{"code", "type"} {
		switch strings.ToLower(strings.TrimSpace(failure.Get(field).String())) {
		case "context_length_exceeded", "context_too_large", "model_not_found", "model_not_available", "unsupported_model", "invalid_model":
			return true
		case "", "null", "invalid_request_error", "bad_request", "error":
		default:
			return false
		}
	}
	message := strings.ToLower(strings.TrimSpace(failure.Get("message").String()))
	modelSubject := strings.HasPrefix(message, "the model ") || strings.HasPrefix(message, "the requested model ") ||
		strings.HasPrefix(message, "model ") || strings.HasPrefix(message, "unsupported model")
	return (modelSubject && isExplicitOpenAIModelAvailabilityMessage(message)) ||
		strings.HasPrefix(message, "this model's maximum context length is ") ||
		strings.HasPrefix(message, "the input exceeds the context window") ||
		strings.HasPrefix(message, "input exceeds the context window")
}

func isExplicitOpenAIModelAvailabilityMessage(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return false
	}
	for _, phrase := range []string{
		"model not found",
		"model does not exist",
		"model is unavailable",
		"model is not available",
		"model is unsupported",
		"model is not supported",
		"unsupported model",
	} {
		if strings.Contains(value, phrase) {
			return true
		}
	}
	// OpenAI commonly identifies the missing model between the word "model"
	// and the terminal availability phrase, for example: "The model `x` does
	// not exist". Requiring the message to start with the model subject avoids
	// treating unrelated feature errors such as "model output is not supported"
	// as a signal to change models.
	if strings.HasPrefix(value, "the model ") || strings.HasPrefix(value, "model ") {
		return strings.Contains(value, " does not exist") ||
			strings.Contains(value, " was not found") ||
			strings.Contains(value, " is unavailable") ||
			strings.Contains(value, " is not available")
	}
	return false
}

// prepareOpenAICompactFallbackRetry changes just the wire model, leaving route,
// negotiation and billing state alone. Never route to a target that would alter
// the outcome of the existing channel restrictions or service-tier policy.
func (s *OpenAIGatewayService) prepareOpenAICompactFallbackRetry(
	ctx context.Context, c *gin.Context, account *Account, requestedModel string,
	body []byte, status int, payload []byte, retried bool,
) ([]byte, string) {
	if ctx.Err() != nil || retried || !isExplicitOpenAICompactRequest(c, body) || !isOpenAICompactModelFailure(status, payload) {
		return nil, ""
	}
	model := s.resolveOpenAICompactFallbackTarget(c, account, requestedModel, body, retried)
	if model == "" {
		return nil, ""
	}
	if key := getAPIKeyFromContext(c); key != nil && s.needsUpstreamChannelRestrictionCheck(ctx, key.GroupID) &&
		s.channelService.IsModelRestricted(ctx, *key.GroupID, model) {
		return nil, ""
	}
	retryBody, err := sjson.SetBytes(body, "model", model)
	if err != nil {
		return nil, ""
	}
	if allowed, err := s.applyOpenAIFastPolicyToBody(ctx, account, model, retryBody); err != nil || !bytes.Equal(allowed, retryBody) {
		return nil, ""
	}
	if ctx.Err() != nil || c.Writer.Written() || IsResponseCommitted(c) {
		return nil, ""
	}
	return retryBody, model
}

func recordOpenAICompactFallbackRetry(c *gin.Context, account *Account, resp *http.Response, status int, model string, passthrough bool) {
	// Upstream diagnostics may echo input or credentials. Keep only attempt
	// metadata, not the body, error message or request fields.
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: status,
		UpstreamRequestID:  resp.Header.Get("x-request-id"),
		Passthrough:        passthrough,
		Kind:               "retry",
		Reason:             "compact_model_fallback",
	})
	c.Set("ops_upstream_model", model)
	beginUpstreamResponseModelObservation(c)
}

// Recheck immediately before Do: the client may have disconnected or the
// Compact keepalive may have committed while the request was being rebuilt.
func checkOpenAICompactReplay(ctx context.Context, c *gin.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.Writer.Written() && !IsResponseCommitted(c) {
		return nil
	}
	if !openAIUnarySSEAlreadyCommitted(c) && StopOpenAICompactSSEKeepaliveCommitted(c) {
		writeOpenAICompactSSEFailureMessage(c, http.StatusBadGateway, "upstream_error", "Upstream compact request failed")
	}
	return errors.New("cannot retry OpenAI Compact after response commitment")
}

// An exhausted/rejected fallback is a terminal protocol error, not permission
// to replay on a different account or to write a second response.
func (s *OpenAIGatewayService) finishOpenAICompactFallbackSignal(c *gin.Context, resp *http.Response, signal *openAICompactFallbackSignal) error {
	const message = "Upstream compact request failed"
	if openAIUnarySSEAlreadyCommitted(c) {
		return errors.New(message)
	}
	if StopOpenAICompactSSEKeepaliveCommitted(c) {
		writeOpenAICompactSSEFailureMessage(c, http.StatusBadGateway, "upstream_error", message)
		return errors.New(message)
	}
	code, clientMessage := openAICompactClientFailure(signal.payload)
	if code == "" {
		return s.writeOpenAINonStreamingProtocolError(resp, c, message)
	}
	// The upstream body is SSE, but this is a new JSON representation. Keep
	// only the allowed correlation header, not entity headers or error data.
	if requestID := responseheaders.FilterHeaders(resp.Header, s.responseHeaderFilter).Get("X-Request-Id"); requestID != "" {
		c.Writer.Header().Set("X-Request-Id", requestID)
	}
	setOpsUpstreamError(c, http.StatusBadRequest, clientMessage, "")
	writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{"error": gin.H{
		"type": openAIUpstreamClientErrorFallbackType, "code": code, "message": clientMessage,
	}})
	err := errors.New(clientMessage)
	if code == "context_length_exceeded" || isOpenAIContextWindowError(clientMessage, signal.payload) {
		return wrapOpenAIContextWindowError(err)
	}
	return err
}

// Use only recognized structured reasons. Do not echo upstream messages, params,
// or response metadata, which can contain the caller's input or credentials.
func openAICompactClientFailure(payload []byte) (string, string) {
	root := gjson.ParseBytes(payload)
	failure := root.Get("response.error")
	if !failure.Exists() || failure.Type == gjson.Null {
		failure = root.Get("error")
		if (!failure.Exists() || failure.Type == gjson.Null) && root.Get("type").Str == "error" {
			failure = root
		}
	}
	code := strings.ToLower(strings.TrimSpace(failure.Get("code").Str))
	switch code {
	case "context_length_exceeded":
		return code, "The input exceeds the context window"
	case "model_not_found", "model_not_available", "unsupported_model", "invalid_model":
		return code, "The requested model is unavailable for compaction"
	default:
		return "", ""
	}
}
