package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/tidwall/gjson"
)

const openAIUpstreamErrorBodyReadLimit int64 = 512 << 10

func marshalOpenAIUpstreamJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

func openAIUpstreamErrorBodyReadLimitForConfig(cfg *config.Config) int64 {
	limit := openAIUpstreamErrorBodyReadLimit
	if cfg != nil && cfg.Gateway.LogUpstreamErrorBody && cfg.Gateway.LogUpstreamErrorBodyMaxBytes > int(limit) {
		limit = int64(cfg.Gateway.LogUpstreamErrorBodyMaxBytes)
	}
	return limit
}

func (s *OpenAIGatewayService) readUpstreamErrorBody(resp *http.Response) []byte {
	body, _ := s.readUpstreamErrorBodyWithError(resp)
	return body
}

func (s *OpenAIGatewayService) readUpstreamErrorBodyWithError(resp *http.Response) ([]byte, error) {
	if resp == nil || resp.Body == nil {
		return nil, nil
	}
	var cfg *config.Config
	if s != nil {
		cfg = s.cfg
	}
	return io.ReadAll(io.LimitReader(resp.Body, openAIUpstreamErrorBodyReadLimitForConfig(cfg)))
}

func mapUpstreamStatus(status int) int {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status
	case http.StatusTooManyRequests:
		return http.StatusTooManyRequests
	default:
		return http.StatusBadGateway
	}
}

func normalizeUpstreamErrorCode(raw string) string {
	code := strings.ToLower(strings.TrimSpace(raw))
	if code == "" {
		return ""
	}
	return strings.ReplaceAll(code, "-", "_")
}

func isNumericStatusCode(code string) bool {
	if len(code) != 3 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

func isExplicitAuthErrorCode(normalizedCode string) bool {
	switch normalizedCode {
	case "invalid_api_key",
		"authentication_error",
		"invalid_auth",
		"unauthorized",
		"invalid_token",
		"expired_token",
		"expired_api_key",
		"token_invalidated",
		"token_revoked",
		"invalid_credentials",
		"account_deactivated",
		"permission_denied",
		"access_denied",
		"insufficient_quota",
		"billing_hard_limit_reached":
		return true
	default:
		return false
	}
}

func isExplicitModelNotFoundCode(normalizedCode string) bool {
	switch normalizedCode {
	case "model_not_found",
		"unknown_model",
		"model_not_supported",
		"unsupported_model",
		"invalid_model",
		"model_does_not_exist",
		"no_such_model":
		return true
	default:
		return false
	}
}

func isOpenAICompatibleModelNotFound400(respBody []byte) bool {
	return isOpenAICompatibleModelNotFoundBody(respBody)
}

func isOpenAICompatibleModelNotFoundBody(respBody []byte) bool {
	code := normalizeUpstreamErrorCode(extractUpstreamErrorCode(respBody))
	errType := normalizeUpstreamErrorCode(gjson.GetBytes(respBody, "error.type").String())
	// 真正的认证错误码保持最高优先级，避免把认证失败误判为模型不存在。
	if isExplicitAuthErrorCode(code) {
		return false
	}
	if isExplicitModelNotFoundCode(code) {
		return true
	}
	if code != "" && !isNumericStatusCode(code) {
		return false
	}
	if isExplicitAuthErrorCode(errType) {
		return false
	}

	rawMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
	if rawMsg == "" && !json.Valid(respBody) {
		rawMsg = strings.TrimSpace(string(respBody))
	}
	if rawMsg == "" {
		return false
	}
	msg := strings.ToLower(rawMsg)
	return strings.Contains(msg, "unknown provider for model") ||
		matchesUpstreamModelNotFoundMessage(rawMsg)
}

const (
	// OpenAIRequestBodyTooLargeClientMessage is returned when all OpenAI
	// accounts reject the request with an account-specific HTTP 413 body-size
	// limit. It never leaks upstream/proxy HTML or provider-internal details.
	OpenAIRequestBodyTooLargeClientMessage = "Request payload is too large"
	openAIRequestBodyTooLargeReason        = GatewayFailureReason("openai_request_body_too_large")
	openAIRequestScopedRetryMaxDelay       = 8 * time.Second
)

// IsOpenAIRequestBodyTooLarge reports whether the failover error represents an
// account-specific HTTP 413 request body limit rejection.
func (e *UpstreamFailoverError) IsOpenAIRequestBodyTooLarge() bool {
	return e != nil && e.Reason == openAIRequestBodyTooLargeReason
}

// openAIContextWindowError wraps deterministic upstream context-window
// rejections (HTTP or SSE) so callers can recognize them via
// IsOpenAIContextWindowRejection and keep scheduler account health neutral.
type openAIContextWindowError struct {
	cause error
}

func (e *openAIContextWindowError) Error() string {
	if e == nil || e.cause == nil {
		return "upstream context window exceeded"
	}
	return e.cause.Error()
}

func (e *openAIContextWindowError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func wrapOpenAIContextWindowError(err error) error {
	if err == nil {
		return nil
	}
	var existing *openAIContextWindowError
	if errors.As(err, &existing) {
		return err
	}
	return &openAIContextWindowError{cause: err}
}

// IsOpenAIContextWindowRejection reports whether err represents a deterministic
// upstream context-window rejection (HTTP or SSE) caused by the caller's prompt
// rather than account health.
func IsOpenAIContextWindowRejection(err error) bool {
	var target *openAIContextWindowError
	return errors.As(err, &target) && target != nil
}

// isOpenAIContextWindowError reports whether an upstream error deterministically
// indicates the request exceeded the model's context/token window. Such errors
// depend on the caller's prompt, not account health, and must never trigger
// failover or account degradation.
func isOpenAIContextWindowError(upstreamMsg string, upstreamBody []byte) bool {
	for _, path := range []string{
		"error.code",
		"response.error.code",
		"code",
		"error.type",
		"response.error.type",
	} {
		code := normalizeUpstreamErrorCode(gjson.GetBytes(upstreamBody, path).String())
		switch code {
		case "context_length_exceeded", "context_too_large", "max_tokens_exceeded":
			return true
		}
	}

	candidates := []string{
		upstreamMsg,
		gjson.GetBytes(upstreamBody, "error.message").String(),
		gjson.GetBytes(upstreamBody, "response.error.message").String(),
		gjson.GetBytes(upstreamBody, "message").String(),
	}
	if len(upstreamBody) > 0 && !gjson.ValidBytes(upstreamBody) {
		candidates = append(candidates, string(upstreamBody))
	}
	for _, candidate := range candidates {
		if isOpenAIContextWindowErrorText(candidate) {
			return true
		}
	}
	return false
}

func isOpenAIContextWindowErrorText(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "context_length_exceeded") ||
		strings.Contains(lower, "context_too_large") ||
		strings.Contains(lower, "maximum context length") ||
		strings.Contains(lower, "max context length") ||
		strings.Contains(lower, "input exceeds the context window") ||
		strings.Contains(lower, "exceeds the context window") ||
		strings.Contains(lower, "prompt is too long") {
		return true
	}
	hasOverflowVerb := strings.Contains(lower, "exceed") ||
		strings.Contains(lower, "too large") ||
		strings.Contains(lower, "too long") ||
		strings.Contains(lower, "limit")
	if hasOverflowVerb && (strings.Contains(lower, "context window") || strings.Contains(lower, "context length")) {
		return true
	}
	if strings.Contains(lower, "token limit") && strings.Contains(lower, "context") &&
		(strings.Contains(lower, "exceed") || strings.Contains(lower, "too large") || strings.Contains(lower, "too long")) {
		return true
	}
	return false
}

// isOpenAIRequestBodyTooLargeError identifies HTTP 413 body-size rejections
// (e.g. account-specific upstream/gateway proxy limits) while explicitly
// excluding deterministic model context-window errors.
func isOpenAIRequestBodyTooLargeError(statusCode int, upstreamMsg string, upstreamBody []byte) bool {
	if statusCode != http.StatusRequestEntityTooLarge {
		return false
	}
	return !isOpenAIContextWindowError(upstreamMsg, upstreamBody)
}

func isOpenAIRequestScopedCapacityShed(upstreamMsg string, upstreamBody []byte) bool {
	if len(upstreamBody) > 0 && gjson.ValidBytes(upstreamBody) {
		return isOpenAIUpstreamCapacityShedEvent(upstreamBody)
	}
	return isOpenAICapacityShedMessage(upstreamMsg) ||
		isOpenAICapacityShedMessage(string(upstreamBody))
}

func openAIRequestScopedRetryDelay(responseHeaders http.Header, responseBody []byte) time.Duration {
	type retryAfterValue struct {
		raw          string
		milliseconds bool
	}
	var values []retryAfterValue
	if responseHeaders != nil {
		values = append(values,
			retryAfterValue{raw: responseHeaders.Get("Retry-After")},
			retryAfterValue{raw: responseHeaders.Get("Retry-After-Ms"), milliseconds: true},
		)
	}
	if len(responseBody) > 0 && gjson.ValidBytes(responseBody) {
		values = append(values,
			retryAfterValue{raw: gjson.GetBytes(responseBody, "error.headers.retry-after").String()},
			retryAfterValue{raw: gjson.GetBytes(responseBody, "response.error.headers.retry-after").String()},
			retryAfterValue{raw: gjson.GetBytes(responseBody, "error.headers.retry-after-ms").String(), milliseconds: true},
			retryAfterValue{raw: gjson.GetBytes(responseBody, "response.error.headers.retry-after-ms").String(), milliseconds: true},
		)
	}
	now := time.Now()
	for _, value := range values {
		raw := strings.TrimSpace(value.raw)
		if raw == "" {
			continue
		}
		var delay time.Duration
		if parsed, err := strconv.ParseFloat(raw, 64); err == nil {
			if parsed <= 0 {
				continue
			}
			if value.milliseconds {
				delay = time.Duration(parsed * float64(time.Millisecond))
			} else {
				delay = time.Duration(parsed * float64(time.Second))
			}
		} else if !value.milliseconds {
			if retryAt, err := http.ParseTime(raw); err == nil {
				delay = retryAt.Sub(now)
			}
		}
		if delay <= 0 {
			continue
		}
		if delay > openAIRequestScopedRetryMaxDelay {
			delay = openAIRequestScopedRetryMaxDelay
		}
		return delay
	}
	return 0
}
