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
	sawNonSSEContent bool
	sawDone          bool
	sawUsage         bool
	sawFinishReason  bool
	finishReason     string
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
	if usage := gjson.Get(payload, "usage"); usage.Exists() && usage.IsObject() {
		t.sawUsage = true
	}
	if t.sawFinishReason {
		return
	}
	for _, choice := range gjson.Get(payload, "choices").Array() {
		// 仅接受非空字符串类型的 finish_reason；null、数字、布尔、对象等均不算终止。
		finishReason := choice.Get("finish_reason")
		if finishReason.Type == gjson.String && strings.TrimSpace(finishReason.String()) != "" {
			t.sawFinishReason = true
			t.finishReason = strings.TrimSpace(finishReason.String())
			return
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
	if strings.HasPrefix(lower, "event:") || strings.HasPrefix(lower, "id:") || strings.HasPrefix(lower, "retry:") {
		return
	}
	t.sawNonSSEContent = true
}

// Terminated 表示上游给出过终止信号。
func (t *openAIRawStreamTerminalState) Terminated() bool {
	return t != nil && (t.sawDone || t.sawUsage || t.sawFinishReason)
}

// TerminalEvent returns the positive terminal marker observed in the raw Chat
// Completions SSE stream ([DONE] or a non-empty finish_reason), or "" when no
// positive completion marker was seen.
func (t *openAIRawStreamTerminalState) TerminalEvent() string {
	if t == nil {
		return ""
	}
	if t.sawDone {
		return "[DONE]"
	}
	if reason := strings.TrimSpace(t.finishReason); reason != "" {
		return reason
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
