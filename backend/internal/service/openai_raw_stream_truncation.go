package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// openAIRawStreamTruncatedUpstreamMessage 是 raw CC 直转路径上游截断的 ops 消息。
const openAIRawStreamTruncatedUpstreamMessage = "Upstream Chat Completions stream ended before any terminal chunk"

// openAIRawStreamTerminalState 记录 raw Chat Completions SSE 流是否收到过
// 终止信号（[DONE] / usage object / 非空 finish_reason）。
type openAIRawStreamTerminalState struct {
	// sawDataLine 表示上游至少发过一行 `data:`，即响应确实是 SSE 语义流。
	sawDataLine bool
	// sawNonSSEContent 表示上游发过非空、非 SSE 注释/控制字段的原始载荷（如裸 JSON 透传），
	// 独立于 clientOutputStarted 追踪，避免在 silent-refusal detector 缓冲期间误判为截断 SSE。
	sawNonSSEContent  bool
	sawDone           bool
	sawUsage          bool
	sawFinishReason   bool
	validFinishReason string
	sawInvalidOrError bool
}

func isValidOpenAIChatCompletionFinishReason(raw string) (string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	switch normalized {
	case "stop", "length", "tool_calls", "function_call", "content_filter":
		return normalized, true
	default:
		return "", false
	}
}

func isOpenAIChatSSEErrorEventLine(trimmedLine string) bool {
	lower := strings.ToLower(strings.TrimSpace(trimmedLine))
	if !strings.HasPrefix(lower, "event:") {
		return false
	}
	eventName := strings.TrimSpace(strings.TrimPrefix(lower, "event:"))
	switch eventName {
	case "error", "response.failed", "response.incomplete", "response.cancelled":
		return true
	default:
		return false
	}
}

func isOpenAIChatSSEErrorPayload(payload string) bool {
	if !gjson.Valid(payload) {
		return false
	}
	if errField := gjson.Get(payload, "error"); errField.Exists() && errField.Type != gjson.Null {
		switch errField.Type {
		case gjson.False:
			// Explicit false is not an error signal.
		case gjson.String:
			if strings.TrimSpace(errField.String()) != "" {
				return true
			}
		default:
			return true
		}
	}
	if strings.EqualFold(strings.TrimSpace(gjson.Get(payload, "object").String()), "error") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(gjson.Get(payload, "type").String())) {
	case "error", "response.failed", "response.incomplete", "response.cancelled":
		return true
	}
	return false
}

// ObserveDataLine 从单行 SSE `data:` 载荷中提取终止信号。payload 需已 TrimSpace。
func (t *openAIRawStreamTerminalState) ObserveDataLine(payload string) {
	if t == nil {
		return
	}
	t.sawDataLine = true
	if payload == "[DONE]" {
		t.sawDone = true
		return
	}
	if !gjson.Valid(payload) {
		return
	}
	if isOpenAIChatSSEErrorPayload(payload) {
		t.sawInvalidOrError = true
	}
	if usage := gjson.Get(payload, "usage"); usage.Exists() && usage.IsObject() {
		t.sawUsage = true
	}
	for _, choice := range gjson.Get(payload, "choices").Array() {
		// 仅接受非空字符串类型的 finish_reason 作为终止信号；null/空串不终止，
		// 非字符串或非合法完结原因标记为 invalid/error，防止后续 [DONE] 掩盖失败。
		finishReason := choice.Get("finish_reason")
		if !finishReason.Exists() || finishReason.Type == gjson.Null {
			continue
		}
		if finishReason.Type != gjson.String {
			t.sawInvalidOrError = true
			continue
		}
		trimmed := strings.TrimSpace(finishReason.String())
		if trimmed == "" {
			continue
		}
		t.sawFinishReason = true
		if valid, ok := isValidOpenAIChatCompletionFinishReason(trimmed); ok {
			t.validFinishReason = valid
		} else {
			t.sawInvalidOrError = true
		}
	}
}

// ObserveNonDataLine 记录非 `data:` 行，区分裸 JSON 透传与空响应/纯注释或纯控制字段 SSE。
func (t *openAIRawStreamTerminalState) ObserveNonDataLine(line string) {
	if t == nil {
		return
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, ":") {
		return
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "event:") {
		if isOpenAIChatSSEErrorEventLine(lower) {
			t.sawInvalidOrError = true
		}
		return
	}
	if strings.HasPrefix(lower, "id:") || strings.HasPrefix(lower, "retry:") {
		return
	}
	t.sawNonSSEContent = true
}

// Terminated 表示上游给出过终止信号。
func (t *openAIRawStreamTerminalState) Terminated() bool {
	return t != nil && (t.sawDone || t.sawUsage || t.sawFinishReason)
}

// TerminalEvent returns the positive validated completion marker observed in
// the raw Chat Completions SSE stream ([DONE] or a validated completion
// finish_reason), or "" when no validated completion was seen or an explicit
// error/invalid finish_reason was observed.
func (t *openAIRawStreamTerminalState) TerminalEvent() string {
	if t == nil || t.sawInvalidOrError {
		return ""
	}
	if t.sawDone {
		return "[DONE]"
	}
	if t.validFinishReason != "" {
		return t.validFinishReason
	}
	return ""
}

// IsTruncated 判定上游是否在任何终止信号之前结束。
// 纯非 SSE 响应体（如上游对 stream 请求返回裸 JSON）不参与截断判定，即使行仍暂存在
// pendingLines 中；空 200、纯注释/控制字段 SSE、以及无终止块的 SSE 均判定为截断。
func (t *openAIRawStreamTerminalState) IsTruncated() bool {
	if t == nil || t.Terminated() {
		return false
	}
	if t.sawDataLine {
		return true
	}
	return !t.sawNonSSEContent
}

// newOpenAIRawStreamTruncatedFailoverError 处理"上游截断且尚未向客户端写出任何
// 字节"的情况：响应头还没提交，可以透明换号重试，客户端不会看到半截流。
func newOpenAIRawStreamTruncatedFailoverError(
	c *gin.Context,
	account *Account,
	upstreamRequestID string,
	cause error,
) *UpstreamFailoverError {
	recordOpenAIRawStreamTruncation(c, account, upstreamRequestID, cause, "failover")

	headers := http.Header{}
	if id := strings.TrimSpace(upstreamRequestID); id != "" {
		headers.Set("x-request-id", id)
	}
	return &UpstreamFailoverError{
		StatusCode:      http.StatusBadGateway,
		ResponseBody:    openAIRawStreamTruncatedErrorBody(cause),
		ResponseHeaders: headers,
	}
}

// recordOpenAIRawStreamTruncation 把上游截断记入 ops 上下文。
func recordOpenAIRawStreamTruncation(
	c *gin.Context,
	account *Account,
	upstreamRequestID string,
	cause error,
	kind string,
) {
	if c == nil {
		return
	}
	message := openAIRawStreamTruncatedMessage(cause)
	platform := PlatformOpenAI
	accountID := int64(0)
	accountName := ""
	if account != nil {
		platform = account.Platform
		accountID = account.ID
		accountName = account.Name
	}

	setOpsUpstreamError(c, http.StatusBadGateway, message, "")
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           platform,
		AccountID:          accountID,
		AccountName:        accountName,
		UpstreamStatusCode: http.StatusBadGateway,
		UpstreamRequestID:  strings.TrimSpace(upstreamRequestID),
		Kind:               kind,
		Message:            message,
	})
}

func openAIRawStreamTruncatedMessage(cause error) string {
	if cause == nil || errors.Is(cause, ErrOpenAIUpstreamStreamTruncated) {
		return openAIRawStreamTruncatedUpstreamMessage
	}
	return openAIRawStreamTruncatedUpstreamMessage + ": " + cause.Error()
}

func openAIRawStreamTruncatedErrorBody(cause error) []byte {
	code, message := classifyOpenAIUpstreamStreamReadError(cause)
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"type":    "upstream_error",
			"code":    code,
			"message": message,
		},
	})
	if err != nil {
		return []byte(`{"error":{"type":"upstream_error","code":"` + OpenAIUpstreamStreamTruncatedCode +
			`","message":"Upstream response stream ended before completion"}}`)
	}
	return body
}
