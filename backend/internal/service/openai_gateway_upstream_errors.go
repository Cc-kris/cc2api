package service

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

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
