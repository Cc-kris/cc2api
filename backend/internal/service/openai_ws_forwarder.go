package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

const (
	openAIWSBetaV1Value = "responses_websockets=2026-02-04"
	openAIWSBetaV2Value = "responses_websockets=2026-02-06"

	openAIWSTurnStateHeader    = "x-codex-turn-state"
	openAIWSTurnMetadataHeader = "x-codex-turn-metadata"

	openAIWSLogValueMaxLen      = 160
	openAIWSHeaderValueMaxLen   = 120
	openAIWSIDValueMaxLen       = 64
	openAIWSEventLogHeadLimit   = 20
	openAIWSEventLogEveryN      = 50
	openAIWSBufferLogHeadLimit  = 8
	openAIWSBufferLogEveryN     = 20
	openAIWSPrewarmEventLogHead = 10
	openAIWSPayloadKeySizeTopN  = 6
	openAIWSToolCallLogIDLimit  = 8

	openAIWSPayloadSizeEstimateDepth    = 3
	openAIWSPayloadSizeEstimateMaxBytes = 64 * 1024
	openAIWSPayloadSizeEstimateMaxItems = 16

	openAIWSEventFlushBatchSizeDefault    = 4
	openAIWSEventFlushIntervalDefault     = 25 * time.Millisecond
	openAIWSPayloadLogSampleDefault       = 0.2
	openAIWSPassthroughIdleTimeoutDefault = time.Hour

	openAIWSStoreDisabledConnModeStrict   = "strict"
	openAIWSStoreDisabledConnModeAdaptive = "adaptive"
	openAIWSStoreDisabledConnModeOff      = "off"

	openAIWSIngressStagePreviousResponseNotFound = "previous_response_not_found"
	openAIWSIngressStageAccountAccessState       = "account_access_state"
	openAIWSMaxPrevResponseIDDeletePasses        = 8
)

var openAIWSLogValueReplacer = strings.NewReplacer(
	"error", "err",
	"fallback", "fb",
	"warning", "warnx",
	"failed", "fail",
)

var openAIWSIngressPreflightPingIdle = 20 * time.Second

// openAIWSCancelDrainTimeout bounds how long an already-canceled WS turn drains
// upstream events via context.WithoutCancel to recover terminal usage (V12-R54).
var openAIWSCancelDrainTimeout = 1200 * time.Millisecond

// openAIWSFallbackError 表示可安全回退到 HTTP 的 WS 错误（尚未写下游）。
type openAIWSFallbackError struct {
	Reason string
	Err    error
}

func (e *openAIWSFallbackError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		return fmt.Sprintf("openai ws fallback: %s", strings.TrimSpace(e.Reason))
	}
	return fmt.Sprintf("openai ws fallback: %s: %v", strings.TrimSpace(e.Reason), e.Err)
}

func (e *openAIWSFallbackError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func wrapOpenAIWSFallback(reason string, err error) error {
	return &openAIWSFallbackError{Reason: strings.TrimSpace(reason), Err: err}
}

// IsOpenAIWSHTTPFallbackSafe reports whether an ingress WS failure happened
// before downstream data was produced and can be retried through HTTP.
func IsOpenAIWSHTTPFallbackSafe(err error) bool {
	if err == nil {
		return false
	}
	var fallbackErr *openAIWSFallbackError
	if !errors.As(err, &fallbackErr) || fallbackErr == nil {
		return false
	}
	reason := strings.TrimPrefix(strings.TrimSpace(fallbackErr.Reason), "prewarm_")
	switch reason {
	case "upgrade_required", "ws_unsupported", "dial_failed", "upstream_4xx", "upstream_5xx", "acquire_conn", "acquire_timeout":
		return true
	default:
		return false
	}
}

// IsOpenAIWSSilentRetrySafe reports whether a WS ingress failure can be hidden
// from the downstream client and retried with a different upstream account.
// It is intentionally stricter than HTTP fallback: callers must still verify
// request-level state such as previous_response_id before replaying.
func IsOpenAIWSSilentRetrySafe(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrOpenAIWSIngressLeaseLost) || IsOpenAIWSSessionPreemptedError(err) {
		return false
	}
	if IsOpenAIWSHTTPFallbackSafe(err) {
		return true
	}
	if isOpenAIWSIngressTurnRetryable(err) {
		return true
	}
	var turnErr *openAIWSIngressTurnError
	if errors.As(err, &turnErr) && turnErr != nil {
		if turnErr.wroteDownstream || strings.TrimSpace(turnErr.stage) == "client_disconnected" {
			return false
		}
		var failoverErr *UpstreamFailoverError
		if errors.As(turnErr.cause, &failoverErr) && failoverErr != nil {
			return true
		}
		return isOpenAIWSSilentRetryStage(turnErr.stage)
	}
	var closeErr *OpenAIWSClientCloseError
	if errors.As(err, &closeErr) && closeErr != nil {
		if errors.Is(closeErr.err, context.Canceled) {
			return false
		}
		var dialErr *openAIWSDialError
		if errors.As(closeErr.err, &dialErr) && dialErr != nil {
			return isOpenAIWSSilentRetryableStatus(dialErr.StatusCode)
		}
		return closeErr.StatusCode() == coderws.StatusTryAgainLater
	}
	var dialErr *openAIWSDialError
	if errors.As(err, &dialErr) && dialErr != nil {
		return isOpenAIWSSilentRetryableStatus(dialErr.StatusCode)
	}
	return false
}

func isOpenAIWSSilentRetryStage(stage string) bool {
	switch strings.TrimSpace(stage) {
	case "write_upstream", "read_upstream", "acquire_conn", "acquire_timeout", "invalid_event_json", "http_bridge_failover", openAIWSIngressStageAccountAccessState:
		return true
	default:
		return false
	}
}

func isOpenAIWSSilentRetryableStatus(statusCode int) bool {
	switch {
	case statusCode == http.StatusTooManyRequests:
		return true
	case statusCode == http.StatusUpgradeRequired:
		return true
	case statusCode >= http.StatusInternalServerError && statusCode <= 599:
		return true
	default:
		return false
	}
}

// OpenAIWSClientCloseError 表示应以指定 WebSocket close code 主动关闭客户端连接的错误。
type OpenAIWSClientCloseError struct {
	statusCode           coderws.StatusCode
	reason               string
	err                  error
	clientClosed         bool
	terminalEventWritten bool
}

const openAIWSIngressLeaseLostCloseReason = "websocket ingress capacity lease lost; please reconnect"

func newOpenAIWSIngressLeaseLostCloseError(cause error, terminalEventWritten bool, clientClosed bool) error {
	if cause == nil {
		cause = ErrOpenAIWSIngressLeaseLost
	}
	return &OpenAIWSClientCloseError{
		statusCode:           coderws.StatusTryAgainLater,
		reason:               openAIWSIngressLeaseLostCloseReason,
		err:                  cause,
		clientClosed:         clientClosed,
		terminalEventWritten: terminalEventWritten,
	}
}

// OpenAIWSClientAlreadyClosed reports whether the service layer already sent
// the WebSocket close frame to the downstream client, so the handler must not
// issue a duplicate close or terminal frame (single close ownership, V12-R38).
func OpenAIWSClientAlreadyClosed(err error) bool {
	var closeErr *OpenAIWSClientCloseError
	return errors.As(err, &closeErr) && closeErr != nil && closeErr.clientClosed
}

// OpenAIWSTerminalEventWritten reports whether the service layer already wrote
// a terminal response event for the active turn on the downstream WebSocket.
func OpenAIWSTerminalEventWritten(err error) bool {
	var closeErr *OpenAIWSClientCloseError
	return errors.As(err, &closeErr) && closeErr != nil && closeErr.terminalEventWritten
}

// IsOpenAIWSIngressLeaseLost reports whether err or the active control context
// carries ErrOpenAIWSIngressLeaseLost (V12-R38 / V12-R65).
func IsOpenAIWSIngressLeaseLost(ctx context.Context, err error) bool {
	if errors.Is(err, ErrOpenAIWSIngressLeaseLost) {
		return true
	}
	if ctx != nil && errors.Is(context.Cause(ctx), ErrOpenAIWSIngressLeaseLost) {
		return true
	}
	return false
}

// IsOpenAIWSSessionPreempted reports whether err or the active control context
// carries a WS ingress session preemption cause (V12-R102).
func IsOpenAIWSSessionPreempted(ctx context.Context, err error) bool {
	if IsOpenAIWSSessionPreemptedError(err) {
		return true
	}
	if ctx != nil && IsOpenAIWSSessionPreemptedError(context.Cause(ctx)) {
		return true
	}
	return false
}

func isOpenAIWSClientDisconnectTurnErr(err error) bool {
	var turnErr *openAIWSIngressTurnError
	return errors.As(err, &turnErr) && turnErr != nil && strings.TrimSpace(turnErr.stage) == "client_disconnected"
}

type openAIWSIngressTurnError struct {
	stage           string
	cause           error
	wroteDownstream bool
	retryPayload    []byte
}

func (e *openAIWSIngressTurnError) Error() string {
	if e == nil {
		return ""
	}
	if e.cause == nil {
		return strings.TrimSpace(e.stage)
	}
	return e.cause.Error()
}

func (e *openAIWSIngressTurnError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func wrapOpenAIWSIngressTurnError(stage string, cause error, wroteDownstream bool) error {
	if cause == nil {
		return nil
	}
	return &openAIWSIngressTurnError{
		stage:           strings.TrimSpace(stage),
		cause:           cause,
		wroteDownstream: wroteDownstream,
	}
}

func wrapOpenAIWSIngressTurnErrorWithRetry(stage string, cause error, wroteDownstream bool, retryPayload []byte) error {
	if cause == nil {
		return nil
	}
	var clonedRetry []byte
	if !wroteDownstream && len(retryPayload) > 0 {
		clonedRetry = cloneOpenAIWSPayloadBytes(retryPayload)
	}
	return &openAIWSIngressTurnError{
		stage:           strings.TrimSpace(stage),
		cause:           cause,
		wroteDownstream: wroteDownstream,
		retryPayload:    clonedRetry,
	}
}

// OpenAIWSIngressTurnWroteDownstream reports whether err represents a turn
// failure after downstream output had already been written to the client.
func OpenAIWSIngressTurnWroteDownstream(err error) bool {
	var turnErr *openAIWSIngressTurnError
	return errors.As(err, &turnErr) && turnErr != nil && turnErr.wroteDownstream
}

// OpenAIWSIngressHasSafeCurrentTurnReplay reports whether err carries a
// validated, pre-output current-turn replay payload that can be safely retried
// on another upstream account (V12-R93).
func OpenAIWSIngressHasSafeCurrentTurnReplay(err error) bool {
	var turnErr *openAIWSIngressTurnError
	if !errors.As(err, &turnErr) || turnErr == nil || turnErr.wroteDownstream || len(turnErr.retryPayload) == 0 {
		return false
	}
	coverage := AnalyzeToolCallOutputContextCoverageBytes(turnErr.retryPayload)
	return !coverage.HasFunctionCallOutput || coverage.ContextCoversAllCallIDs
}

// openAIWSNextAttemptMessage selects and clones the payload for the next
// upstream account attempt (V12-R93). When err carries a pre-output current
// turn retry payload (with stale previous_response_id stripped, canonical model
// restored, and complete tool context), it returns a fresh copy of that payload
// instead of replaying firstMessage. It never mutates firstMessage or stored
// retry bytes, and refuses replay if downstream output was already written or
// tool call context is incomplete.
func openAIWSNextAttemptMessage(firstMessage []byte, err error) ([]byte, bool) {
	var turnErr *openAIWSIngressTurnError
	if errors.As(err, &turnErr) && turnErr != nil {
		if turnErr.wroteDownstream {
			return nil, false
		}
		if len(turnErr.retryPayload) > 0 {
			coverage := AnalyzeToolCallOutputContextCoverageBytes(turnErr.retryPayload)
			if coverage.HasFunctionCallOutput && !coverage.ContextCoversAllCallIDs {
				return nil, false
			}
			return cloneOpenAIWSPayloadBytes(turnErr.retryPayload), true
		}
	}
	if len(firstMessage) == 0 {
		return nil, false
	}
	return cloneOpenAIWSPayloadBytes(firstMessage), true
}

// OpenAIWSNextAttemptMessage is the exported entrypoint of
// openAIWSNextAttemptMessage for handler-layer account failover loops.
func OpenAIWSNextAttemptMessage(firstMessage []byte, err error) ([]byte, bool) {
	return openAIWSNextAttemptMessage(firstMessage, err)
}

func isOpenAIWSIngressTurnRetryable(err error) bool {
	var turnErr *openAIWSIngressTurnError
	if !errors.As(err, &turnErr) || turnErr == nil {
		return false
	}
	if errors.Is(turnErr.cause, context.Canceled) || errors.Is(turnErr.cause, context.DeadlineExceeded) {
		return false
	}
	if turnErr.wroteDownstream {
		return false
	}
	switch turnErr.stage {
	case "write_upstream", "read_upstream":
		return true
	default:
		return false
	}
}

func openAIWSIngressTurnRetryReason(err error) string {
	var turnErr *openAIWSIngressTurnError
	if !errors.As(err, &turnErr) || turnErr == nil {
		return "unknown"
	}
	if turnErr.stage == "" {
		return "unknown"
	}
	return turnErr.stage
}

func isOpenAIWSIngressPreviousResponseNotFound(err error) bool {
	var turnErr *openAIWSIngressTurnError
	if !errors.As(err, &turnErr) || turnErr == nil {
		return false
	}
	if strings.TrimSpace(turnErr.stage) != openAIWSIngressStagePreviousResponseNotFound {
		return false
	}
	return !turnErr.wroteDownstream
}

// NewOpenAIWSClientCloseError 创建一个客户端 WS 关闭错误。
func NewOpenAIWSClientCloseError(statusCode coderws.StatusCode, reason string, err error) error {
	return &OpenAIWSClientCloseError{
		statusCode: statusCode,
		reason:     strings.TrimSpace(reason),
		err:        err,
	}
}

func (e *OpenAIWSClientCloseError) Error() string {
	if e == nil {
		return ""
	}
	if e.err == nil {
		return fmt.Sprintf("openai ws client close: %d %s", int(e.statusCode), strings.TrimSpace(e.reason))
	}
	return fmt.Sprintf("openai ws client close: %d %s: %v", int(e.statusCode), strings.TrimSpace(e.reason), e.err)
}

func (e *OpenAIWSClientCloseError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func (e *OpenAIWSClientCloseError) StatusCode() coderws.StatusCode {
	if e == nil {
		return coderws.StatusInternalError
	}
	return e.statusCode
}

func (e *OpenAIWSClientCloseError) Reason() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.reason)
}

// OpenAIWSIngressHooks 定义入站 WS 每个 turn 的生命周期回调。
type OpenAIWSIngressHooks struct {
	// ClientLifecycleContext 保存早于 ingress 容量租约派生的客户端生命周期上下文（V12-R38）。
	// 租约丢失取消 controlCtx 时，有界下行写出仍使用 ClientLifecycleContext，保证先写出
	// 终止事件再发送 1013 关闭帧；客户端断开或服务关闭仍直接传播取消。
	ClientLifecycleContext context.Context
	// InitialRequestModel 是首帧渠道映射前的请求模型，只用于 usage metadata
	// 的 reasoning effort 后缀推导，禁止用于上游请求或计费模型。
	InitialRequestModel string
	// MaxReasoningEffort 限制本 WS 会话的显式 reasoning effort（空表示不限制）。
	MaxReasoningEffort string
	// ReasoningEffortMappings 在应用上限前改写本 WS 会话的显式 reasoning effort。
	ReasoningEffortMappings []ReasoningEffortMapping
	// MaxReasoningEffortOverLimit 超过上限时的动作：downgrade（默认）或 deny。
	MaxReasoningEffortOverLimit string
	// InitialTurnStartedAt 可由入口冻结首轮开始时刻；零值时使用转发器进入时刻。
	InitialTurnStartedAt time.Time
	TurnStarted          func(turn int, startedAt time.Time)
	BeforeTurn           func(turn int) error
	BeforeRequest        func(turn int, payload []byte, originalModel string) ([]byte, error)
	AfterTurn            func(turn int, result *OpenAIForwardResult, turnErr error)
}

func newOpenAIWSDownstreamWriteContext(
	controlCtx context.Context,
	hooks *OpenAIWSIngressHooks,
	timeout time.Duration,
) (context.Context, context.CancelFunc) {
	baseCtx := controlCtx
	if hooks != nil && hooks.ClientLifecycleContext != nil {
		baseCtx = hooks.ClientLifecycleContext
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if timeout <= 0 {
		return context.WithCancel(baseCtx)
	}
	return context.WithTimeout(baseCtx, timeout)
}

func normalizeOpenAIWSLogValue(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "-"
	}
	return openAIWSLogValueReplacer.Replace(trimmed)
}

func truncateOpenAIWSLogValue(value string, maxLen int) string {
	normalized := normalizeOpenAIWSLogValue(value)
	if normalized == "-" || maxLen <= 0 {
		return normalized
	}
	if len(normalized) <= maxLen {
		return normalized
	}
	return normalized[:maxLen] + "..."
}

func openAIWSHeaderValueForLog(headers http.Header, key string) string {
	if headers == nil {
		return "-"
	}
	value := getHeaderRaw(headers, key)
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "session_id", "conversation_id", "previous_response_id", "x-request-id":
		return summarizeHeaderValueForLog(value)
	default:
		return truncateOpenAIWSLogValue(value, openAIWSHeaderValueMaxLen)
	}
}

func summarizeOptionalOpenAIWSIdentifierForLog(value string) string {
	if value == "-" {
		return value
	}
	return summarizeHeaderValueForLog(value)
}

func hasOpenAIWSHeader(headers http.Header, key string) bool {
	if headers == nil {
		return false
	}
	return strings.TrimSpace(headers.Get(key)) != ""
}

type openAIWSSessionHeaderResolution struct {
	SessionID          string
	ConversationID     string
	SessionSource      string
	ConversationSource string
}

func resolveOpenAIWSSessionHeaders(c *gin.Context, promptCacheKey string) openAIWSSessionHeaderResolution {
	resolution := openAIWSSessionHeaderResolution{
		SessionSource:      "none",
		ConversationSource: "none",
	}
	if c != nil && c.Request != nil {
		if sessionID := strings.TrimSpace(c.Request.Header.Get("session-id")); sessionID != "" {
			resolution.SessionID = sessionID
			resolution.SessionSource = "header_session-id"
		} else if sessionID := strings.TrimSpace(c.Request.Header.Get("session_id")); sessionID != "" {
			resolution.SessionID = sessionID
			resolution.SessionSource = "header_session_id"
		}
		if conversationID := strings.TrimSpace(c.Request.Header.Get("conversation_id")); conversationID != "" {
			resolution.ConversationID = conversationID
			resolution.ConversationSource = "header_conversation_id"
			if resolution.SessionID == "" {
				resolution.SessionID = conversationID
				resolution.SessionSource = "header_conversation_id"
			}
		}
	}

	cacheKey := strings.TrimSpace(promptCacheKey)
	if cacheKey != "" {
		if resolution.SessionID == "" {
			resolution.SessionID = cacheKey
			resolution.SessionSource = "prompt_cache_key"
		}
	}
	return resolution
}

func shouldLogOpenAIWSEvent(idx int, eventType string) bool {
	if idx <= openAIWSEventLogHeadLimit {
		return true
	}
	if openAIWSEventLogEveryN > 0 && idx%openAIWSEventLogEveryN == 0 {
		return true
	}
	if eventType == "error" || isOpenAIWSTerminalEvent(eventType) {
		return true
	}
	return false
}

func shouldLogOpenAIWSBufferedEvent(idx int) bool {
	if idx <= openAIWSBufferLogHeadLimit {
		return true
	}
	if openAIWSBufferLogEveryN > 0 && idx%openAIWSBufferLogEveryN == 0 {
		return true
	}
	return false
}

func openAIWSEventMayContainModel(eventType string) bool {
	switch eventType {
	case "response.created",
		"response.in_progress",
		"response.completed",
		"response.done",
		"response.failed",
		"response.incomplete",
		"response.cancelled",
		"response.canceled":
		return true
	default:
		trimmed := strings.TrimSpace(eventType)
		if trimmed == eventType {
			return false
		}
		switch trimmed {
		case "response.created",
			"response.in_progress",
			"response.completed",
			"response.done",
			"response.failed",
			"response.incomplete",
			"response.cancelled",
			"response.canceled":
			return true
		default:
			return false
		}
	}
}

func openAIWSEventMayContainToolCalls(eventType string) bool {
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return false
	}
	if strings.Contains(eventType, "function_call") || strings.Contains(eventType, "tool_call") {
		return true
	}
	switch eventType {
	case "response.output_item.added", "response.output_item.done", "response.completed", "response.done":
		return true
	default:
		return false
	}
}

// openAIWSEventShouldParseUsage covers every response-level frame except text
// deltas, plus bare error frames: compatible upstreams may attach usage to any
// of them, and terminal/error frames are where an authoritative snapshot lands.
func openAIWSEventShouldParseUsage(eventType string) bool {
	eventType = strings.TrimSpace(eventType)
	if eventType == "error" || openAIStreamEventTypeIsTerminal(eventType) {
		return true
	}
	return strings.HasPrefix(eventType, "response.") && !strings.HasSuffix(eventType, ".delta")
}

func openAIWSMessageShouldParseUsage(eventType string, message []byte) bool {
	return openAIWSEventShouldParseUsage(eventType) && bytes.Contains(message, []byte(`"usage"`))
}

// parseOpenAIWSEventUsage is the single usage dispatch for WS read loops.
// Terminal events replace usage, including explicit zeros, unless the terminal
// snapshot is all-zero and an earlier observation carried tokens. Other
// response-level events merge positive interim counters.
func parseOpenAIWSEventUsage(eventType string, message []byte, usage *OpenAIUsage) {
	if !openAIWSMessageShouldParseUsage(eventType, message) {
		return
	}
	parseOpenAIWSResponseUsageFromCompletedEvent(message, usage)
}

func parseOpenAIWSEventEnvelope(message []byte) (eventType string, responseID string, response gjson.Result) {
	if len(message) == 0 {
		return "", "", gjson.Result{}
	}
	values := gjson.GetManyBytes(message, "type", "response.id", "id", "response")
	eventType = strings.TrimSpace(values[0].String())
	if id := strings.TrimSpace(values[1].String()); id != "" {
		responseID = id
	} else {
		responseID = strings.TrimSpace(values[2].String())
	}
	return eventType, responseID, values[3]
}

func openAIWSMessageLikelyContainsToolCalls(message []byte) bool {
	if len(message) == 0 {
		return false
	}
	return bytes.Contains(message, []byte(`"tool_calls"`)) ||
		bytes.Contains(message, []byte(`"tool_call"`)) ||
		bytes.Contains(message, []byte(`"function_call"`))
}

type openAIWSToolCallTrace struct {
	FunctionCallOutputCallIDs []string
	ToolCallContextCallIDs    []string
	ItemReferenceIDs          []string
}

func (t openAIWSToolCallTrace) hasClientContinuationSignal() bool {
	return len(t.FunctionCallOutputCallIDs) > 0 ||
		len(t.ToolCallContextCallIDs) > 0 ||
		len(t.ItemReferenceIDs) > 0
}

func openAIWSToolCallTraceFromRawPayload(payload []byte) openAIWSToolCallTrace {
	trace := openAIWSToolCallTrace{}
	if len(payload) == 0 || !bytes.Contains(payload, []byte(`"input"`)) {
		return trace
	}
	input := gjson.GetBytes(payload, "input")
	if !input.IsArray() {
		return trace
	}
	for _, item := range input.Array() {
		itemType := item.Get("type").String()
		switch {
		case isCodexToolCallOutputItemType(itemType):
			trace.FunctionCallOutputCallIDs = appendOpenAIWSTraceID(trace.FunctionCallOutputCallIDs, item.Get("call_id").String())
		case isCodexToolCallContextItemType(itemType):
			trace.ToolCallContextCallIDs = appendOpenAIWSTraceID(trace.ToolCallContextCallIDs, item.Get("call_id").String())
		case strings.TrimSpace(itemType) == "item_reference":
			trace.ItemReferenceIDs = appendOpenAIWSTraceID(trace.ItemReferenceIDs, item.Get("id").String())
		}
	}
	return trace
}

func openAIWSUpstreamToolCallIDsFromRawMessage(message []byte) []string {
	if len(message) == 0 || !openAIWSMessageLikelyContainsToolCalls(message) {
		return nil
	}
	return collectOpenAIWSUpstreamToolCallIDs(gjson.ParseBytes(message), nil)
}

func collectOpenAIWSUpstreamToolCallIDs(value gjson.Result, ids []string) []string {
	if value.IsArray() {
		for _, item := range value.Array() {
			ids = collectOpenAIWSUpstreamToolCallIDs(item, ids)
		}
		return ids
	}
	if !value.IsObject() {
		return ids
	}
	if itemType := value.Get("type").String(); isCodexToolCallContextItemType(itemType) {
		ids = appendOpenAIWSTraceID(ids, value.Get("call_id").String())
	}
	toolCalls := value.Get("tool_calls")
	if toolCalls.IsArray() {
		for _, item := range toolCalls.Array() {
			ids = appendOpenAIWSTraceID(ids, item.Get("call_id").String())
			ids = appendOpenAIWSTraceID(ids, item.Get("id").String())
		}
	}
	value.ForEach(func(key, item gjson.Result) bool {
		if key.String() != "tool_calls" {
			ids = collectOpenAIWSUpstreamToolCallIDs(item, ids)
		}
		return true
	})
	return ids
}

func appendOpenAIWSTraceID(ids []string, value string) []string {
	id := strings.TrimSpace(value)
	if id == "" {
		return ids
	}
	for _, existing := range ids {
		if existing == id {
			return ids
		}
	}
	return append(ids, id)
}

func summarizeOpenAIWSTraceIDs(ids []string) string {
	if len(ids) == 0 {
		return "-"
	}
	limit := len(ids)
	if limit > openAIWSToolCallLogIDLimit {
		limit = openAIWSToolCallLogIDLimit
	}
	head := make([]string, 0, limit)
	for _, id := range ids[:limit] {
		head = append(head, truncateOpenAIWSLogValue(id, openAIWSIDValueMaxLen))
	}
	return truncateOpenAIWSLogValue(fmt.Sprintf("count=%d,ids=%s", len(ids), strings.Join(head, ",")), openAIWSLogValueMaxLen)
}

func extractOpenAIWSMissingToolCallID(message string) string {
	const marker = "call_id "
	idx := strings.Index(message, marker)
	if idx < 0 {
		return ""
	}
	start := idx + len(marker)
	end := start
	for end < len(message) {
		ch := message[end]
		if (ch >= 'a' && ch <= 'z') ||
			(ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') ||
			ch == '_' ||
			ch == '-' {
			end++
			continue
		}
		break
	}
	if end <= start {
		return ""
	}
	return strings.TrimSpace(message[start:end])
}

func parseOpenAIWSResponseUsageFromCompletedEvent(message []byte, usage *OpenAIUsage) {
	if usage == nil || len(message) == 0 || !bytes.Contains(message, []byte(`"usage"`)) {
		return
	}
	if parsedUsage, ok := extractOpenAIUsageFromJSONBytes(message); ok {
		if openAIStreamEventTypeIsTerminal(effectiveOpenAISSEEventType(message, "")) {
			if !openAIUsageHasTokens(&parsedUsage) && openAIUsageHasTokens(usage) {
				return
			}
			*usage = parsedUsage
			return
		}
		mergeOpenAIUsageNonZero(usage, parsedUsage)
	}
}

// parseOpenAIWSProgressiveUsageEvent keeps positive usage counters carried by a
// non-terminal WS event. It shares the HTTP path's merge rule, so zero fields
// never clear counters already seen. Terminal usage still replaces them through
// parseOpenAIWSResponseUsageFromCompletedEvent. The bytes.Contains guard skips
// JSON parsing for delta frames that have no usage key.
func parseOpenAIWSProgressiveUsageEvent(message []byte, usage *OpenAIUsage) {
	if usage == nil || len(message) == 0 || !bytes.Contains(message, []byte(`"usage"`)) {
		return
	}
	if parsedUsage, ok := extractOpenAIUsageFromJSONBytes(message); ok {
		mergeOpenAIUsageNonZero(usage, parsedUsage)
	}
}

func parseOpenAIWSErrorEventFields(message []byte) (code string, errType string, errMessage string) {
	if len(message) == 0 {
		return "", "", ""
	}
	values := gjson.GetManyBytes(message, "error.code", "error.type", "error.message")
	if values[0].String() == "" && values[1].String() == "" && values[2].String() == "" {
		// Responses response.failed carries the same error object below
		// response.error instead of the top-level error field used by error.
		values = gjson.GetManyBytes(message, "response.error.code", "response.error.type", "response.error.message")
	}
	return strings.TrimSpace(values[0].String()), strings.TrimSpace(values[1].String()), strings.TrimSpace(values[2].String())
}

// markOpenAIWSClientVisibleFailure records only terminal/error protocol events
// that were actually delivered to the client. Callers invoke it after the
// hidden failover/recovery decision and a successful downstream write.
func markOpenAIWSClientVisibleFailure(c *gin.Context, eventType string, payload []byte) {
	eventType = strings.TrimSpace(eventType)
	if eventType != "error" && eventType != "response.failed" {
		return
	}
	prefix := "error"
	if eventType == "response.failed" {
		prefix = "response.error"
	}
	code := strings.TrimSpace(gjson.GetBytes(payload, prefix+".code").String())
	errType := strings.TrimSpace(gjson.GetBytes(payload, prefix+".type").String())
	message := strings.TrimSpace(gjson.GetBytes(payload, prefix+".message").String())
	if eventType == "response.failed" && code == "" && errType == "" && message == "" {
		prefix = "error"
		code = strings.TrimSpace(gjson.GetBytes(payload, prefix+".code").String())
		errType = strings.TrimSpace(gjson.GetBytes(payload, prefix+".type").String())
		message = strings.TrimSpace(gjson.GetBytes(payload, prefix+".message").String())
	}
	status := int(gjson.GetBytes(payload, prefix+".status_code").Int())
	if status == 0 {
		status = int(gjson.GetBytes(payload, prefix+".status").Int())
	}
	if status == 0 && eventType == "error" {
		status = int(gjson.GetBytes(payload, "status").Int())
	}
	if status == 0 {
		status = openAIWSErrorHTTPStatusFromRaw(code, errType)
	}
	if errType == "" {
		errType = "upstream_error"
	}
	if code == "" {
		code = strings.ReplaceAll(eventType, ".", "_")
	}
	if message == "" {
		message = "upstream websocket request failed"
	}
	MarkOpsStreamFailure(c, errType, code, sanitizeUpstreamErrorMessage(message), status)
}

func markOpenAIWSTurnFailure(c *gin.Context, errType, code, message string, status int) {
	if c == nil {
		return
	}
	if _, hasTurn := c.Get(OpsStreamTurnKey); !hasTurn {
		return
	}
	MarkOpsStreamFailure(c, errType, code, sanitizeUpstreamErrorMessage(strings.TrimSpace(message)), status)
}

// MarkOpenAIWSIngressRelayFailure records an upstream turn failure once the
// handler has exhausted same-account retry, account switching and HTTP fallback.
func MarkOpenAIWSIngressRelayFailure(ctx context.Context, c *gin.Context, relayErr error) {
	if c == nil || ctx.Err() != nil {
		return
	}
	if _, hasTurn := c.Get(OpsStreamTurnKey); !hasTurn {
		return
	}
	if _, recorded := GetOpsStreamError(c); recorded {
		return
	}
	var turnErr *openAIWSIngressTurnError
	if !errors.As(relayErr, &turnErr) || turnErr == nil || turnErr.cause == nil {
		return
	}

	status := http.StatusBadGateway
	errType := "server_error"
	code := turnErr.stage
	switch turnErr.stage {
	case "read_upstream", "write_upstream", "invalid_event_json", openAIWSIngressStagePreviousResponseNotFound:
		// EOF and per-operation timeouts on the upstream socket are provider failures.
	case openAIWSIngressStageAccountAccessState:
		status = http.StatusForbidden
		errType = "authentication_error"
		code = "account_access"
	default:
		return
	}
	message := sanitizeUpstreamErrorMessage(strings.TrimSpace(turnErr.cause.Error()))
	if message == "" {
		message = "upstream websocket request failed"
	}
	setOpsUpstreamError(c, status, message, "")
	markOpenAIWSTurnFailure(c, errType, code, message, status)
}

func summarizeOpenAIWSErrorEventFieldsFromRaw(codeRaw, errTypeRaw, errMessageRaw string) (code string, errType string, errMessage string) {
	code = truncateOpenAIWSLogValue(codeRaw, openAIWSLogValueMaxLen)
	errType = truncateOpenAIWSLogValue(errTypeRaw, openAIWSLogValueMaxLen)
	errMessage = truncateOpenAIWSLogValue(errMessageRaw, openAIWSLogValueMaxLen)
	return code, errType, errMessage
}

func summarizeOpenAIWSErrorEventFields(message []byte) (code string, errType string, errMessage string) {
	if len(message) == 0 {
		return "-", "-", "-"
	}
	return summarizeOpenAIWSErrorEventFieldsFromRaw(parseOpenAIWSErrorEventFields(message))
}

func summarizeOpenAIWSPayloadKeySizes(payload map[string]any, topN int) string {
	if len(payload) == 0 {
		return "-"
	}
	type keySize struct {
		Key  string
		Size int
	}
	sizes := make([]keySize, 0, len(payload))
	for key, value := range payload {
		size := estimateOpenAIWSPayloadValueSize(value, openAIWSPayloadSizeEstimateDepth)
		sizes = append(sizes, keySize{Key: key, Size: size})
	}
	sort.Slice(sizes, func(i, j int) bool {
		if sizes[i].Size == sizes[j].Size {
			return sizes[i].Key < sizes[j].Key
		}
		return sizes[i].Size > sizes[j].Size
	})

	if topN <= 0 || topN > len(sizes) {
		topN = len(sizes)
	}
	parts := make([]string, 0, topN)
	for idx := 0; idx < topN; idx++ {
		item := sizes[idx]
		parts = append(parts, fmt.Sprintf("%s:%d", item.Key, item.Size))
	}
	return strings.Join(parts, ",")
}

func estimateOpenAIWSPayloadValueSize(value any, depth int) int {
	if depth <= 0 {
		return -1
	}
	switch v := value.(type) {
	case nil:
		return 0
	case string:
		return len(v)
	case []byte:
		return len(v)
	case bool:
		return 1
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return 8
	case float32, float64:
		return 8
	case map[string]any:
		if len(v) == 0 {
			return 2
		}
		total := 2
		count := 0
		for key, item := range v {
			count++
			if count > openAIWSPayloadSizeEstimateMaxItems {
				return -1
			}
			itemSize := estimateOpenAIWSPayloadValueSize(item, depth-1)
			if itemSize < 0 {
				return -1
			}
			total += len(key) + itemSize + 3
			if total > openAIWSPayloadSizeEstimateMaxBytes {
				return -1
			}
		}
		return total
	case []any:
		if len(v) == 0 {
			return 2
		}
		total := 2
		limit := len(v)
		if limit > openAIWSPayloadSizeEstimateMaxItems {
			return -1
		}
		for i := 0; i < limit; i++ {
			itemSize := estimateOpenAIWSPayloadValueSize(v[i], depth-1)
			if itemSize < 0 {
				return -1
			}
			total += itemSize + 1
			if total > openAIWSPayloadSizeEstimateMaxBytes {
				return -1
			}
		}
		return total
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return -1
		}
		if len(raw) > openAIWSPayloadSizeEstimateMaxBytes {
			return -1
		}
		return len(raw)
	}
}

func openAIWSPayloadString(payload map[string]any, key string) string {
	if len(payload) == 0 {
		return ""
	}
	raw, ok := payload[key]
	if !ok {
		return ""
	}
	switch v := raw.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case []byte:
		return strings.TrimSpace(string(v))
	default:
		return ""
	}
}

func openAIWSPayloadStringFromRaw(payload []byte, key string) string {
	if len(payload) == 0 || strings.TrimSpace(key) == "" {
		return ""
	}
	return strings.TrimSpace(gjson.GetBytes(payload, key).String())
}

func openAIWSPayloadBoolFromRaw(payload []byte, key string, defaultValue bool) bool {
	if len(payload) == 0 || strings.TrimSpace(key) == "" {
		return defaultValue
	}
	value := gjson.GetBytes(payload, key)
	if !value.Exists() {
		return defaultValue
	}
	if value.Type != gjson.True && value.Type != gjson.False {
		return defaultValue
	}
	return value.Bool()
}

func openAIWSSessionHashesFromID(sessionID string) (string, string) {
	return deriveOpenAISessionHashes(sessionID)
}

func extractOpenAIWSImageURL(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if raw, ok := v["url"].(string); ok {
			return strings.TrimSpace(raw)
		}
	}
	return ""
}

func summarizeOpenAIWSInput(input any) string {
	items, ok := input.([]any)
	if !ok || len(items) == 0 {
		return "-"
	}

	itemCount := len(items)
	textChars := 0
	imageDataURLs := 0
	imageDataURLChars := 0
	imageRemoteURLs := 0

	handleContentItem := func(contentItem map[string]any) {
		contentType, _ := contentItem["type"].(string)
		switch strings.TrimSpace(contentType) {
		case "input_text", "output_text", "text":
			if text, ok := contentItem["text"].(string); ok {
				textChars += len(text)
			}
		case "input_image":
			imageURL := extractOpenAIWSImageURL(contentItem["image_url"])
			if imageURL == "" {
				return
			}
			if strings.HasPrefix(strings.ToLower(imageURL), "data:image/") {
				imageDataURLs++
				imageDataURLChars += len(imageURL)
				return
			}
			imageRemoteURLs++
		}
	}

	handleInputItem := func(inputItem map[string]any) {
		if content, ok := inputItem["content"].([]any); ok {
			for _, rawContent := range content {
				contentItem, ok := rawContent.(map[string]any)
				if !ok {
					continue
				}
				handleContentItem(contentItem)
			}
			return
		}

		itemType, _ := inputItem["type"].(string)
		switch strings.TrimSpace(itemType) {
		case "input_text", "output_text", "text":
			if text, ok := inputItem["text"].(string); ok {
				textChars += len(text)
			}
		case "input_image":
			imageURL := extractOpenAIWSImageURL(inputItem["image_url"])
			if imageURL == "" {
				return
			}
			if strings.HasPrefix(strings.ToLower(imageURL), "data:image/") {
				imageDataURLs++
				imageDataURLChars += len(imageURL)
				return
			}
			imageRemoteURLs++
		}
	}

	for _, rawItem := range items {
		inputItem, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		handleInputItem(inputItem)
	}

	return fmt.Sprintf(
		"items=%d,text_chars=%d,image_data_urls=%d,image_data_url_chars=%d,image_remote_urls=%d",
		itemCount,
		textChars,
		imageDataURLs,
		imageDataURLChars,
		imageRemoteURLs,
	)
}

func dropOpenAIWSPayloadKey(payload map[string]any, key string, removed *[]string) {
	if len(payload) == 0 || strings.TrimSpace(key) == "" {
		return
	}
	if _, exists := payload[key]; !exists {
		return
	}
	delete(payload, key)
	*removed = append(*removed, key)
}

// applyOpenAIWSRetryPayloadStrategy 在 WS 连续失败时仅移除无语义字段，
// 避免重试成功却改变原始请求语义。
// 注意：prompt_cache_key 不应在重试中移除；它常用于会话稳定标识（session_id 兜底）。
func applyOpenAIWSRetryPayloadStrategy(payload map[string]any, attempt int) (strategy string, removedKeys []string) {
	if len(payload) == 0 {
		return "empty", nil
	}
	if attempt <= 1 {
		return "full", nil
	}

	removed := make([]string, 0, 2)
	if attempt >= 2 {
		dropOpenAIWSPayloadKey(payload, "include", &removed)
	}

	if len(removed) == 0 {
		return "full", nil
	}
	sort.Strings(removed)
	return "trim_optional_fields", removed
}

func logOpenAIWSModeInfo(format string, args ...any) {
	logger.LegacyPrintf("service.openai_gateway", "[OpenAI WS Mode][openai_ws_mode=true] "+format, args...)
}

func logOpenAIWSModeWarn(format string, args ...any) {
	logger.LegacyPrintf("service.openai_gateway", "[warn] [OpenAI WS Mode][openai_ws_mode=true] "+format, args...)
}

func isOpenAIWSModeDebugEnabled() bool {
	return logger.L().Core().Enabled(zap.DebugLevel)
}

func logOpenAIWSModeDebug(format string, args ...any) {
	if !isOpenAIWSModeDebugEnabled() {
		return
	}
	logger.LegacyPrintf("service.openai_gateway", "[debug] [OpenAI WS Mode][openai_ws_mode=true] "+format, args...)
}

func logOpenAIWSBindResponseAccountWarn(groupID, accountID int64, responseID string, err error) {
	if err == nil {
		return
	}
	logger.L().Warn(
		"openai.ws_bind_response_account_failed",
		zap.Int64("group_id", groupID),
		zap.Int64("account_id", accountID),
		zap.String("response_id", summarizeHeaderValueForLog(responseID)),
		zap.Error(err),
	)
}

func summarizeOpenAIWSReadCloseError(err error) (status string, reason string) {
	if err == nil {
		return "-", "-"
	}
	statusCode := coderws.CloseStatus(err)
	if statusCode == -1 {
		return "-", "-"
	}
	closeStatus := fmt.Sprintf("%d(%s)", int(statusCode), statusCode.String())
	closeReason := "-"
	var closeErr coderws.CloseError
	if errors.As(err, &closeErr) {
		reasonText := strings.TrimSpace(closeErr.Reason)
		if reasonText != "" {
			closeReason = normalizeOpenAIWSLogValue(reasonText)
		}
	}
	return normalizeOpenAIWSLogValue(closeStatus), closeReason
}

func unwrapOpenAIWSDialBaseError(err error) error {
	if err == nil {
		return nil
	}
	var dialErr *openAIWSDialError
	if errors.As(err, &dialErr) && dialErr != nil && dialErr.Err != nil {
		return dialErr.Err
	}
	return err
}

func openAIWSDialRespHeaderForLog(err error, key string) string {
	var dialErr *openAIWSDialError
	if !errors.As(err, &dialErr) || dialErr == nil || dialErr.ResponseHeaders == nil {
		return "-"
	}
	return truncateOpenAIWSLogValue(dialErr.ResponseHeaders.Get(key), openAIWSHeaderValueMaxLen)
}

func classifyOpenAIWSDialError(err error) string {
	if err == nil {
		return "-"
	}
	baseErr := unwrapOpenAIWSDialBaseError(err)
	if baseErr == nil {
		return "-"
	}
	if errors.Is(baseErr, context.DeadlineExceeded) {
		return "ctx_deadline_exceeded"
	}
	if errors.Is(baseErr, context.Canceled) {
		return "ctx_canceled"
	}
	var netErr net.Error
	if errors.As(baseErr, &netErr) && netErr.Timeout() {
		return "net_timeout"
	}
	if status := coderws.CloseStatus(baseErr); status != -1 {
		return normalizeOpenAIWSLogValue(fmt.Sprintf("ws_close_%d", int(status)))
	}
	message := strings.ToLower(strings.TrimSpace(baseErr.Error()))
	switch {
	case strings.Contains(message, "handshake not finished"):
		return "handshake_not_finished"
	case strings.Contains(message, "bad handshake"):
		return "bad_handshake"
	case strings.Contains(message, "connection refused"):
		return "connection_refused"
	case strings.Contains(message, "no such host"):
		return "dns_not_found"
	case strings.Contains(message, "tls"):
		return "tls_error"
	case strings.Contains(message, "i/o timeout"):
		return "io_timeout"
	case strings.Contains(message, "context deadline exceeded"):
		return "ctx_deadline_exceeded"
	default:
		return "dial_error"
	}
}

func summarizeOpenAIWSDialError(err error) (
	statusCode int,
	dialClass string,
	closeStatus string,
	closeReason string,
	respServer string,
	respVia string,
	respCFRay string,
	respRequestID string,
) {
	dialClass = "-"
	closeStatus = "-"
	closeReason = "-"
	respServer = "-"
	respVia = "-"
	respCFRay = "-"
	respRequestID = "-"
	if err == nil {
		return
	}
	var dialErr *openAIWSDialError
	if errors.As(err, &dialErr) && dialErr != nil {
		statusCode = dialErr.StatusCode
		respServer = openAIWSDialRespHeaderForLog(err, "server")
		respVia = openAIWSDialRespHeaderForLog(err, "via")
		respCFRay = openAIWSDialRespHeaderForLog(err, "cf-ray")
		respRequestID = openAIWSDialRespHeaderForLog(err, "x-request-id")
	}
	dialClass = normalizeOpenAIWSLogValue(classifyOpenAIWSDialError(err))
	closeStatus, closeReason = summarizeOpenAIWSReadCloseError(unwrapOpenAIWSDialBaseError(err))
	return
}

// isOpenAIWSClientDisconnectNonNormalClose reports whether a downstream
// disconnect carries an explicit non-normal WebSocket close status (such as
// 1001 StatusGoingAway) that must be preserved verbatim through drain
// completion rather than collapsing to nil (V12-R58 / P2-8).
func isOpenAIWSClientDisconnectNonNormalClose(err error) bool {
	if err == nil {
		return false
	}
	var clientClose *OpenAIWSClientCloseError
	if errors.As(err, &clientClose) && clientClose != nil {
		return clientClose.StatusCode() != coderws.StatusNormalClosure
	}
	if status := coderws.CloseStatus(err); status != -1 {
		return status != coderws.StatusNormalClosure
	}
	var closeErrPtr *coderws.CloseError
	if errors.As(err, &closeErrPtr) && closeErrPtr != nil {
		return closeErrPtr.Code != coderws.StatusNormalClosure
	}
	return false
}

func isOpenAIWSClientDisconnectError(err error) bool {
	if err == nil {
		return false
	}
	var clientClose *OpenAIWSClientCloseError
	if errors.As(err, &clientClose) && clientClose != nil {
		switch clientClose.StatusCode() {
		case coderws.StatusNormalClosure, coderws.StatusGoingAway, coderws.StatusNoStatusRcvd, coderws.StatusAbnormalClosure:
			return true
		default:
			return false
		}
	}
	if status := coderws.CloseStatus(err); status != -1 {
		switch status {
		case coderws.StatusNormalClosure, coderws.StatusGoingAway, coderws.StatusNoStatusRcvd, coderws.StatusAbnormalClosure:
			return true
		default:
			return false
		}
	}
	var closeErrPtr *coderws.CloseError
	if errors.As(err, &closeErrPtr) && closeErrPtr != nil {
		switch closeErrPtr.Code {
		case coderws.StatusNormalClosure, coderws.StatusGoingAway, coderws.StatusNoStatusRcvd, coderws.StatusAbnormalClosure:
			return true
		default:
			return false
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	message := strings.ToLower(strings.TrimSpace(err.Error()))
	if message == "" {
		return false
	}
	return strings.Contains(message, "failed to read frame header: eof") ||
		strings.Contains(message, "unexpected eof") ||
		strings.Contains(message, "use of closed network connection") ||
		strings.Contains(message, "connection reset by peer") ||
		strings.Contains(message, "broken pipe") ||
		strings.Contains(message, "an established connection was aborted") ||
		strings.Contains(message, "an existing connection was forcibly closed by the remote host") ||
		strings.Contains(message, "wsaeconnreset") ||
		strings.Contains(message, "wsaeconnaborted")
}

func classifyOpenAIWSReadFallbackReason(err error) string {
	if err == nil {
		return "read_event"
	}
	switch coderws.CloseStatus(err) {
	case coderws.StatusPolicyViolation:
		return "policy_violation"
	case coderws.StatusMessageTooBig:
		return "message_too_big"
	default:
		return "read_event"
	}
}

func sortedKeys(m map[string]any) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (s *OpenAIGatewayService) getOpenAIWSConnPool() *openAIWSConnPool {
	if s == nil {
		return nil
	}
	s.openaiWSPoolOnce.Do(func() {
		if s.openaiWSPool == nil {
			s.openaiWSPool = newOpenAIWSConnPoolWithHTTPClient(s.cfg, s.openaiWSPoolHTTPClient)
		}
	})
	return s.openaiWSPool
}

func (s *OpenAIGatewayService) getOpenAIWSPassthroughDialer() openAIWSClientDialer {
	if s == nil {
		return nil
	}
	s.openaiWSPassthroughDialerOnce.Do(func() {
		if s.openaiWSPassthroughDialer == nil {
			s.openaiWSPassthroughDialer = newDefaultOpenAIWSClientDialer()
		}
	})
	return s.openaiWSPassthroughDialer
}

func (s *OpenAIGatewayService) SnapshotOpenAIWSPoolMetrics() OpenAIWSPoolMetricsSnapshot {
	pool := s.getOpenAIWSConnPool()
	if pool == nil {
		return OpenAIWSPoolMetricsSnapshot{}
	}
	return pool.SnapshotMetrics()
}

type OpenAIWSPerformanceMetricsSnapshot struct {
	Pool      OpenAIWSPoolMetricsSnapshot      `json:"pool"`
	Retry     OpenAIWSRetryMetricsSnapshot     `json:"retry"`
	Transport OpenAIWSTransportMetricsSnapshot `json:"transport"`
}

func (s *OpenAIGatewayService) SnapshotOpenAIWSPerformanceMetrics() OpenAIWSPerformanceMetricsSnapshot {
	pool := s.getOpenAIWSConnPool()
	snapshot := OpenAIWSPerformanceMetricsSnapshot{
		Retry: s.SnapshotOpenAIWSRetryMetrics(),
	}
	if pool == nil {
		return snapshot
	}
	snapshot.Pool = pool.SnapshotMetrics()
	snapshot.Transport = pool.SnapshotTransportMetrics()
	return snapshot
}

func (s *OpenAIGatewayService) getOpenAIWSStateStore() OpenAIWSStateStore {
	if s == nil {
		return nil
	}
	s.openaiWSStateStoreOnce.Do(func() {
		if s.openaiWSStateStore == nil {
			s.openaiWSStateStore = NewOpenAIWSStateStore(s.cache)
		}
	})
	return s.openaiWSStateStore
}

func (s *OpenAIGatewayService) openAIWSResponseStickyTTL() time.Duration {
	if s != nil && s.cfg != nil {
		seconds := s.cfg.Gateway.OpenAIWS.StickyResponseIDTTLSeconds
		if seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
	}
	return time.Hour
}

func (s *OpenAIGatewayService) openAIWSIngressPreviousResponseRecoveryEnabled() bool {
	if s != nil && s.cfg != nil {
		return s.cfg.Gateway.OpenAIWS.IngressPreviousResponseRecoveryEnabled
	}
	return true
}

func (s *OpenAIGatewayService) openAIWSReadTimeout() time.Duration {
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.ReadTimeoutSeconds > 0 {
		return time.Duration(s.cfg.Gateway.OpenAIWS.ReadTimeoutSeconds) * time.Second
	}
	return 15 * time.Minute
}

func (s *OpenAIGatewayService) openAIWSPassthroughIdleTimeout() time.Duration {
	if timeout := s.openAIWSReadTimeout(); timeout > 0 {
		return timeout
	}
	return openAIWSPassthroughIdleTimeoutDefault
}

func (s *OpenAIGatewayService) openAIWSIngressInterTurnIdleTimeout() time.Duration {
	if s == nil || s.cfg == nil || s.cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds <= 0 {
		return 0
	}
	return time.Duration(s.cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds) * time.Second
}

func (s *OpenAIGatewayService) openAIWSWriteTimeout() time.Duration {
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.WriteTimeoutSeconds > 0 {
		return time.Duration(s.cfg.Gateway.OpenAIWS.WriteTimeoutSeconds) * time.Second
	}
	return 2 * time.Minute
}

func (s *OpenAIGatewayService) openAIWSEventFlushBatchSize() int {
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.EventFlushBatchSize > 0 {
		return s.cfg.Gateway.OpenAIWS.EventFlushBatchSize
	}
	return openAIWSEventFlushBatchSizeDefault
}

func (s *OpenAIGatewayService) openAIWSEventFlushInterval() time.Duration {
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.EventFlushIntervalMS >= 0 {
		if s.cfg.Gateway.OpenAIWS.EventFlushIntervalMS == 0 {
			return 0
		}
		return time.Duration(s.cfg.Gateway.OpenAIWS.EventFlushIntervalMS) * time.Millisecond
	}
	return openAIWSEventFlushIntervalDefault
}

func (s *OpenAIGatewayService) openAIWSPayloadLogSampleRate() float64 {
	if s != nil && s.cfg != nil {
		rate := s.cfg.Gateway.OpenAIWS.PayloadLogSampleRate
		if rate < 0 {
			return 0
		}
		if rate > 1 {
			return 1
		}
		return rate
	}
	return openAIWSPayloadLogSampleDefault
}

func (s *OpenAIGatewayService) shouldLogOpenAIWSPayloadSchema(attempt int) bool {
	// 首次尝试保留一条完整 payload_schema 便于排障。
	if attempt <= 1 {
		return true
	}
	rate := s.openAIWSPayloadLogSampleRate()
	if rate <= 0 {
		return false
	}
	if rate >= 1 {
		return true
	}
	return rand.Float64() < rate
}

func (s *OpenAIGatewayService) shouldEmitOpenAIWSPayloadSchema(attempt int) bool {
	if !s.shouldLogOpenAIWSPayloadSchema(attempt) {
		return false
	}
	return logger.L().Core().Enabled(zap.DebugLevel)
}

func (s *OpenAIGatewayService) openAIWSDialTimeout() time.Duration {
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.DialTimeoutSeconds > 0 {
		return time.Duration(s.cfg.Gateway.OpenAIWS.DialTimeoutSeconds) * time.Second
	}
	return 10 * time.Second
}

func (s *OpenAIGatewayService) openAIWSAcquireTimeout() time.Duration {
	// Acquire 覆盖“连接复用命中/排队/新建连接”三个阶段。
	// 这里不再叠加 write_timeout，避免高并发排队时把 TTFT 长尾拉到分钟级。
	dial := s.openAIWSDialTimeout()
	if dial <= 0 {
		dial = 10 * time.Second
	}
	return dial + 2*time.Second
}

func (s *OpenAIGatewayService) buildOpenAIResponsesWSURL(account *Account) (string, error) {
	if account == nil {
		return "", errors.New("account is nil")
	}
	var targetURL string
	switch account.Type {
	case AccountTypeOAuth:
		targetURL = chatgptCodexURL
	case AccountTypeSetupToken:
		if account.IsOpenAIOAuthLike() {
			targetURL = chatgptCodexURL
		} else {
			targetURL = openaiPlatformAPIURL
		}
	case AccountTypeAPIKey:
		baseURL := account.GetOpenAIBaseURL()
		if baseURL == "" {
			targetURL = openaiPlatformAPIURL
		} else {
			validatedURL, err := s.validateUpstreamBaseURL(baseURL)
			if err != nil {
				return "", err
			}
			targetURL = buildOpenAIResponsesURL(validatedURL)
		}
	default:
		targetURL = openaiPlatformAPIURL
	}

	parsed, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil {
		return "", fmt.Errorf("invalid target url: %w", err)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
		parsed.Scheme = "wss"
	case "http":
		parsed.Scheme = "ws"
	case "wss", "ws":
		// 保持不变
	default:
		return "", fmt.Errorf("unsupported scheme for ws: %s", parsed.Scheme)
	}
	return parsed.String(), nil
}

func (s *OpenAIGatewayService) buildOpenAIWSHeaders(
	c *gin.Context,
	account *Account,
	token string,
	decision OpenAIWSProtocolDecision,
	isCodexCLI bool,
	turnState string,
	turnMetadata string,
	promptCacheKey string,
	routingModel string,
	routingServiceTier string,
) (http.Header, openAIWSSessionHeaderResolution) {
	headers := make(http.Header)
	if account == nil || !account.IsOpenAIAgentIdentity() {
		headers.Set("authorization", "Bearer "+token)
	}

	sessionResolution := resolveOpenAIWSSessionHeaders(c, promptCacheKey)
	if c != nil && c.Request != nil {
		if v := strings.TrimSpace(c.Request.Header.Get("accept-language")); v != "" {
			headers.Set("accept-language", v)
		}
		for _, value := range c.Request.Header.Values("x-codex-beta-features") {
			if value = strings.TrimSpace(value); value != "" {
				headers.Add("x-codex-beta-features", value)
			}
		}
		// 复制入站 Codex 标识头用于设备指纹计算（非 off 模式下会被收敛覆盖）
		if account != nil && account.UsesOpenAICodexProtocol() {
			// 注意：session-id 不在此列。入站原始会话标识只用于本地派生，
			// 出站只用下面按 apiKey 隔离后的 session_id（AC24）。
			for _, hdr := range []string{"window-id", "x-codex-installation-id", "thread-id", "x-client-request-id"} {
				if v := strings.TrimSpace(c.Request.Header.Get(hdr)); v != "" {
					headers.Set(hdr, v)
				}
			}
		}
	}
	// OAuth 账号：将 apiKeyID 混入 session 标识符，防止跨用户会话碰撞。
	if account != nil && account.UsesOpenAICodexProtocol() {
		apiKeyID := getAPIKeyIDFromContext(c)
		if sessionResolution.SessionID != "" {
			headers.Set("session_id", isolateOpenAISessionID(apiKeyID, sessionResolution.SessionID))
		}
		if sessionResolution.ConversationID != "" {
			headers.Set("conversation_id", isolateOpenAISessionID(apiKeyID, sessionResolution.ConversationID))
		}
	} else {
		if sessionResolution.SessionID != "" {
			headers.Set("session_id", sessionResolution.SessionID)
		}
		if sessionResolution.ConversationID != "" {
			headers.Set("conversation_id", sessionResolution.ConversationID)
		}
	}
	if state := strings.TrimSpace(turnState); state != "" {
		headers.Set(openAIWSTurnStateHeader, state)
	}
	if metadata := strings.TrimSpace(turnMetadata); metadata != "" {
		headers.Set(openAIWSTurnMetadataHeader, metadata)
	}

	if account != nil && account.UsesOpenAICodexProtocol() {
		setOpenAIChatGPTAccountHeaders(headers, account)
		headers.Set("originator", resolveOpenAIUpstreamOriginator(c, isCodexCLI))
	}

	betaValue := openAIWSBetaV2Value
	if decision.Transport == OpenAIUpstreamTransportResponsesWebsocket {
		betaValue = openAIWSBetaV1Value
	}
	headers.Set("OpenAI-Beta", betaValue)

	customUA := ""
	if account != nil {
		customUA = account.GetOpenAIUserAgent()
	}
	if strings.TrimSpace(customUA) != "" {
		headers.Set("user-agent", customUA)
	} else if c != nil {
		if ua := strings.TrimSpace(c.GetHeader("User-Agent")); ua != "" {
			headers.Set("user-agent", ua)
		}
	}
	if s != nil && s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
		headers.Set("user-agent", CodexCanonicalUserAgent())
	}
	resolveOpenAIAgentIdentity(account).ApplyTo(headers, nil)
	// 应用设备指纹收敛头改写（WS 握手也支持）
	applyStagedCodexFingerprintHeaders(c, account, headers)
	// 终态收口：WS 握手与 HTTP 出站共用同一套身份语义（含 version 头，V02-T15）。
	// 原「非 Codex UA 兜底」已被收口吸收。
	s.enforceOpenAIOAuthCodexIdentity(c, account, headers)
	// 路由提示（V02-T17）：握手时按本轮模型和 tier 写入；连接池按它选连接。
	setOpenAICodexRoutingHint(headers, account, routingModel, routingServiceTier)
	var routingCtx context.Context
	if c != nil && c.Request != nil {
		routingCtx = c.Request.Context()
	}
	logOpenAIRoutingDiagnostics(
		routingCtx,
		account,
		string(decision.Transport),
		routingModel,
		routingServiceTier,
		strings.TrimSpace(headers.Get(openAICodexRoutingHintHeader)) != "",
		"routing_hint_affinity",
	)

	applyOpenAICodexBetaFeatures(c, account, headers)
	s.guardOpenAICodexTurnStateEcho(c, account, headers)
	// 覆盖所有 WS 模式（ctx_pool/dedicated/passthrough）的握手头。
	account.ApplyHeaderOverrides(headers)
	return headers, sessionResolution
}

func (s *OpenAIGatewayService) buildOpenAIWSCreatePayload(reqBody map[string]any, account *Account) map[string]any {
	// OpenAI WS Mode 协议：response.create 字段与 HTTP /responses 基本一致。
	// 保留 stream 字段（与 Codex CLI 一致），仅移除 background。
	payload := make(map[string]any, len(reqBody)+1)
	for k, v := range reqBody {
		payload[k] = v
	}

	delete(payload, "background")
	if _, exists := payload["stream"]; !exists {
		payload["stream"] = true
	}
	payload["type"] = "response.create"

	// OAuth 默认保持 store=false，避免误依赖服务端历史。
	if account != nil && account.UsesOpenAICodexProtocol() && !s.isOpenAIWSStoreRecoveryAllowed(account) {
		payload["store"] = false
	}
	return payload
}

func setOpenAIWSTurnMetadata(payload map[string]any, turnMetadata string) {
	if len(payload) == 0 {
		return
	}
	metadata := strings.TrimSpace(turnMetadata)
	if metadata == "" {
		return
	}

	switch existing := payload["client_metadata"].(type) {
	case map[string]any:
		existing[openAIWSTurnMetadataHeader] = metadata
		payload["client_metadata"] = existing
	case map[string]string:
		next := make(map[string]any, len(existing)+1)
		for k, v := range existing {
			next[k] = v
		}
		next[openAIWSTurnMetadataHeader] = metadata
		payload["client_metadata"] = next
	default:
		payload["client_metadata"] = map[string]any{
			openAIWSTurnMetadataHeader: metadata,
		}
	}
}

func (s *OpenAIGatewayService) isOpenAIWSStoreRecoveryAllowed(account *Account) bool {
	if account != nil && account.IsOpenAIWSAllowStoreRecoveryEnabled() {
		return true
	}
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.AllowStoreRecovery {
		return true
	}
	return false
}

func (s *OpenAIGatewayService) isOpenAIWSStoreDisabledInRequest(reqBody map[string]any, account *Account) bool {
	if account != nil && account.UsesOpenAICodexProtocol() && !s.isOpenAIWSStoreRecoveryAllowed(account) {
		return true
	}
	if len(reqBody) == 0 {
		return false
	}
	rawStore, ok := reqBody["store"]
	if !ok {
		return false
	}
	storeEnabled, ok := rawStore.(bool)
	if !ok {
		return false
	}
	return !storeEnabled
}

func (s *OpenAIGatewayService) isOpenAIWSStoreDisabledInRequestRaw(reqBody []byte, account *Account) bool {
	if account != nil && account.UsesOpenAICodexProtocol() && !s.isOpenAIWSStoreRecoveryAllowed(account) {
		return true
	}
	if len(reqBody) == 0 {
		return false
	}
	storeValue := gjson.GetBytes(reqBody, "store")
	if !storeValue.Exists() {
		return false
	}
	if storeValue.Type != gjson.True && storeValue.Type != gjson.False {
		return false
	}
	return !storeValue.Bool()
}

func (s *OpenAIGatewayService) openAIWSStoreDisabledConnMode() string {
	if s == nil || s.cfg == nil {
		return openAIWSStoreDisabledConnModeStrict
	}
	mode := strings.ToLower(strings.TrimSpace(s.cfg.Gateway.OpenAIWS.StoreDisabledConnMode))
	switch mode {
	case openAIWSStoreDisabledConnModeStrict, openAIWSStoreDisabledConnModeAdaptive, openAIWSStoreDisabledConnModeOff:
		return mode
	case "":
		// 兼容旧配置：仅配置了布尔开关时按旧语义推导。
		if s.cfg.Gateway.OpenAIWS.StoreDisabledForceNewConn {
			return openAIWSStoreDisabledConnModeStrict
		}
		return openAIWSStoreDisabledConnModeOff
	default:
		return openAIWSStoreDisabledConnModeStrict
	}
}

func shouldForceNewConnOnStoreDisabled(mode, lastFailureReason string) bool {
	switch mode {
	case openAIWSStoreDisabledConnModeOff:
		return false
	case openAIWSStoreDisabledConnModeAdaptive:
		reason := strings.TrimPrefix(strings.TrimSpace(lastFailureReason), "prewarm_")
		switch reason {
		case "policy_violation", "message_too_big", "auth_failed", "write_request", "write":
			return true
		default:
			return false
		}
	default:
		return true
	}
}

func dropPreviousResponseIDFromRawPayload(payload []byte) ([]byte, bool, error) {
	return dropPreviousResponseIDFromRawPayloadWithDeleteFn(payload, sjson.DeleteBytes)
}

func dropPreviousResponseIDFromRawPayloadWithDeleteFn(
	payload []byte,
	deleteFn func([]byte, string) ([]byte, error),
) ([]byte, bool, error) {
	if len(payload) == 0 {
		return payload, false, nil
	}
	if !gjson.GetBytes(payload, "previous_response_id").Exists() {
		return payload, false, nil
	}
	if deleteFn == nil {
		deleteFn = sjson.DeleteBytes
	}

	updated := payload
	for i := 0; i < openAIWSMaxPrevResponseIDDeletePasses &&
		gjson.GetBytes(updated, "previous_response_id").Exists(); i++ {
		next, err := deleteFn(updated, "previous_response_id")
		if err != nil {
			return payload, false, err
		}
		updated = next
	}
	return updated, !gjson.GetBytes(updated, "previous_response_id").Exists(), nil
}

func setPreviousResponseIDToRawPayload(payload []byte, previousResponseID string) ([]byte, error) {
	normalizedPrevID := strings.TrimSpace(previousResponseID)
	if len(payload) == 0 || normalizedPrevID == "" {
		return payload, nil
	}
	updated, err := sjson.SetBytes(payload, "previous_response_id", normalizedPrevID)
	if err == nil {
		return updated, nil
	}

	var reqBody map[string]any
	if unmarshalErr := json.Unmarshal(payload, &reqBody); unmarshalErr != nil {
		return nil, err
	}
	reqBody["previous_response_id"] = normalizedPrevID
	rebuilt, marshalErr := json.Marshal(reqBody)
	if marshalErr != nil {
		return nil, marshalErr
	}
	return rebuilt, nil
}

func shouldInferIngressFunctionCallOutputPreviousResponseID(
	storeDisabled bool,
	turn int,
	signals ToolContinuationSignals,
	currentPreviousResponseID string,
	expectedPreviousResponseID string,
) bool {
	if !storeDisabled || turn <= 1 || !signals.HasFunctionCallOutput {
		return false
	}
	if strings.TrimSpace(currentPreviousResponseID) != "" {
		return false
	}
	if signals.HasFunctionCallOutputMissingCallID {
		return false
	}
	// If the client already sent the actual tool-call context, treat this as
	// a full replay / self-contained continuation payload rather than
	// downgrading it into an inferred delta continuation. item_reference alone
	// is not enough on the store=false WS path: it still needs a valid prior
	// response anchor so upstream can resolve the referenced function_call.
	if signals.HasToolCallContext {
		return false
	}
	return strings.TrimSpace(expectedPreviousResponseID) != ""
}

func alignStoreDisabledPreviousResponseID(
	payload []byte,
	expectedPreviousResponseID string,
) ([]byte, bool, error) {
	if len(payload) == 0 {
		return payload, false, nil
	}
	expected := strings.TrimSpace(expectedPreviousResponseID)
	if expected == "" {
		return payload, false, nil
	}
	current := openAIWSPayloadStringFromRaw(payload, "previous_response_id")
	if current == "" || current == expected {
		return payload, false, nil
	}

	withoutPrev, removed, dropErr := dropPreviousResponseIDFromRawPayload(payload)
	if dropErr != nil {
		return payload, false, dropErr
	}
	if !removed {
		return payload, false, nil
	}
	updated, setErr := setPreviousResponseIDToRawPayload(withoutPrev, expected)
	if setErr != nil {
		return payload, false, setErr
	}
	return updated, true, nil
}

func cloneOpenAIWSPayloadBytes(payload []byte) []byte {
	if len(payload) == 0 {
		return nil
	}
	cloned := make([]byte, len(payload))
	copy(cloned, payload)
	return cloned
}

func cloneOpenAIWSRawMessages(items []json.RawMessage) []json.RawMessage {
	if items == nil {
		return nil
	}
	cloned := make([]json.RawMessage, 0, len(items))
	for idx := range items {
		cloned = append(cloned, json.RawMessage(cloneOpenAIWSPayloadBytes(items[idx])))
	}
	return cloned
}

// Replay ownership invariant: a json.RawMessage body placed in a replay sequence is
// immutable and shared by every holder. Headers (the slice of items) must not be
// appended in place across holders, so a save point that combines history with a
// delta allocates a new header via combineOpenAIWSReplayItems.

// combineOpenAIWSReplayItems returns history followed by delta in a new header array.
// Bodies are shared, not copied.
func combineOpenAIWSReplayItems(history, delta []json.RawMessage) []json.RawMessage {
	if len(delta) == 0 {
		return history
	}
	combined := make([]json.RawMessage, 0, len(history)+len(delta))
	combined = append(combined, history...)
	return append(combined, delta...)
}

// openAIWSRawMessageFromResult returns a subslice of parent when value was parsed from
// parent at value.Index. It falls back to a copy when the index does not match.
func openAIWSRawMessageFromResult(parent []byte, value gjson.Result) json.RawMessage {
	idx := value.Index
	if idx > 0 && idx+len(value.Raw) <= len(parent) && string(parent[idx:idx+len(value.Raw)]) == value.Raw {
		return json.RawMessage(parent[idx : idx+len(value.Raw)])
	}
	return json.RawMessage(value.Raw)
}

func normalizeOpenAIWSJSONForCompare(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("json is empty")
	}
	var decoded any
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return nil, err
	}
	return json.Marshal(decoded)
}

func normalizeOpenAIWSJSONForCompareOrRaw(raw []byte) []byte {
	normalized, err := normalizeOpenAIWSJSONForCompare(raw)
	if err != nil {
		return bytes.TrimSpace(raw)
	}
	return normalized
}

func normalizeOpenAIWSPayloadWithoutInputAndPreviousResponseID(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, errors.New("payload is empty")
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return nil, err
	}
	delete(decoded, "input")
	delete(decoded, "previous_response_id")
	// Codex changes transport-only metadata for every response.create. These fields
	// do not alter the context referenced by previous_response_id and are excluded
	// from Codex's own websocket reuse comparison.
	delete(decoded, "client_metadata")
	delete(decoded, "stream_options")
	// Official Codex prewarms a connection with generate=false, then omits the
	// field on the business request that continues from the prewarm response.
	// Only normalize false so a meaningful generate=true change remains visible.
	if generate, ok := decoded["generate"].(bool); ok && !generate {
		delete(decoded, "generate")
	}
	return json.Marshal(decoded)
}

func openAIWSExtractNormalizedInputSequence(payload []byte) ([]json.RawMessage, bool, error) {
	if len(payload) == 0 {
		return nil, false, nil
	}
	// The returned bodies share payload memory (zero-copy) under the replay ownership invariant.
	inputValue := gjson.Get(openAIWSPayloadStringView(payload), "input")
	if !inputValue.Exists() {
		return nil, false, nil
	}
	if inputValue.Type == gjson.JSON {
		if inputValue.IsArray() {
			// gjson parses leniently. Validate the whole array once, so malformed input
			// still fails as it did with json.Unmarshal.
			arrayRaw := openAIWSRawMessageFromResult(payload, inputValue)
			if !json.Valid(arrayRaw) {
				return nil, true, errors.New("input array json is invalid")
			}
			elems := inputValue.Array()
			items := make([]json.RawMessage, 0, len(elems))
			for _, elem := range elems {
				items = append(items, openAIWSRawMessageFromResult(payload, elem))
			}
			return items, true, nil
		}
		objRaw := openAIWSRawMessageFromResult(payload, inputValue)
		if !json.Valid(objRaw) {
			return nil, true, errors.New("input object json is invalid")
		}
		return []json.RawMessage{objRaw}, true, nil
	}
	if inputValue.Type == gjson.String {
		encoded, _ := json.Marshal(inputValue.String())
		return []json.RawMessage{encoded}, true, nil
	}
	return []json.RawMessage{openAIWSRawMessageFromResult(payload, inputValue)}, true, nil
}

func openAIWSInputIsPrefixExtended(previousPayload, currentPayload []byte) (bool, error) {
	previousItems, previousExists, prevErr := openAIWSExtractNormalizedInputSequence(previousPayload)
	if prevErr != nil {
		return false, prevErr
	}
	currentItems, currentExists, currentErr := openAIWSExtractNormalizedInputSequence(currentPayload)
	if currentErr != nil {
		return false, currentErr
	}
	if !previousExists && !currentExists {
		return true, nil
	}
	if !previousExists {
		return len(currentItems) == 0, nil
	}
	if !currentExists {
		return len(previousItems) == 0, nil
	}
	if len(currentItems) < len(previousItems) {
		return false, nil
	}

	for idx := range previousItems {
		previousNormalized := normalizeOpenAIWSJSONForCompareOrRaw(previousItems[idx])
		currentNormalized := normalizeOpenAIWSJSONForCompareOrRaw(currentItems[idx])
		if !bytes.Equal(previousNormalized, currentNormalized) {
			return false, nil
		}
	}
	return true, nil
}

func openAIWSRawItemsHasPrefix(items []json.RawMessage, prefix []json.RawMessage) bool {
	if len(prefix) == 0 {
		return true
	}
	if len(items) < len(prefix) {
		return false
	}
	for idx := range prefix {
		// Fast path: byte-identical items are equal after normalization, so skip the
		// decode/encode round trip when a client resends history verbatim.
		if bytes.Equal(bytes.TrimSpace(prefix[idx]), bytes.TrimSpace(items[idx])) {
			continue
		}
		previousNormalized := normalizeOpenAIWSJSONForCompareOrRaw(prefix[idx])
		currentNormalized := normalizeOpenAIWSJSONForCompareOrRaw(items[idx])
		if !bytes.Equal(previousNormalized, currentNormalized) {
			return false
		}
	}
	return true
}

func openAIWSRawItemsHasFunctionCallOutput(items []json.RawMessage) bool {
	for _, item := range items {
		if isCodexToolCallOutputItemType(gjson.GetBytes(item, "type").String()) {
			return true
		}
	}
	return false
}

func sanitizeOpenAIWSHistoricalReplayToolCalls(
	previousItems []json.RawMessage,
	currentItems []json.RawMessage,
) []json.RawMessage {
	if len(previousItems) == 0 {
		return previousItems
	}
	outputCallIDs := make(map[string]struct{})
	collectOutputCallIDs := func(items []json.RawMessage) {
		for _, item := range items {
			if !isCodexToolCallOutputItemType(gjson.GetBytes(item, "type").String()) {
				continue
			}
			if callID := strings.TrimSpace(gjson.GetBytes(item, "call_id").String()); callID != "" {
				outputCallIDs[callID] = struct{}{}
			}
		}
	}
	collectOutputCallIDs(previousItems)
	collectOutputCallIDs(currentItems)

	sanitized := make([]json.RawMessage, 0, len(previousItems))
	for _, item := range previousItems {
		if isCodexToolCallContextItemType(gjson.GetBytes(item, "type").String()) {
			callID := strings.TrimSpace(gjson.GetBytes(item, "call_id").String())
			if _, paired := outputCallIDs[callID]; !paired {
				continue
			}
		}
		sanitized = append(sanitized, item)
	}
	return sanitized
}

func openAIWSRawPayloadHasToolCallOutput(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	input := gjson.GetBytes(payload, "input")
	if !input.Exists() {
		return false
	}
	if input.IsArray() {
		for _, item := range input.Array() {
			if isCodexToolCallOutputItemType(item.Get("type").String()) {
				return true
			}
		}
		return false
	}
	if input.Type == gjson.JSON {
		return isCodexToolCallOutputItemType(input.Get("type").String())
	}
	return false
}

func openAIWSHTTPBridgeNeedsReplay(payload []byte, previousResponseID string) bool {
	if previousResponseID != "" {
		return true
	}
	coverage := AnalyzeToolCallOutputContextCoverageBytes(payload)
	return coverage.HasFunctionCallOutput && !coverage.ContextCoversAllCallIDs
}

func buildOpenAIWSReplayInputSequence(
	previousFullInput []json.RawMessage,
	previousFullInputExists bool,
	currentPayload []byte,
	hasPreviousResponseID bool,
) ([]json.RawMessage, bool, error) {
	currentItems, currentExists, currentErr := openAIWSExtractNormalizedInputSequence(currentPayload)
	if currentErr != nil {
		return nil, false, currentErr
	}
	if !hasPreviousResponseID {
		return currentItems, currentExists, nil
	}
	if !previousFullInputExists {
		return currentItems, currentExists, nil
	}
	// Recognize a resent history prefix before filtering it. Comparing only
	// against filtered history can append the entire original history again,
	// restoring the dropped calls and duplicating the surviving pairs.
	resentFullHistory := openAIWSRawItemsHasPrefix(currentItems, previousFullInput)
	if resentFullHistory {
		currentItems = currentItems[len(previousFullInput):]
	}
	previousFullInput = sanitizeOpenAIWSHistoricalReplayToolCalls(previousFullInput, currentItems)
	// A client can also resend the already cleaned history.
	if !resentFullHistory && len(previousFullInput) > 0 && openAIWSRawItemsHasPrefix(currentItems, previousFullInput) {
		return currentItems, true, nil
	}
	if !currentExists || len(currentItems) == 0 {
		return previousFullInput, true, nil
	}
	return combineOpenAIWSReplayItems(previousFullInput, currentItems), true, nil
}

func setOpenAIWSPayloadInputSequence(
	payload []byte,
	fullInput []json.RawMessage,
	fullInputExists bool,
) ([]byte, error) {
	if !fullInputExists {
		return payload, nil
	}
	// Preserve [] vs null semantics when input exists but is empty.
	inputForMarshal := fullInput
	if inputForMarshal == nil {
		inputForMarshal = []json.RawMessage{}
	}
	inputRaw, marshalErr := json.Marshal(inputForMarshal)
	if marshalErr != nil {
		return nil, marshalErr
	}
	return sjson.SetRawBytes(payload, "input", inputRaw)
}

// canReplayOpenAIWSInputSequence cheaply determines whether fullInput has
// complete tool-call context coverage without marshaling the accumulated replay
// history into a JSON document on every turn (V12-R55 / V12-R93).
func canReplayOpenAIWSInputSequence(fullInput []json.RawMessage, fullInputExists bool) bool {
	if !fullInputExists {
		return false
	}
	var outputs map[string]struct{}
	var contexts map[string]struct{}
	for _, raw := range fullInput {
		item := gjson.ParseBytes(raw)
		typ := item.Get("type").String()
		switch {
		case isCodexToolCallOutputItemType(typ):
			id := strings.TrimSpace(item.Get("call_id").String())
			if id == "" {
				return false
			}
			if outputs == nil {
				outputs = make(map[string]struct{})
			}
			outputs[id] = struct{}{}
		case isCodexToolCallContextItemType(typ):
			if id := strings.TrimSpace(item.Get("call_id").String()); id != "" {
				if contexts == nil {
					contexts = make(map[string]struct{})
				}
				contexts[id] = struct{}{}
			}
		case typ == "item_reference":
			if id := strings.TrimSpace(item.Get("id").String()); id != "" {
				if contexts == nil {
					contexts = make(map[string]struct{})
				}
				contexts[id] = struct{}{}
			}
		}
	}
	for id := range outputs {
		if _, ok := contexts[id]; !ok {
			return false
		}
	}
	return true
}

func buildOpenAIWSCurrentTurnRetryPayload(
	payload []byte,
	fullInput []json.RawMessage,
	fullInputExists bool,
	originalModel string,
) ([]byte, bool, error) {
	if !fullInputExists {
		return nil, false, nil
	}
	retryPayload, err := setOpenAIWSPayloadInputSequence(cloneOpenAIWSPayloadBytes(payload), fullInput, true)
	if err != nil {
		return nil, false, err
	}
	retryPayload = RemovePreviousResponseIDFromBody(retryPayload)
	if model := strings.TrimSpace(originalModel); model != "" {
		retryPayload, err = sjson.SetBytes(retryPayload, "model", model)
		if err != nil {
			return nil, false, err
		}
	}
	coverage := AnalyzeToolCallOutputContextCoverageBytes(retryPayload)
	if coverage.HasFunctionCallOutput && !coverage.ContextCoversAllCallIDs {
		return nil, false, nil
	}
	return retryPayload, true, nil
}

// extractOpenAIWSContextWindowID extracts the Codex context window identifier
// from client_metadata.x-codex-window-id (or embedded turn metadata JSON).
func extractOpenAIWSContextWindowID(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	view := openAIWSPayloadStringView(payload)
	for _, path := range []string{
		"client_metadata.x-codex-window-id",
		"client_metadata.window_id",
		"client_metadata.window-id",
	} {
		if val := strings.TrimSpace(gjson.Get(view, path).String()); val != "" {
			return val
		}
	}
	turnMeta := gjson.Get(view, "client_metadata."+openAIWSTurnMetadataHeader)
	if !turnMeta.Exists() {
		return ""
	}
	var metaJSON string
	switch turnMeta.Type {
	case gjson.String:
		metaJSON = strings.TrimSpace(turnMeta.String())
	case gjson.JSON:
		metaJSON = strings.TrimSpace(turnMeta.Raw)
	}
	if metaJSON == "" || !gjson.Valid(metaJSON) {
		return ""
	}
	for _, path := range []string{
		"x-codex-window-id",
		"window_id",
		"window-id",
		"context_window_id",
		"turn_metadata.window_id",
		"turn_metadata.x-codex-window-id",
	} {
		if val := strings.TrimSpace(gjson.Get(metaJSON, path).String()); val != "" {
			return val
		}
	}
	return ""
}

func extractOpenAIWSContextWindowIDFromHeaders(headers http.Header) string {
	if headers == nil {
		return ""
	}
	for _, hdr := range []string{"x-codex-window-id", "window-id"} {
		if v := strings.TrimSpace(headers.Get(hdr)); v != "" {
			return v
		}
	}
	if raw := strings.TrimSpace(headers.Get(openAIWSTurnMetadataHeader)); raw != "" && gjson.Valid(raw) {
		for _, path := range []string{"x-codex-window-id", "window_id", "window-id", "context_window_id"} {
			if val := strings.TrimSpace(gjson.Get(raw, path).String()); val != "" {
				return val
			}
		}
	}
	return ""
}

// normalizeOpenAIWSContextWindowBoundary detects Codex context-window rollovers
// via client_metadata or embedded turn metadata (V12-R76). When the window ID
// changes from a non-empty previousWindowID to a different non-empty window ID,
// stale previous_response_id continuation is broken — unless the turn carries
// an intact tool-call continuation chain (unresolved function_call_output that
// still depends on previous_response_id).
func normalizeOpenAIWSContextWindowBoundary(payload []byte, previousWindowID string) ([]byte, string, bool) {
	prev := strings.TrimSpace(previousWindowID)
	current := extractOpenAIWSContextWindowID(payload)
	effectiveWindowID := prev
	if current != "" {
		effectiveWindowID = current
	}
	if prev == "" || current == "" || current == prev {
		return payload, effectiveWindowID, false
	}
	if strings.TrimSpace(openAIWSPayloadStringFromRaw(payload, "previous_response_id")) == "" {
		return payload, effectiveWindowID, false
	}
	coverage := AnalyzeToolCallOutputContextCoverageBytes(payload)
	if coverage.HasFunctionCallOutput && !coverage.ContextCoversAllCallIDs {
		return payload, effectiveWindowID, false
	}
	updated, removed, err := dropPreviousResponseIDFromRawPayload(cloneOpenAIWSPayloadBytes(payload))
	if err != nil || !removed {
		return payload, effectiveWindowID, false
	}
	return updated, effectiveWindowID, true
}

func shouldKeepIngressPreviousResponseID(
	previousPayload []byte,
	currentPayload []byte,
	lastTurnResponseID string,
	hasFunctionCallOutput bool,
) (bool, string, error) {
	if hasFunctionCallOutput {
		return true, "has_function_call_output", nil
	}
	currentPreviousResponseID := strings.TrimSpace(openAIWSPayloadStringFromRaw(currentPayload, "previous_response_id"))
	if currentPreviousResponseID == "" {
		return false, "missing_previous_response_id", nil
	}
	expectedPreviousResponseID := strings.TrimSpace(lastTurnResponseID)
	if expectedPreviousResponseID == "" {
		return false, "missing_last_turn_response_id", nil
	}
	if currentPreviousResponseID != expectedPreviousResponseID {
		return false, "previous_response_id_mismatch", nil
	}
	if len(previousPayload) == 0 {
		return false, "missing_previous_turn_payload", nil
	}

	previousComparable, previousComparableErr := normalizeOpenAIWSPayloadWithoutInputAndPreviousResponseID(previousPayload)
	if previousComparableErr != nil {
		return false, "non_input_compare_error", previousComparableErr
	}
	currentComparable, currentComparableErr := normalizeOpenAIWSPayloadWithoutInputAndPreviousResponseID(currentPayload)
	if currentComparableErr != nil {
		return false, "non_input_compare_error", currentComparableErr
	}
	if !bytes.Equal(previousComparable, currentComparable) {
		return false, "non_input_changed", nil
	}
	return true, "strict_incremental_ok", nil
}

type openAIWSIngressPreviousTurnStrictState struct {
	nonInputComparable []byte
}

func buildOpenAIWSIngressPreviousTurnStrictState(payload []byte) (*openAIWSIngressPreviousTurnStrictState, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	nonInputComparable, nonInputErr := normalizeOpenAIWSPayloadWithoutInputAndPreviousResponseID(payload)
	if nonInputErr != nil {
		return nil, nonInputErr
	}
	return &openAIWSIngressPreviousTurnStrictState{
		nonInputComparable: nonInputComparable,
	}, nil
}

func shouldKeepIngressPreviousResponseIDWithStrictState(
	previousState *openAIWSIngressPreviousTurnStrictState,
	currentPayload []byte,
	lastTurnResponseID string,
	hasFunctionCallOutput bool,
) (bool, string, error) {
	if hasFunctionCallOutput {
		return true, "has_function_call_output", nil
	}
	currentPreviousResponseID := strings.TrimSpace(openAIWSPayloadStringFromRaw(currentPayload, "previous_response_id"))
	if currentPreviousResponseID == "" {
		return false, "missing_previous_response_id", nil
	}
	expectedPreviousResponseID := strings.TrimSpace(lastTurnResponseID)
	if expectedPreviousResponseID == "" {
		return false, "missing_last_turn_response_id", nil
	}
	if currentPreviousResponseID != expectedPreviousResponseID {
		return false, "previous_response_id_mismatch", nil
	}
	if previousState == nil {
		return false, "missing_previous_turn_payload", nil
	}

	currentComparable, currentComparableErr := normalizeOpenAIWSPayloadWithoutInputAndPreviousResponseID(currentPayload)
	if currentComparableErr != nil {
		return false, "non_input_compare_error", currentComparableErr
	}
	if !bytes.Equal(previousState.nonInputComparable, currentComparable) {
		return false, "non_input_changed", nil
	}
	return true, "strict_incremental_ok", nil
}

func (s *OpenAIGatewayService) forwardOpenAIWSV2(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	reqBody map[string]any,
	token string,
	decision OpenAIWSProtocolDecision,
	isCodexCLI bool,
	reqStream bool,
	originalModel string,
	mappedModel string,
	startTime time.Time,
	attempt int,
	lastFailureReason string,
	agentTaskRecoveryTried *bool,
) (*OpenAIForwardResult, error) {
	if s == nil || account == nil {
		return nil, wrapOpenAIWSFallback("invalid_state", errors.New("service or account is nil"))
	}

	wsURL, err := s.buildOpenAIResponsesWSURL(account)
	if err != nil {
		return nil, wrapOpenAIWSFallback("build_ws_url", err)
	}
	wsHost := "-"
	wsPath := "-"
	if parsed, parseErr := url.Parse(wsURL); parseErr == nil && parsed != nil {
		if h := strings.TrimSpace(parsed.Host); h != "" {
			wsHost = normalizeOpenAIWSLogValue(h)
		}
		if p := strings.TrimSpace(parsed.Path); p != "" {
			wsPath = normalizeOpenAIWSLogValue(p)
		}
	}
	logOpenAIWSModeDebug(
		"dial_target account_id=%d account_type=%s ws_host=%s ws_path=%s",
		account.ID,
		account.Type,
		wsHost,
		wsPath,
	)

	payload := s.buildOpenAIWSCreatePayload(reqBody, account)
	payloadStrategy, removedKeys := applyOpenAIWSRetryPayloadStrategy(payload, attempt)
	previousResponseID := openAIWSPayloadString(payload, "previous_response_id")
	previousResponseIDKind := ClassifyOpenAIPreviousResponseIDKind(previousResponseID)
	promptCacheKey := openAIWSPayloadString(payload, "prompt_cache_key")
	_, hasTools := payload["tools"]
	debugEnabled := isOpenAIWSModeDebugEnabled()
	payloadBytes := -1
	resolvePayloadBytes := func() int {
		if payloadBytes >= 0 {
			return payloadBytes
		}
		payloadBytes = len(payloadAsJSONBytes(payload))
		return payloadBytes
	}
	streamValue := "-"
	if raw, ok := payload["stream"]; ok {
		streamValue = normalizeOpenAIWSLogValue(strings.TrimSpace(fmt.Sprintf("%v", raw)))
	}
	turnState := ""
	turnMetadata := ""
	if c != nil && c.Request != nil {
		turnState = strings.TrimSpace(c.GetHeader(openAIWSTurnStateHeader))
		turnMetadata = strings.TrimSpace(c.GetHeader(openAIWSTurnMetadataHeader))
	}
	setOpenAIWSTurnMetadata(payload, turnMetadata)
	// 应用设备指纹收敛体改写（WS v2 也支持）
	applyStagedCodexFingerprintClientMetadata(c, account, payload)
	payloadEventType := openAIWSPayloadString(payload, "type")
	if payloadEventType == "" {
		payloadEventType = "response.create"
	}
	if s.shouldEmitOpenAIWSPayloadSchema(attempt) {
		logOpenAIWSModeInfo(
			"[debug] payload_schema account_id=%d attempt=%d event=%s payload_keys=%s payload_bytes=%d payload_key_sizes=%s input_summary=%s stream=%s payload_strategy=%s removed_keys=%s has_previous_response_id=%v has_prompt_cache_key=%v has_tools=%v",
			account.ID,
			attempt,
			payloadEventType,
			normalizeOpenAIWSLogValue(strings.Join(sortedKeys(payload), ",")),
			resolvePayloadBytes(),
			normalizeOpenAIWSLogValue(summarizeOpenAIWSPayloadKeySizes(payload, openAIWSPayloadKeySizeTopN)),
			normalizeOpenAIWSLogValue(summarizeOpenAIWSInput(payload["input"])),
			streamValue,
			normalizeOpenAIWSLogValue(payloadStrategy),
			normalizeOpenAIWSLogValue(strings.Join(removedKeys, ",")),
			previousResponseID != "",
			promptCacheKey != "",
			hasTools,
		)
	}

	stateStore := s.getOpenAIWSStateStore()
	groupID := getOpenAIGroupIDFromContext(c)
	sessionHash := openAIHTTPWSExecutionScope(c, payloadAsJSONBytes(reqBody))
	if turnState == "" && stateStore != nil && sessionHash != "" {
		if savedTurnState, ok := stateStore.GetSessionTurnState(groupID, sessionHash); ok {
			turnState = savedTurnState
		}
	}
	preferredConnID := ""
	if stateStore != nil && previousResponseID != "" {
		if connID, ok := stateStore.GetResponseConn(previousResponseID); ok {
			preferredConnID = connID
		}
	}
	storeDisabled := s.isOpenAIWSStoreDisabledInRequest(reqBody, account)
	if stateStore != nil && storeDisabled && previousResponseID == "" && sessionHash != "" {
		if connID, ok := stateStore.GetSessionConn(groupID, sessionHash); ok {
			preferredConnID = connID
		}
	}
	storeDisabledConnMode := s.openAIWSStoreDisabledConnMode()
	forceNewConnByPolicy := shouldForceNewConnOnStoreDisabled(storeDisabledConnMode, lastFailureReason)
	forceNewConn := forceNewConnByPolicy && storeDisabled && previousResponseID == "" && sessionHash != "" && preferredConnID == ""
	wsHeaders, sessionResolution := s.buildOpenAIWSHeaders(
		c, account, token, decision, isCodexCLI, turnState, turnMetadata, promptCacheKey,
		openAIWSPayloadString(payload, "model"),
		openAIWSPayloadString(payload, "service_tier"),
	)
	logOpenAIWSModeDebug(
		"acquire_start account_id=%d account_type=%s transport=%s preferred_conn_id=%s has_previous_response_id=%v session_hash=%s has_turn_state=%v turn_state_len=%d has_turn_metadata=%v turn_metadata_len=%d store_disabled=%v store_disabled_conn_mode=%s retry_last_reason=%s force_new_conn=%v header_user_agent=%s header_openai_beta=%s header_originator=%s header_accept_language=%s header_session_id=%s header_conversation_id=%s session_id_source=%s conversation_id_source=%s has_prompt_cache_key=%v has_chatgpt_account_id=%v has_authorization=%v has_session_id=%v has_conversation_id=%v proxy_enabled=%v",
		account.ID,
		account.Type,
		normalizeOpenAIWSLogValue(string(decision.Transport)),
		truncateOpenAIWSLogValue(preferredConnID, openAIWSIDValueMaxLen),
		previousResponseID != "",
		truncateOpenAIWSLogValue(sessionHash, 12),
		turnState != "",
		len(turnState),
		turnMetadata != "",
		len(turnMetadata),
		storeDisabled,
		normalizeOpenAIWSLogValue(storeDisabledConnMode),
		truncateOpenAIWSLogValue(lastFailureReason, openAIWSLogValueMaxLen),
		forceNewConn,
		openAIWSHeaderValueForLog(wsHeaders, "user-agent"),
		openAIWSHeaderValueForLog(wsHeaders, "openai-beta"),
		openAIWSHeaderValueForLog(wsHeaders, "originator"),
		openAIWSHeaderValueForLog(wsHeaders, "accept-language"),
		openAIWSHeaderValueForLog(wsHeaders, "session_id"),
		openAIWSHeaderValueForLog(wsHeaders, "conversation_id"),
		normalizeOpenAIWSLogValue(sessionResolution.SessionSource),
		normalizeOpenAIWSLogValue(sessionResolution.ConversationSource),
		promptCacheKey != "",
		hasOpenAIWSHeader(wsHeaders, "chatgpt-account-id"),
		hasOpenAIWSHeader(wsHeaders, "authorization"),
		hasOpenAIWSHeader(wsHeaders, "session_id"),
		hasOpenAIWSHeader(wsHeaders, "conversation_id"),
		account.ProxyID != nil && account.Proxy != nil,
	)

	acquireCtx, acquireCancel := context.WithTimeout(ctx, s.openAIWSAcquireTimeout())
	defer acquireCancel()

	lease, err := s.getOpenAIWSConnPool().Acquire(acquireCtx, openAIWSAcquireRequest{
		Account: account,
		WSURL:   wsURL,
		Headers: wsHeaders,
		HeadersFactory: func(factoryCtx context.Context, headers http.Header) (http.Header, error) {
			return s.refreshOpenAIAgentIdentityHeaders(factoryCtx, account, headers)
		},
		PreferredConnID: preferredConnID,
		ForceNewConn:    forceNewConn,
		ProxyURL: func() string {
			if account.ProxyID != nil && account.Proxy != nil {
				return account.Proxy.URL()
			}
			return ""
		}(),
	})
	if err != nil {
		var agentDialErr *openAIWSDialError
		if s.isAgentIdentityAccount(ctx, account) && errors.As(err, &agentDialErr) && isAgentIdentityTaskInvalidWSDialError(agentDialErr) && agentTaskRecoveryTried != nil && !*agentTaskRecoveryTried {
			*agentTaskRecoveryTried = true
			if recoveryErr := s.recoverAgentIdentityTask(ctx, account, account.GetCredential("task_id")); recoveryErr != nil {
				return nil, fmt.Errorf("agent identity task recovery failed: %w", recoveryErr)
			}
			return nil, &agentIdentityTaskRecoveredError{}
		}
		dialStatus, dialClass, dialCloseStatus, dialCloseReason, dialRespServer, dialRespVia, dialRespCFRay, dialRespReqID := summarizeOpenAIWSDialError(err)
		logOpenAIWSModeInfo(
			"acquire_fail account_id=%d account_type=%s transport=%s reason=%s dial_status=%d dial_class=%s dial_close_status=%s dial_close_reason=%s dial_resp_server=%s dial_resp_via=%s dial_resp_cf_ray=%s dial_resp_x_request_id=%s cause=%s preferred_conn_id=%s force_new_conn=%v ws_host=%s ws_path=%s proxy_enabled=%v",
			account.ID,
			account.Type,
			normalizeOpenAIWSLogValue(string(decision.Transport)),
			normalizeOpenAIWSLogValue(classifyOpenAIWSAcquireError(err)),
			dialStatus,
			dialClass,
			dialCloseStatus,
			truncateOpenAIWSLogValue(SanitizeOpsErrorText(dialCloseReason), openAIWSHeaderValueMaxLen),
			dialRespServer,
			dialRespVia,
			dialRespCFRay,
			summarizeOptionalOpenAIWSIdentifierForLog(dialRespReqID),
			truncateOpenAIWSLogValue(SanitizeOpsErrorText(err.Error()), openAIWSLogValueMaxLen),
			truncateOpenAIWSLogValue(preferredConnID, openAIWSIDValueMaxLen),
			forceNewConn,
			wsHost,
			wsPath,
			account.ProxyID != nil && account.Proxy != nil,
		)
		var dialErr *openAIWSDialError
		if errors.As(err, &dialErr) && dialErr != nil {
			if dialErr.StatusCode == http.StatusTooManyRequests {
				s.persistOpenAIWSRateLimitSignal(ctx, account, dialErr.ResponseHeaders, nil, "rate_limit_exceeded", "rate_limit_error", strings.TrimSpace(err.Error()), mappedModel)
			}
			if account.Platform == PlatformOpenAI && IsOpenAITeamWorkspaceDeactivated(dialErr.StatusCode, dialErr.ResponseBody) {
				s.handleOpenAIAccountUpstreamError(ctx, account, dialErr.StatusCode, dialErr.ResponseHeaders, dialErr.ResponseBody, mappedModel)
				return nil, &UpstreamFailoverError{StatusCode: dialErr.StatusCode, ResponseBody: append([]byte(nil), dialErr.ResponseBody...), ResponseHeaders: cloneHeader(dialErr.ResponseHeaders)}
			}
		}
		return nil, wrapOpenAIWSFallback(classifyOpenAIWSAcquireError(err), err)
	}
	// cleanExit 标记正常终端事件退出，此时上游不会再发送帧，连接可安全归还复用。
	// 所有异常路径（读写错误、error 事件等）已在各自分支中提前调用 MarkBroken/AbortAndMarkBroken，
	// 取消或 drain 路径必须强制 abort 避免 5 秒礼貌关闭握手阻塞。
	cleanExit := false
	clientDisconnected := false
	defer func() {
		if !cleanExit {
			if clientDisconnected || (ctx != nil && ctx.Err() != nil) {
				lease.AbortAndMarkBroken()
			} else {
				lease.MarkBroken()
			}
		}
		lease.Release()
	}()
	connID := strings.TrimSpace(lease.ConnID())
	logOpenAIWSModeDebug(
		"connected account_id=%d account_type=%s transport=%s conn_id=%s conn_reused=%v conn_idle_ms=%d conn_age_ms=%d upstream_pings=%d conn_pick_ms=%d queue_wait_ms=%d has_previous_response_id=%v",
		account.ID,
		account.Type,
		normalizeOpenAIWSLogValue(string(decision.Transport)),
		connID,
		lease.Reused(),
		lease.IdleBefore().Milliseconds(),
		lease.AgeBefore().Milliseconds(),
		lease.UpstreamPingCount(),
		lease.ConnPickDuration().Milliseconds(),
		lease.QueueWaitDuration().Milliseconds(),
		previousResponseID != "",
	)
	if previousResponseID != "" {
		logOpenAIWSModeInfo(
			"continuation_probe account_id=%d account_type=%s conn_id=%s previous_response_id=%s previous_response_id_kind=%s preferred_conn_id=%s conn_reused=%v store_disabled=%v session_hash=%s header_session_id=%s header_conversation_id=%s session_id_source=%s conversation_id_source=%s has_turn_state=%v turn_state_len=%d has_prompt_cache_key=%v",
			account.ID,
			account.Type,
			truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
			summarizeHeaderValueForLog(previousResponseID),
			normalizeOpenAIWSLogValue(previousResponseIDKind),
			truncateOpenAIWSLogValue(preferredConnID, openAIWSIDValueMaxLen),
			lease.Reused(),
			storeDisabled,
			truncateOpenAIWSLogValue(sessionHash, 12),
			openAIWSHeaderValueForLog(wsHeaders, "session_id"),
			openAIWSHeaderValueForLog(wsHeaders, "conversation_id"),
			normalizeOpenAIWSLogValue(sessionResolution.SessionSource),
			normalizeOpenAIWSLogValue(sessionResolution.ConversationSource),
			turnState != "",
			len(turnState),
			promptCacheKey != "",
		)
	}
	if c != nil {
		SetOpsLatencyMs(c, OpsOpenAIWSConnPickMsKey, lease.ConnPickDuration().Milliseconds())
		SetOpsLatencyMs(c, OpsOpenAIWSQueueWaitMsKey, lease.QueueWaitDuration().Milliseconds())
		c.Set(OpsOpenAIWSConnReusedKey, lease.Reused())
		if connID != "" {
			c.Set(OpsOpenAIWSConnIDKey, connID)
		}
	}

	handshakeTurnState := strings.TrimSpace(lease.HandshakeHeader(openAIWSTurnStateHeader))
	logOpenAIWSModeDebug(
		"handshake account_id=%d conn_id=%s has_turn_state=%v turn_state_len=%d",
		account.ID,
		connID,
		handshakeTurnState != "",
		len(handshakeTurnState),
	)
	if handshakeTurnState != "" {
		if stateStore != nil && sessionHash != "" {
			stateStore.BindSessionTurnState(groupID, sessionHash, handshakeTurnState, s.openAIWSSessionStickyTTL())
		}
		if c != nil {
			c.Header(http.CanonicalHeaderKey(openAIWSTurnStateHeader), handshakeTurnState)
		}
	}

	if err := s.performOpenAIWSGeneratePrewarm(
		ctx,
		lease,
		decision,
		payload,
		previousResponseID,
		reqBody,
		account,
		stateStore,
		groupID,
	); err != nil {
		return nil, err
	}

	if err := lease.WriteJSONWithContextTimeout(ctx, payload, s.openAIWSWriteTimeout()); err != nil {
		if ctx != nil && ctx.Err() != nil {
			lease.AbortAndMarkBroken()
		} else {
			lease.MarkBroken()
		}
		logOpenAIWSModeInfo(
			"write_request_fail account_id=%d conn_id=%s cause=%s payload_bytes=%d",
			account.ID,
			connID,
			truncateOpenAIWSLogValue(err.Error(), openAIWSLogValueMaxLen),
			resolvePayloadBytes(),
		)
		return nil, wrapOpenAIWSFallback("write_request", err)
	}
	if debugEnabled {
		logOpenAIWSModeDebug(
			"write_request_sent account_id=%d conn_id=%s stream=%v payload_bytes=%d previous_response_id=%s",
			account.ID,
			connID,
			reqStream,
			resolvePayloadBytes(),
			summarizeHeaderValueForLog(previousResponseID),
		)
	}

	usage := &OpenAIUsage{}
	imageCounter := newOpenAIImageOutputCounter()
	var firstTokenMs *int
	responseID := ""
	var finalResponse []byte
	wroteDownstream := false
	needModelReplace := originalModel != mappedModel
	var mappedModelBytes []byte
	if needModelReplace && mappedModel != "" {
		mappedModelBytes = []byte(mappedModel)
	}
	bufferedStreamEvents := make([][]byte, 0, 4)
	eventCount := 0
	tokenEventCount := 0
	terminalEventCount := 0
	bufferedEventCount := 0
	flushedBufferedEventCount := 0
	firstEventType := ""
	lastEventType := ""

	var flusher http.Flusher
	if reqStream {
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), http.Header{}, s.responseHeaderFilter)
		}
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")
		f, ok := c.Writer.(http.Flusher)
		if !ok {
			lease.MarkBroken()
			return nil, wrapOpenAIWSFallback("streaming_not_supported", errors.New("streaming not supported"))
		}
		flusher = f
	}

	var cancelDrainDeadline time.Time
	defer func() {
		if clientDisconnected {
			lease.AbortAndMarkBroken()
		}
	}()
	enterCancelDrain := func() {
		if clientDisconnected {
			return
		}
		clientDisconnected = true
		cancelDrainDeadline = time.Now().Add(openAIWSCancelDrainTimeout)
	}
	flushBatchSize := s.openAIWSEventFlushBatchSize()
	flushInterval := s.openAIWSEventFlushInterval()
	pendingFlushEvents := 0
	lastFlushAt := time.Now()
	flushStreamWriter := func(force bool) {
		if clientDisconnected || flusher == nil || pendingFlushEvents <= 0 {
			return
		}
		if !force && flushBatchSize > 1 && pendingFlushEvents < flushBatchSize {
			if flushInterval <= 0 || time.Since(lastFlushAt) < flushInterval {
				return
			}
		}
		flusher.Flush()
		pendingFlushEvents = 0
		lastFlushAt = time.Now()
	}
	emitStreamMessage := func(message []byte, forceFlush bool) {
		if clientDisconnected {
			return
		}
		s.noteOpenAICodexTurnStateProvenance(c, account)
		frame := make([]byte, 0, len(message)+8)
		frame = append(frame, "data: "...)
		frame = append(frame, message...)
		frame = append(frame, '\n', '\n')
		_, wErr := c.Writer.Write(frame)
		if wErr == nil {
			wroteDownstream = true
			pendingFlushEvents++
			flushStreamWriter(forceFlush)
			return
		}
		enterCancelDrain()
		logger.LegacyPrintf("service.openai_gateway", "[OpenAI WS Mode] client disconnected, continue draining upstream: account=%d", account.ID)
	}
	flushBufferedStreamEvents := func(reason string) {
		if len(bufferedStreamEvents) == 0 {
			return
		}
		flushed := len(bufferedStreamEvents)
		for _, buffered := range bufferedStreamEvents {
			emitStreamMessage(buffered, false)
		}
		bufferedStreamEvents = bufferedStreamEvents[:0]
		flushStreamWriter(true)
		flushedBufferedEventCount += flushed
		if debugEnabled {
			logOpenAIWSModeDebug(
				"buffer_flush account_id=%d conn_id=%s reason=%s flushed=%d total_flushed=%d client_disconnected=%v",
				account.ID,
				connID,
				truncateOpenAIWSLogValue(reason, openAIWSLogValueMaxLen),
				flushed,
				flushedBufferedEventCount,
				clientDisconnected,
			)
		}
	}

	readTimeout := s.openAIWSReadTimeout()
	var pendingDocuments [][]byte

	for {
		var message []byte
		var readErr error
		if len(pendingDocuments) > 0 {
			message, pendingDocuments = pendingDocuments[0], pendingDocuments[1:]
		} else if clientDisconnected {
			remaining := time.Until(cancelDrainDeadline)
			if remaining <= 0 {
				break
			}
			message, readErr = lease.ReadMessageWithContextTimeout(context.WithoutCancel(ctx), remaining)
		} else {
			message, readErr = lease.ReadMessageWithContextTimeoutKeepOpenOnCancel(ctx, readTimeout)
			if readErr != nil && errors.Is(ctx.Err(), context.Canceled) &&
				!isOpenAIWSSessionPreempted(ctx) &&
				!errors.Is(context.Cause(ctx), ErrOpenAIWSIngressLeaseLost) {
				enterCancelDrain()
				if remaining := time.Until(cancelDrainDeadline); remaining > 0 {
					message, readErr = lease.ReadMessageWithContextTimeout(context.WithoutCancel(ctx), remaining)
				}
			}
		}
		if readErr != nil {
			if clientDisconnected {
				// Cancellation drain has strict precedence over pre-output
				// fallback/failover and must abort without a 5s polite close
				// handshake (V12-R54 / V12-R73).
				lease.AbortAndMarkBroken()
				break
			}
			lease.MarkBroken()
			closeStatus, closeReason := summarizeOpenAIWSReadCloseError(readErr)
			logOpenAIWSModeInfo(
				"read_fail account_id=%d conn_id=%s wrote_downstream=%v close_status=%s close_reason=%s cause=%s events=%d token_events=%d terminal_events=%d buffered_pending=%d buffered_flushed=%d first_event=%s last_event=%s",
				account.ID,
				connID,
				wroteDownstream,
				closeStatus,
				closeReason,
				truncateOpenAIWSLogValue(readErr.Error(), openAIWSLogValueMaxLen),
				eventCount,
				tokenEventCount,
				terminalEventCount,
				len(bufferedStreamEvents),
				flushedBufferedEventCount,
				truncateOpenAIWSLogValue(firstEventType, openAIWSLogValueMaxLen),
				truncateOpenAIWSLogValue(lastEventType, openAIWSLogValueMaxLen),
			)
			if !wroteDownstream {
				return nil, wrapOpenAIWSFallback(classifyOpenAIWSReadFallbackReason(readErr), readErr)
			}
			setOpsUpstreamError(c, 0, sanitizeUpstreamErrorMessage(readErr.Error()), "")
			return nil, fmt.Errorf("openai ws read event: %w", readErr)
		}

		if !json.Valid(message) {
			documents, repaired := splitOpenAIConcatenatedJSONDocuments(message)
			if !repaired {
				if clientDisconnected {
					lease.AbortAndMarkBroken()
					break
				}
				lease.MarkBroken()
				if !wroteDownstream {
					return nil, wrapOpenAIWSFallback("invalid_event_json", errors.New("upstream websocket returned malformed Responses event JSON"))
				}
				return nil, errors.New("upstream websocket returned malformed Responses event JSON after downstream output")
			}
			message, pendingDocuments = documents[0], documents[1:]
		}

		eventType, eventResponseID, responseField := parseOpenAIWSEventEnvelope(message)
		if eventType == "response.output_item.done" || eventType == "response.completed" || eventType == "response.done" {
			if normalized, changed := normalizeCompletedImageGenerationStatus(message); changed {
				message = normalized
				// The saved non-streaming response must use the normalized output too.
				_, _, responseField = parseOpenAIWSEventEnvelope(message)
			}
		}
		if eventType == "" {
			continue
		}
		eventCount++
		if firstEventType == "" {
			firstEventType = eventType
		}
		lastEventType = eventType

		if responseID == "" && eventResponseID != "" {
			responseID = eventResponseID
		}

		isTokenEvent := isOpenAIWSTokenEvent(eventType)
		if isTokenEvent {
			tokenEventCount++
		}
		isTerminalEvent := isOpenAIWSTerminalEvent(eventType)
		if isTerminalEvent {
			terminalEventCount++
		}
		if firstTokenMs == nil && isTokenEvent {
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}
		if debugEnabled && shouldLogOpenAIWSEvent(eventCount, eventType) {
			logOpenAIWSModeDebug(
				"event_received account_id=%d conn_id=%s idx=%d type=%s bytes=%d token=%v terminal=%v buffered_pending=%d",
				account.ID,
				connID,
				eventCount,
				truncateOpenAIWSLogValue(eventType, openAIWSLogValueMaxLen),
				len(message),
				isTokenEvent,
				isTerminalEvent,
				len(bufferedStreamEvents),
			)
		}

		if !clientDisconnected {
			if needModelReplace && len(mappedModelBytes) > 0 && openAIWSEventMayContainModel(eventType) && bytes.Contains(message, mappedModelBytes) {
				message = replaceOpenAIWSMessageModel(message, mappedModel, originalModel)
			}
			if openAIWSEventMayContainToolCalls(eventType) && openAIWSMessageLikelyContainsToolCalls(message) {
				if corrected, changed := s.toolCorrector.CorrectToolCallsInSSEBytes(message); changed {
					message = corrected
				}
			}
		}
		parseOpenAIWSEventUsage(eventType, message, usage)
		imageCounter.AddSSEData(message)

		if eventType == "response.failed" {
			if hit, code, msg := detectOpenAICyberPolicy(message); hit {
				MarkOpsCyberPolicy(c, CyberPolicyMark{
					Code:           code,
					Message:        msg,
					Body:           truncateString(string(message), 4096),
					UpstreamStatus: http.StatusOK,
					UpstreamInTok:  usage.InputTokens,
					UpstreamOutTok: usage.OutputTokens,
				})
			}
		}

		if eventType == "error" {
			errCodeRaw, errTypeRaw, errMsgRaw := parseOpenAIWSErrorEventFields(message)
			s.persistOpenAIWSRateLimitSignal(ctx, account, lease.HandshakeHeaders(), message, errCodeRaw, errTypeRaw, errMsgRaw, originalModel)
			errMsg := strings.TrimSpace(errMsgRaw)
			if errMsg == "" {
				errMsg = "Upstream websocket error"
			}
			fallbackReason, canFallback := classifyOpenAIWSErrorEventFromRaw(errCodeRaw, errTypeRaw, errMsgRaw)
			errCode, errType, errMessage := summarizeOpenAIWSErrorEventFieldsFromRaw(errCodeRaw, errTypeRaw, errMsgRaw)
			logOpenAIWSModeInfo(
				"error_event account_id=%d conn_id=%s idx=%d fallback_reason=%s can_fallback=%v err_code=%s err_type=%s err_message=%s",
				account.ID,
				connID,
				eventCount,
				truncateOpenAIWSLogValue(fallbackReason, openAIWSLogValueMaxLen),
				canFallback,
				errCode,
				errType,
				errMessage,
			)
			if fallbackReason == "previous_response_not_found" {
				logOpenAIWSModeInfo(
					"previous_response_not_found_diag account_id=%d account_type=%s conn_id=%s previous_response_id=%s previous_response_id_kind=%s response_id=%s event_idx=%d req_stream=%v store_disabled=%v conn_reused=%v session_hash=%s header_session_id=%s header_conversation_id=%s session_id_source=%s conversation_id_source=%s has_turn_state=%v turn_state_len=%d has_prompt_cache_key=%v err_code=%s err_type=%s err_message=%s",
					account.ID,
					account.Type,
					connID,
					summarizeHeaderValueForLog(previousResponseID),
					normalizeOpenAIWSLogValue(previousResponseIDKind),
					summarizeHeaderValueForLog(responseID),
					eventCount,
					reqStream,
					storeDisabled,
					lease.Reused(),
					truncateOpenAIWSLogValue(sessionHash, 12),
					openAIWSHeaderValueForLog(wsHeaders, "session_id"),
					openAIWSHeaderValueForLog(wsHeaders, "conversation_id"),
					normalizeOpenAIWSLogValue(sessionResolution.SessionSource),
					normalizeOpenAIWSLogValue(sessionResolution.ConversationSource),
					turnState != "",
					len(turnState),
					promptCacheKey != "",
					errCode,
					errType,
					errMessage,
				)
			}
			// error 事件后连接不再可复用，避免回池后污染下一请求。
			if clientDisconnected {
				lease.AbortAndMarkBroken()
				break
			}
			lease.MarkBroken()
			if !wroteDownstream && canFallback {
				return nil, wrapOpenAIWSFallback(fallbackReason, errors.New(errMsg))
			}
			statusCode := openAIWSErrorHTTPStatusFromRaw(errCodeRaw, errTypeRaw)
			setOpsUpstreamError(c, statusCode, sanitizeUpstreamErrorMessage(errMsg), "")
			markOpenAIWSTurnFailure(c, errType, errCode, errMsg, statusCode)
			if reqStream {
				flushBufferedStreamEvents("error_event")
				emitStreamMessage(message, true)
			}
			if !reqStream {
				c.JSON(statusCode, gin.H{
					"error": gin.H{
						"type":    "upstream_error",
						"message": errMsg,
					},
				})
			}
			return nil, fmt.Errorf("openai ws error event: %s", errMsg)
		}

		if reqStream {
			// 在首个 token 前先缓冲事件（如 response.created），
			// 以便上游早期断连时仍可安全回退到 HTTP，不给下游发送半截流。
			shouldBuffer := firstTokenMs == nil && !isTokenEvent && !isTerminalEvent
			if shouldBuffer {
				buffered := make([]byte, len(message))
				copy(buffered, message)
				bufferedStreamEvents = append(bufferedStreamEvents, buffered)
				bufferedEventCount++
				if debugEnabled && shouldLogOpenAIWSBufferedEvent(bufferedEventCount) {
					logOpenAIWSModeDebug(
						"buffer_enqueue account_id=%d conn_id=%s idx=%d event_idx=%d event_type=%s buffer_size=%d",
						account.ID,
						connID,
						bufferedEventCount,
						eventCount,
						truncateOpenAIWSLogValue(eventType, openAIWSLogValueMaxLen),
						len(bufferedStreamEvents),
					)
				}
			} else {
				flushBufferedStreamEvents(eventType)
				emitStreamMessage(message, isTerminalEvent)
			}
		} else {
			if responseField.Exists() && responseField.Type == gjson.JSON {
				finalResponse = []byte(responseField.Raw)
			}
		}

		if isTerminalEvent {
			// The completed turn is authoritative, but a trailing event or
			// client disconnect makes this connection unsafe to reuse.
			if clientDisconnected {
				lease.AbortAndMarkBroken()
				cleanExit = false
			} else {
				cleanExit = len(pendingDocuments) == 0
			}
			break
		}
	}

	if !reqStream {
		if clientDisconnected && len(finalResponse) == 0 {
			return &OpenAIForwardResult{
				RequestID:             responseID,
				Usage:                 *usage,
				Model:                 originalModel,
				UpstreamModel:         mappedModel,
				ImageCount:            imageCounter.Count(),
				ImageOutputSizes:      imageCounter.Sizes(),
				ServiceTier:           extractOpenAIServiceTier(reqBody),
				ReasoningEffort:       extractOpenAIReasoningEffort(reqBody, firstNonEmpty(mappedModel, originalModel)),
				Stream:                reqStream,
				OpenAIWSMode:          true,
				ClientDisconnect:      true,
				UpstreamTerminalEvent: normalizeOpenAIWSTerminalEvent(lastEventType),
				ResponseHeaders:       cloneHeader(lease.HandshakeHeaders()),
				Duration:              time.Since(startTime),
				FirstTokenMs:          firstTokenMs,
			}, nil
		}
		if len(finalResponse) == 0 {
			logOpenAIWSModeInfo(
				"missing_final_response account_id=%d conn_id=%s events=%d token_events=%d terminal_events=%d wrote_downstream=%v",
				account.ID,
				connID,
				eventCount,
				tokenEventCount,
				terminalEventCount,
				wroteDownstream,
			)
			if !wroteDownstream {
				return nil, wrapOpenAIWSFallback("missing_final_response", errors.New("no terminal response payload"))
			}
			return nil, errors.New("ws finished without final response")
		}

		if needModelReplace {
			finalResponse = s.replaceModelInResponseBody(finalResponse, mappedModel, originalModel)
		}
		finalResponse = s.correctToolCallsInResponseBody(finalResponse)
		populateOpenAIUsageFromResponseJSON(finalResponse, usage)
		if responseID == "" {
			responseID = strings.TrimSpace(gjson.GetBytes(finalResponse, "id").String())
		}

		s.noteOpenAICodexTurnStateProvenance(c, account)
		c.Data(http.StatusOK, "application/json", finalResponse)
	} else {
		flushStreamWriter(true)
	}

	if responseID != "" && stateStore != nil {
		ttl := s.openAIWSResponseStickyTTL()
		logOpenAIWSBindResponseAccountWarn(groupID, account.ID, responseID, stateStore.BindResponseAccount(ctx, groupID, responseID, account.ID, ttl))
		stateStore.BindResponseConn(responseID, lease.ConnID(), ttl)
	}
	if stateStore != nil && storeDisabled && sessionHash != "" {
		stateStore.BindSessionConn(groupID, sessionHash, lease.ConnID(), s.openAIWSSessionStickyTTL())
	}
	firstTokenMsValue := -1
	if firstTokenMs != nil {
		firstTokenMsValue = *firstTokenMs
	}
	logOpenAIWSModeDebug(
		"completed account_id=%d conn_id=%s response_id=%s stream=%v duration_ms=%d events=%d token_events=%d terminal_events=%d buffered_events=%d buffered_flushed=%d first_event=%s last_event=%s first_token_ms=%d wrote_downstream=%v client_disconnected=%v",
		account.ID,
		connID,
		summarizeHeaderValueForLog(strings.TrimSpace(responseID)),
		reqStream,
		time.Since(startTime).Milliseconds(),
		eventCount,
		tokenEventCount,
		terminalEventCount,
		bufferedEventCount,
		flushedBufferedEventCount,
		truncateOpenAIWSLogValue(firstEventType, openAIWSLogValueMaxLen),
		truncateOpenAIWSLogValue(lastEventType, openAIWSLogValueMaxLen),
		firstTokenMsValue,
		wroteDownstream,
		clientDisconnected,
	)

	return &OpenAIForwardResult{
		RequestID:        responseID,
		Usage:            *usage,
		Model:            originalModel,
		UpstreamModel:    mappedModel,
		ImageCount:       imageCounter.Count(),
		ImageOutputSizes: imageCounter.Sizes(),
		ServiceTier:      extractOpenAIServiceTier(reqBody),
		ReasoningEffort:  extractOpenAIReasoningEffort(reqBody, firstNonEmpty(mappedModel, originalModel)),
		Stream:                reqStream,
		OpenAIWSMode:          true,
		ClientDisconnect:      clientDisconnected,
		UpstreamTerminalEvent: normalizeOpenAIWSTerminalEvent(lastEventType),
		ResponseHeaders:       cloneHeader(lease.HandshakeHeaders()),
		Duration:              time.Since(startTime),
		FirstTokenMs:          firstTokenMs,
	}, nil
}

// ProxyResponsesWebSocketFromClient 处理客户端入站 WebSocket（OpenAI Responses WS Mode）并转发到上游。
// 当前实现按“单请求 -> 终止事件 -> 下一请求”的顺序代理，适配 Codex CLI 的 turn 模式。
func (s *OpenAIGatewayService) ProxyResponsesWebSocketFromClient(
	ctx context.Context,
	c *gin.Context,
	clientConn *coderws.Conn,
	account *Account,
	token string,
	firstClientMessage []byte,
	hooks *OpenAIWSIngressHooks,
) (retErr error) {
	firstTurnStartedAt := time.Now()
	if s == nil {
		return errors.New("service is nil")
	}
	if c == nil {
		return errors.New("gin context is nil")
	}
	if clientConn == nil {
		return errors.New("client websocket is nil")
	}
	if account == nil {
		return errors.New("account is nil")
	}
	if err := validateOpenAIWSBearerToken(account, token); err != nil {
		return err
	}

	ctx, cleanupPreemption, _ := s.BeginOpenAIWSIngressSessionPreemptionWithClient(ctx, c, account, firstClientMessage, clientConn)
	defer cleanupPreemption()
	defer func() {
		if isOpenAIWSSessionPreempted(ctx) {
			retErr = errOpenAIWSSessionPreempted
		}
	}()
	if compaction := ParseOpenAIWSCompactionContext(firstClientMessage, c.Request.Header); compaction.NativeResponses {
		MarkOpenAINativeCompactionV2(c)
	}

	// 预取一次 OpenAI Fast Policy settings，绑定到 ctx，让该 WS session
	// 内所有帧的 evaluateOpenAIFastPolicy 调用复用同一份快照，避免每帧
	// 进入 DB / settingRepo。Trade-off 见 withOpenAIFastPolicyContext 注释。
	if s.settingService != nil {
		if settings, err := s.settingService.GetOpenAIFastPolicySettings(ctx); err == nil && settings != nil {
			ctx = withOpenAIFastPolicyContext(ctx, settings)
		}
	}

	wsDecision := s.getOpenAIWSProtocolResolver().Resolve(account)
	forceHTTPBridge := account.Platform == PlatformGrok || s.shouldBridgeOpenAIWSHTTPFirstFrame(account, firstClientMessage, len(firstClientMessage))
	modeRouterV2Enabled := s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled
	ingressMode := OpenAIWSIngressModeCtxPool
	if modeRouterV2Enabled && !forceHTTPBridge {
		ingressMode = account.ResolveOpenAIResponsesWebSocketV2Mode(s.cfg.Gateway.OpenAIWS.IngressModeDefault)
		if ingressMode == OpenAIWSIngressModeOff {
			return NewOpenAIWSClientCloseError(
				coderws.StatusPolicyViolation,
				"websocket mode is disabled for this account",
				nil,
			)
		}
		switch ingressMode {
		case OpenAIWSIngressModePassthrough:
			if wsDecision.Transport != OpenAIUpstreamTransportResponsesWebsocketV2 {
				return fmt.Errorf("websocket ingress requires ws_v2 transport, got=%s", wsDecision.Transport)
			}
			// 首轮准入由握手路径完成；后续 response.create 会在写入上游前
			// 依次回调 BeforeRequest 和 BeforeTurn，并在终止或失败时回调
			// AfterTurn，从而覆盖 turn 级利润复核、定价冻结和并发槽位释放。
			return s.proxyResponsesWebSocketV2Passthrough(
				ctx,
				c,
				clientConn,
				account,
				token,
				firstClientMessage,
				firstTurnStartedAt,
				hooks,
				wsDecision,
			)
		case OpenAIWSIngressModeHTTPBridge:
			forceHTTPBridge = true
		case OpenAIWSIngressModeCtxPool, OpenAIWSIngressModeShared, OpenAIWSIngressModeDedicated:
			// continue
		default:
			return NewOpenAIWSClientCloseError(
				coderws.StatusPolicyViolation,
				"websocket mode only supports ctx_pool/passthrough/http_bridge",
				nil,
			)
		}
	}
	if !forceHTTPBridge && wsDecision.Transport != OpenAIUpstreamTransportResponsesWebsocketV2 {
		return fmt.Errorf("websocket ingress requires ws_v2 transport, got=%s", wsDecision.Transport)
	}
	dedicatedMode := modeRouterV2Enabled && ingressMode == OpenAIWSIngressModeDedicated

	wsURL := ""
	wsHost := "-"
	wsPath := "-"
	if forceHTTPBridge {
		wsHost = "xai-http-bridge"
		wsPath = "/v1/responses"
	} else {
		var err error
		wsURL, err = s.buildOpenAIResponsesWSURL(account)
		if err != nil {
			return fmt.Errorf("build ws url: %w", err)
		}
		if parsedURL, parseErr := url.Parse(wsURL); parseErr == nil && parsedURL != nil {
			wsHost = normalizeOpenAIWSLogValue(parsedURL.Host)
			wsPath = normalizeOpenAIWSLogValue(parsedURL.Path)
		}
	}
	debugEnabled := isOpenAIWSModeDebugEnabled()

	type openAIWSClientPayload struct {
		payloadRaw           []byte
		rawForHash           []byte
		promptCacheKey       string
		previousResponseID   string
		clientRequestedModel string
		channelResolvedModel string
		upstreamAccountModel string
		imageBillingModel    string
		imageSizeTier        string
		imageInputSize       string
		payloadBytes         int
	}

	applyPayloadMutation := func(current []byte, path string, value any) ([]byte, error) {
		next, err := sjson.SetBytes(current, path, value)
		if err == nil {
			return next, nil
		}

		// 仅在确实需要修改 payload 且 sjson 失败时，退回 map 路径确保兼容性。
		payload := make(map[string]any)
		if unmarshalErr := json.Unmarshal(current, &payload); unmarshalErr != nil {
			return nil, err
		}
		switch path {
		case "type", "model":
			payload[path] = value
		case "client_metadata." + openAIWSTurnMetadataHeader:
			setOpenAIWSTurnMetadata(payload, fmt.Sprintf("%v", value))
		default:
			return nil, err
		}
		rebuilt, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			return nil, marshalErr
		}
		return rebuilt, nil
	}

	parseClientPayload := func(raw []byte, attachHandshakeMetadata, deferOrphanOutputCleanup bool, inheritedModel string) (openAIWSClientPayload, error) {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "empty websocket request payload", nil)
		}
		if !gjson.ValidBytes(trimmed) {
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", errors.New("invalid json"))
		}
		if compaction := ParseOpenAIWSCompactionContext(trimmed, nil); compaction.NativeResponses && s.settingService != nil && !s.settingService.IsOpenAIRemoteCompactionV2Enabled(ctx) {
			eventBytes, _ := json.Marshal(map[string]any{
				"type": "error",
				"error": map[string]string{
					"code":    "remote_compaction_v2_disabled",
					"message": "OpenAI Remote Compaction V2 is temporarily disabled",
				},
			})
			if len(eventBytes) > 0 {
				writeCtx, cancel := newOpenAIWSDownstreamWriteContext(ctx, hooks, s.openAIWSWriteTimeout())
				_ = clientConn.Write(writeCtx, coderws.MessageText, eventBytes)
				cancel()
			}
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(
				coderws.StatusTryAgainLater,
				"remote_compaction_v2_disabled",
				nil,
			)
		}

		values := gjson.GetManyBytes(trimmed, "type", "model", "prompt_cache_key", "previous_response_id")
		eventType := strings.TrimSpace(values[0].String())
		normalized := trimmed
		switch eventType {
		case "":
			eventType = "response.create"
			next, setErr := applyPayloadMutation(normalized, "type", eventType)
			if setErr != nil {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", setErr)
			}
			normalized = next
		case "response.create":
		case "response.append":
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(
				coderws.StatusPolicyViolation,
				"response.append is not supported in ws v2; use response.create with previous_response_id",
				nil,
			)
		default:
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(
				coderws.StatusPolicyViolation,
				fmt.Sprintf("unsupported websocket request type: %s", eventType),
				nil,
			)
		}

		modelField := values[1]
		var parsedModel string
		modelInherited := false
		if !modelField.Exists() {
			if fallback := strings.TrimSpace(inheritedModel); fallback != "" {
				parsedModel = fallback
				modelInherited = true
			}
		} else {
			if modelField.Type != gjson.String {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(
					coderws.StatusPolicyViolation,
					"model must be a non-empty string in response.create payload",
					nil,
				)
			}
			parsedModel = strings.TrimSpace(modelField.String())
			if parsedModel == "" {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(
					coderws.StatusPolicyViolation,
					"model must be a non-empty string in response.create payload",
					nil,
				)
			}
		}
		if parsedModel == "" {
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(
				coderws.StatusPolicyViolation,
				"model is required in response.create payload",
				nil,
			)
		}
		// Maintain immutable separation between client-requested public model,
		// channel-resolved model, and account-specific upstream model (V12-R72/R93).
		channelResolvedModel := parsedModel
		clientRequestedModel := parsedModel
		if attachHandshakeMetadata && hooks != nil && strings.TrimSpace(hooks.InitialRequestModel) != "" {
			clientRequestedModel = strings.TrimSpace(hooks.InitialRequestModel)
		}
		promptCacheKey := strings.TrimSpace(values[2].String())
		previousResponseID := strings.TrimSpace(values[3].String())
		previousResponseIDKind := ClassifyOpenAIPreviousResponseIDKind(previousResponseID)
		if previousResponseID != "" && previousResponseIDKind == OpenAIPreviousResponseIDKindMessageID {
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(
				coderws.StatusPolicyViolation,
				"previous_response_id must be a response.id (resp_*), not a message id",
				nil,
			)
		}
		// The upgrade header describes only the first response.create. Codex can
		// reuse the downstream socket for later turns with different roles, so
		// copying it to every frame would pin the connection to the first turn
		// (commonly prewarm).
		if turnMetadata := strings.TrimSpace(c.GetHeader(openAIWSTurnMetadataHeader)); attachHandshakeMetadata && turnMetadata != "" {
			next, setErr := applyPayloadMutation(normalized, "client_metadata."+openAIWSTurnMetadataHeader, turnMetadata)
			if setErr != nil {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", setErr)
			}
			normalized = next
		}
		upstreamModel := normalizeOpenAIModelForUpstream(account, account.GetMappedModel(channelResolvedModel))
		SetOpsAccountID(c, account.ID)
		SetOpsUpstreamModel(c, upstreamModel)
		if upstreamModel != channelResolvedModel || modelInherited {
			next, setErr := applyPayloadMutation(normalized, "model", upstreamModel)
			if setErr != nil {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", setErr)
			}
			normalized = next
		}
		originalModel := clientRequestedModel
		// 工具 Schema 净化与 HTTP 路径共用同一入口：WS 每轮 response.create
		// 都会重放 tools，坏 schema 不修就会在会话里每轮触发 400。
		if compatiblePayload, _, compatErr := normalizeOpenAIResponsesCompatibilityBodyWithOptions(normalized, account, openAIResponsesCompatibilityOptions{
			ResponsesLite: isOpenAIResponsesLiteWebSocketPayload(normalized),
			// A continuation relies on previous_response_id for the tool call
			// context, so its lone function_call_output is not an orphan.
			DeferOrphanOutputCleanup: deferOrphanOutputCleanup || previousResponseID != "",
		}); compatErr != nil {
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", compatErr)
		} else {
			normalized = compatiblePayload
		}
		imagePermissionIntent := IsImageGenerationPermissionIntent(openAIResponsesEndpoint, originalModel, normalized)
		groupAllowsImageGeneration := GroupAllowsImageGeneration(apiKeyGroup(getAPIKeyFromContext(c)))
		if imagePermissionIntent && !groupAllowsImageGeneration {
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, ImageGenerationPermissionMessage(), nil)
		}
		if !groupAllowsImageGeneration {
			stripped, didStrip, stripErr := stripOpenAIImageGenerationToolDeclarationsFromBody(normalized)
			if stripErr != nil {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", stripErr)
			}
			if didStrip {
				normalized = stripped
			}
		} else if isOpenAIImageGenerationModel(upstreamModel) {
			updated, didNormalize, normalizeErr := normalizeOpenAIResponsesImageGenerationToolsInBody(normalized, upstreamModel)
			if normalizeErr != nil {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", normalizeErr)
			}
			if didNormalize {
				normalized = updated
			}
		}
		// Codex 客户端 hosted image_generation 注入（与 HTTP 路径同源，官方
		// sub2api 在 WS ingress 也做同样处理）。WS 每轮 response.create 都要
		// 重放注入结果，否则第二轮就退回“本机没有 image_gen”。
		wsIsCodexCLI := openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) ||
			(s.cfg != nil && s.cfg.Gateway.ForceCodexCLI)
		// 账号级“全部屏蔽”策略：与 HTTP 路径同源，剥离客户端自带的
		// image_generation 工具声明及指向它的 tool_choice。官方 f385cdceb 在
		// WS ingress 也做同样处理；关闭桥接注入由下面的 policy 判断负责。
		if wsIsCodexCLI && account.CodexImageGenerationExplicitToolPolicy() == codexImageGenerationExplicitToolPolicyStrip {
			stripped, didStrip, stripErr := stripOpenAIImageGenerationToolDeclarationsFromBody(normalized)
			if stripErr != nil {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", stripErr)
			}
			if didStrip {
				normalized = stripped
				logOpenAIWSModeInfo("ingress_ws_codex_image_tool_stripped_by_policy account_id=%d", account.ID)
			}
		}
		if wsIsCodexCLI && groupAllowsImageGeneration &&
			account.CodexImageGenerationExplicitToolPolicy() != codexImageGenerationExplicitToolPolicyStrip &&
			!isOpenAIResponsesLiteWebSocketPayload(normalized) &&
			s.isCodexImageGenerationBridgeEnabled(ctx, account, getAPIKeyFromContext(c)) {
			payloadMap := make(map[string]any)
			if decodeErr := decodeOpenAIJSONUseNumber(normalized, &payloadMap); decodeErr != nil {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", decodeErr)
			}
			bridgeModified := false
			if ensureOpenAIResponsesImageGenerationTool(payloadMap) {
				bridgeModified = true
			}
			if ensureOpenAIResponsesImageGenerationToolChoiceAuto(payloadMap) {
				bridgeModified = true
			}
			if normalizeOpenAIResponsesImageGenerationTools(payloadMap) {
				bridgeModified = true
			}
			if applyCodexImageGenerationBridgeInstructions(payloadMap) {
				bridgeModified = true
			}
			if bridgeModified {
				rebuilt, marshalErr := json.Marshal(payloadMap)
				if marshalErr != nil {
					return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", marshalErr)
				}
				normalized = rebuilt
			}
		}
		imageIntent := IsImageGenerationIntent(openAIResponsesEndpoint, originalModel, normalized)
		imageBillingModel := ""
		imageSizeTier := ""
		imageInputSize := ""
		if imageIntent {
			var imageCfgErr error
			imageCfg, imageCfgErr := resolveOpenAIResponsesImageBillingConfigDetailedFromBody(normalized, originalModel)
			if imageCfgErr != nil {
				return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, imageCfgErr.Error(), imageCfgErr)
			}
			imageBillingModel = imageCfg.Model
			imageSizeTier = imageCfg.SizeTier
			imageInputSize = imageCfg.InputSize
		}

		// Apply OpenAI Fast Policy on the response.create frame using the same
		// evaluator/normalize/scope rules as the HTTP entrypoints. This is the
		// single integration point for all WS ingress turns (first + follow-up
		// frames flow through here).
		//
		// Model fallback: parseClientPayload above rejects any frame whose
		// "model" field is missing (line ~2493-2500), so by the time we
		// reach this point upstreamModel is always derived from a non-empty
		// per-frame model. The capturedSessionModel fallback used in the
		// passthrough adapter is therefore not needed in this path.
		policyApplied, blocked, policyErr := s.applyOpenAIFastPolicyToWSResponseCreate(ctx, account, upstreamModel, normalized)
		if policyErr != nil {
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", policyErr)
		}
		if blocked != nil {
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
			// Send a Realtime-style error event to the client first, then
			// signal the handler to close the connection with PolicyViolation.
			// We intentionally do NOT forward this frame upstream.
			//
			// coder/websocket@v1.8.14 Conn.Write is synchronous and flushes
			// the underlying bufio writer before returning (write.go:42 →
			// 307-311), and the subsequent close handshake re-acquires the
			// same writeFrameMu, so the error event is guaranteed to reach
			// the kernel send buffer before any close frame is queued.
			eventBytes := buildOpenAIFastPolicyBlockedWSEvent(blocked)
			if eventBytes != nil {
				writeCtx, cancel := newOpenAIWSDownstreamWriteContext(ctx, hooks, s.openAIWSWriteTimeout())
				_ = clientConn.Write(writeCtx, coderws.MessageText, eventBytes)
				cancel()
			}
			return openAIWSClientPayload{}, NewOpenAIWSClientCloseError(
				coderws.StatusPolicyViolation,
				blocked.Message,
				blocked,
			)
		}
		normalized = policyApplied

		return openAIWSClientPayload{
			payloadRaw:           normalized,
			rawForHash:           trimmed,
			promptCacheKey:       promptCacheKey,
			previousResponseID:   previousResponseID,
			clientRequestedModel: clientRequestedModel,
			channelResolvedModel: channelResolvedModel,
			upstreamAccountModel: upstreamModel,
			imageBillingModel:    imageBillingModel,
			imageSizeTier:        imageSizeTier,
			imageInputSize:       imageInputSize,
			payloadBytes:         len(normalized),
		}, nil
	}

	// applyBeforeRequestHook runs hooks.BeforeRequest for turn > 1 without ever
	// overwriting clientRequestedModel with channel- or account-mapped models.
	// If BeforeRequest rewrites the payload model via channel mapping, account
	// mapping is re-applied once onto channelResolvedModel (V12-R72 / V12-R93).
	applyBeforeRequestHook := func(
		turn int,
		payload []byte,
		clientRequestedModel string,
		channelResolvedModel string,
		upstreamAccountModel string,
	) ([]byte, string, string, error) {
		if turn <= 1 || hooks == nil || hooks.BeforeRequest == nil {
			return payload, channelResolvedModel, upstreamAccountModel, nil
		}
		updatedPayload, hookErr := hooks.BeforeRequest(turn, payload, clientRequestedModel)
		if hookErr != nil {
			return nil, channelResolvedModel, upstreamAccountModel, hookErr
		}
		if updatedPayload == nil {
			return payload, channelResolvedModel, upstreamAccountModel, nil
		}
		postHookModel := strings.TrimSpace(gjson.GetBytes(updatedPayload, "model").String())
		if postHookModel != "" && postHookModel != upstreamAccountModel {
			channelResolvedModel = postHookModel
			upstreamAccountModel = normalizeOpenAIModelForUpstream(account, account.GetMappedModel(channelResolvedModel))
			if upstreamAccountModel != "" && upstreamAccountModel != postHookModel {
				if next, setErr := applyPayloadMutation(updatedPayload, "model", upstreamAccountModel); setErr == nil {
					updatedPayload = next
				}
			}
			SetOpsUpstreamModel(c, upstreamAccountModel)
		}
		return updatedPayload, channelResolvedModel, upstreamAccountModel, nil
	}

	firstClientMessage, policyErr := applyOpenAIWSReasoningEffortPolicy(firstClientMessage, hooks)
	if policyErr != nil {
		return NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, policyErr.Error(), policyErr)
	}

	firstPayload, err := parseClientPayload(firstClientMessage, true, false, "")
	if err != nil {
		return err
	}
	inheritedModel := firstPayload.clientRequestedModel
	lastContextWindowID := extractOpenAIWSContextWindowID(firstPayload.payloadRaw)
	if lastContextWindowID == "" && c != nil && c.Request != nil {
		lastContextWindowID = extractOpenAIWSContextWindowIDFromHeaders(c.Request.Header)
	}

	useHTTPBridge := forceHTTPBridge || s.shouldBridgeOpenAIWSHTTPFirstFrame(account, firstClientMessage, firstPayload.payloadBytes)
	turnState := strings.TrimSpace(c.GetHeader(openAIWSTurnStateHeader))
	stateStore := s.getOpenAIWSStateStore()
	groupID := getOpenAIGroupIDFromContext(c)
	sessionHash, _ := resolveOpenAIWSExecutionScope(c, firstClientMessage, getAPIKeyIDFromContext(c))
	// lineage 的会话键与粘性路由键分开：客户端未带 session/prompt_cache_key 时
	// 执行域为空，lineage 仍需按首轮内容种子区分会话。
	lineageSessionHash := sessionHash
	if lineageSessionHash == "" {
		lineageSessionHash = s.GenerateSessionHash(c, firstPayload.rawForHash)
	}
	preferredConnID := ""
	storeDisabled := s.isOpenAIWSStoreDisabledInRequestRaw(firstPayload.payloadRaw, account)
	storeDisabledConnMode := s.openAIWSStoreDisabledConnMode()
	// Sticky account affinity may be shared, but an HTTP bridge must not
	// inherit another connection's native WS turn state or socket binding.
	if !useHTTPBridge {
		if turnState == "" && stateStore != nil && sessionHash != "" {
			if savedTurnState, ok := stateStore.GetSessionTurnState(groupID, sessionHash); ok {
				turnState = savedTurnState
			}
		}
		if stateStore != nil && firstPayload.previousResponseID != "" {
			if connID, ok := stateStore.GetResponseConn(firstPayload.previousResponseID); ok {
				preferredConnID = connID
			}
		}
		if stateStore != nil && storeDisabled && firstPayload.previousResponseID == "" && sessionHash != "" {
			if connID, ok := stateStore.GetSessionConn(groupID, sessionHash); ok {
				preferredConnID = connID
			}
		}
	}

	if useHTTPBridge {
		writeBridgeClientMessage := func(message []byte) error {
			writeCtx, cancel := newOpenAIWSDownstreamWriteContext(ctx, hooks, s.openAIWSWriteTimeout())
			defer cancel()
			err := clientConn.Write(writeCtx, coderws.MessageText, message)
			if err != nil && coderws.CloseStatus(err) == -1 {
				if reader := openAIWSClientReaderFromContext(ctx, clientConn); reader != nil {
					if peerErr := reader.ReadErr(); peerErr != nil && coderws.CloseStatus(peerErr) != -1 {
						return peerErr
					}
				}
			}
			return err
		}
		readBridgeClientMessage := func() ([]byte, error) {
			msgType, payload, readErr := readOpenAIWSIngressClientMessage(
				ctx,
				clientConn,
				s.openAIWSIngressInterTurnIdleTimeout(),
				coderws.StatusNormalClosure,
				"websocket idle timeout",
			)
			if readErr != nil {
				return nil, readErr
			}
			if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
				return nil, NewOpenAIWSClientCloseError(
					coderws.StatusPolicyViolation,
					fmt.Sprintf("unsupported websocket client message type: %s", msgType.String()),
					nil,
				)
			}
			return payload, nil
		}

		logOpenAIWSModeInfo(
			"ingress_ws_http_bridge_start account_id=%d account_type=%s payload_bytes=%d threshold_bytes=%d has_session_hash=%v store_disabled=%v",
			account.ID,
			account.Type,
			firstPayload.payloadBytes,
			s.openAIWSHTTPBridgeThresholdBytes(),
			sessionHash != "",
			storeDisabled,
		)
		currentBridgePayload := firstPayload
		grokCacheSeedPayload := firstPayload.payloadRaw
		var bridgeReplayInput []json.RawMessage
		bridgeReplayInputExists := false
		for turn := 1; ; turn++ {
			if turn > 1 && hooks != nil && hooks.BeforeRequest != nil {
				updatedPayload, nextChanModel, nextUpstreamModel, hookErr := applyBeforeRequestHook(
					turn,
					currentBridgePayload.payloadRaw,
					currentBridgePayload.clientRequestedModel,
					currentBridgePayload.channelResolvedModel,
					currentBridgePayload.upstreamAccountModel,
				)
				if hookErr != nil {
					return hookErr
				}
				currentBridgePayload.payloadRaw = updatedPayload
				currentBridgePayload.payloadBytes = len(updatedPayload)
				currentBridgePayload.channelResolvedModel = nextChanModel
				currentBridgePayload.upstreamAccountModel = nextUpstreamModel
			}
			if hooks != nil && hooks.BeforeTurn != nil {
				if hookErr := hooks.BeforeTurn(turn); hookErr != nil {
					return hookErr
				}
			}
			if turnState != "" && c != nil && c.Request != nil {
				c.Request.Header.Set(openAIWSTurnStateHeader, turnState)
			}
			if lineageSessionHash != "" {
				c.Set(openAIWSIngressSessionHashContextKey, lineageSessionHash)
			}
			// 剥离本会话已知失效的加密项，阻断同一失效密文随历史反复触发上游拒绝。
			// 历史序列须同步剥离，否则与已剥离的当前 input 项错位，prefix 复用失配。
			if invalidDigests := s.sessionInvalidEncryptedContentDigests(groupID, lineageSessionHash); len(invalidDigests) > 0 {
				strippedPayload, strippedCount := s.stripSessionInvalidEncryptedContentLogged(
					currentBridgePayload.payloadRaw, invalidDigests, "ingress_ws_http_bridge_invalid_encrypted_lineage_strip", account.ID, turn,
				)
				if strippedCount > 0 {
					currentBridgePayload.payloadRaw = strippedPayload
					currentBridgePayload.payloadBytes = len(strippedPayload)
				}
				if bridgeReplayInputExists {
					bridgeReplayInput, _ = stripOpenAIInvalidEncryptedContentFromReplayItems(bridgeReplayInput, invalidDigests)
				}
			}

			if turn > 1 {
				normalizedWindowPayload, nextWindowID, brokeContinuation := normalizeOpenAIWSContextWindowBoundary(currentBridgePayload.payloadRaw, lastContextWindowID)
				lastContextWindowID = nextWindowID
				if brokeContinuation {
					currentBridgePayload.payloadRaw = normalizedWindowPayload
					currentBridgePayload.payloadBytes = len(normalizedWindowPayload)
					currentBridgePayload.previousResponseID = ""
					bridgeReplayInput = nil
					bridgeReplayInputExists = false
					logOpenAIWSModeInfo("ingress_ws_http_bridge_context_window_rollover account_id=%d turn=%d", account.ID, turn)
				}
			}

			bridgePayloadRaw := currentBridgePayload.payloadRaw
			bridgePayloadBytes := currentBridgePayload.payloadBytes
			needsBridgeReplay := openAIWSHTTPBridgeNeedsReplay(currentBridgePayload.payloadRaw, currentBridgePayload.previousResponseID)
			turnReplayInput, turnReplayInputExists, replayInputErr := buildOpenAIWSReplayInputSequence(
				bridgeReplayInput,
				bridgeReplayInputExists,
				currentBridgePayload.payloadRaw,
				needsBridgeReplay,
			)
			if replayInputErr != nil {
				return fmt.Errorf("build websocket http bridge replay input: %w", replayInputErr)
			}
			if needsBridgeReplay && turnReplayInputExists {
				updatedPayload, setInputErr := setOpenAIWSPayloadInputSequence(currentBridgePayload.payloadRaw, turnReplayInput, true)
				if setInputErr != nil {
					return fmt.Errorf("set websocket http bridge replay input: %w", setInputErr)
				}
				bridgePayloadRaw = updatedPayload
				bridgePayloadBytes = len(updatedPayload)
			}

			if needsBridgeReplay && account.IsOpenAIOAuthLike() {
				cleaned, changed, cleanupErr := sanitizeOpenAIResponsesOrphanToolOutputsBody(bridgePayloadRaw)
				if cleanupErr != nil {
					return fmt.Errorf("sanitize websocket http bridge replay input: %w", cleanupErr)
				}
				if changed {
					bridgePayloadRaw, bridgePayloadBytes = cleaned, len(cleaned)
					turnReplayInput, turnReplayInputExists, replayInputErr = openAIWSExtractNormalizedInputSequence(cleaned)
					if replayInputErr != nil {
						return fmt.Errorf("read sanitized websocket http bridge replay input: %w", replayInputErr)
					}
				}
			}

			// Cheaply check replay eligibility without serializing full history
			// on happy-path turns; materialize retry payload lazily only on an
			// eligible pre-output failure (V12-R55 / V12-R93).
			canRetryCurrentTurn := turn > 1 && canReplayOpenAIWSInputSequence(turnReplayInput, turnReplayInputExists)
			canFailoverPreOutput := turn == 1 || canRetryCurrentTurn

			grokCacheIdentity := ""
			if account.Platform == PlatformGrok {
				var cacheErr error
				grokCacheIdentity, cacheErr = resolveGrokWSCacheIdentity(c, account, grokCacheSeedPayload, currentBridgePayload.channelResolvedModel)
				if cacheErr != nil {
					return fmt.Errorf("resolve Grok websocket cache identity: %w", cacheErr)
				}
			}
			result, bridgeErr := s.proxyOpenAIWSHTTPBridgeTurnWithFailover(
				ctx,
				c,
				account,
				token,
				bridgePayloadRaw,
				bridgePayloadBytes,
				currentBridgePayload.clientRequestedModel,
				currentBridgePayload.imageBillingModel,
				currentBridgePayload.imageSizeTier,
				currentBridgePayload.imageInputSize,
				grokCacheIdentity,
				turn,
				canFailoverPreOutput,
				writeBridgeClientMessage,
			)
			// Classify preemption / lease-loss BEFORE returning bridgeErr or
			// wrapping failover retries (V12-R38 / V12-R65 / V12-R102).
			if IsOpenAIWSSessionPreempted(ctx, bridgeErr) {
				preemptErr := bridgeErr
				if !IsOpenAIWSSessionPreemptedError(preemptErr) {
					preemptErr = context.Cause(ctx)
				}
				if hooks != nil && hooks.AfterTurn != nil {
					hooks.AfterTurn(turn, result, preemptErr)
				}
				return preemptErr
			}
			if IsOpenAIWSIngressLeaseLost(ctx, bridgeErr) {
				leaseErr := bridgeErr
				if !errors.Is(leaseErr, ErrOpenAIWSIngressLeaseLost) {
					terminalAlreadySent := bridgeErr == nil || OpenAIWSTerminalEventWritten(bridgeErr)
					leaseErr = newOpenAIWSIngressLeaseLostCloseError(context.Cause(ctx), terminalAlreadySent, OpenAIWSClientAlreadyClosed(bridgeErr))
				}
				if hooks != nil && hooks.AfterTurn != nil {
					hooks.AfterTurn(turn, result, leaseErr)
				}
				return leaseErr
			}
			if bridgeErr != nil && turn > 1 && canRetryCurrentTurn &&
				!OpenAIWSIngressTurnWroteDownstream(bridgeErr) &&
				!isOpenAIWSClientDisconnectTurnErr(bridgeErr) &&
				(ctx == nil || ctx.Err() == nil) {
				var failoverErr *UpstreamFailoverError
				if errors.As(bridgeErr, &failoverErr) && failoverErr != nil {
					if retryPayload, safe, _ := buildOpenAIWSCurrentTurnRetryPayload(
						currentBridgePayload.payloadRaw,
						turnReplayInput,
						turnReplayInputExists,
						currentBridgePayload.clientRequestedModel,
					); safe && len(retryPayload) > 0 {
						bridgeErr = wrapOpenAIWSIngressTurnErrorWithRetry("http_bridge_failover", bridgeErr, false, retryPayload)
					}
				}
			}
			if hooks != nil && hooks.AfterTurn != nil {
				hooks.AfterTurn(turn, result, bridgeErr)
			}
			if bridgeErr != nil {
				return bridgeErr
			}
			if result == nil {
				return errors.New("websocket http bridge turn result is nil")
			}
			bridgeReplayInput = turnReplayInput
			bridgeReplayInputExists = turnReplayInputExists
			if result.wsReplayInputExists {
				bridgeReplayInput = combineOpenAIWSReplayItems(bridgeReplayInput, result.wsReplayInput)
				bridgeReplayInputExists = true
			}
			if bridgeTurnState := strings.TrimSpace(result.ResponseHeaders.Get(openAIWSTurnStateHeader)); bridgeTurnState != "" {
				// Follow-up turns on this bridge retain their own upstream state;
				// publishing it by session hash would leak it to independent bridges.
				turnState = bridgeTurnState
			}
			responseID := strings.TrimSpace(result.RequestID)
			if responseID != "" && stateStore != nil {
				ttl := s.openAIWSResponseStickyTTL()
				logOpenAIWSBindResponseAccountWarn(groupID, account.ID, responseID, stateStore.BindResponseAccount(ctx, groupID, responseID, account.ID, ttl))
			}

			nextClientMessage, readErr := readBridgeClientMessage()
			if readErr != nil {
				var clientCloseErr *OpenAIWSClientCloseError
				if errors.As(readErr, &clientCloseErr) {
					return readErr
				}
				if isOpenAIWSClientDisconnectError(readErr) {
					return nil
				}
				return fmt.Errorf("read client websocket request: %w", readErr)
			}
			nextPayload, parseErr := parseClientPayload(nextClientMessage, false, true, inheritedModel)
			if parseErr != nil {
				return parseErr
			}
			currentBridgePayload = nextPayload
		}
	}

	isCodexCLI := openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) || (s.cfg != nil && s.cfg.Gateway.ForceCodexCLI)
	firstRoutingFields := gjson.GetManyBytes(firstPayload.payloadRaw, "model", "service_tier")
	wsHeaders, _ := s.buildOpenAIWSHeaders(
		c, account, token, wsDecision, isCodexCLI, turnState,
		strings.TrimSpace(c.GetHeader(openAIWSTurnMetadataHeader)), firstPayload.promptCacheKey,
		firstRoutingFields[0].String(), firstRoutingFields[1].String(),
	)
	baseAcquireReq := openAIWSAcquireRequest{
		Account: account,
		WSURL:   wsURL,
		Headers: wsHeaders,
		HeadersFactory: func(factoryCtx context.Context, headers http.Header) (http.Header, error) {
			return s.refreshOpenAIAgentIdentityHeaders(factoryCtx, account, headers)
		},
		ProxyURL: func() string {
			if account.ProxyID != nil && account.Proxy != nil {
				return account.Proxy.URL()
			}
			return ""
		}(),
		ForceNewConn: false,
	}
	pool := s.getOpenAIWSConnPool()
	if pool == nil {
		return errors.New("openai ws conn pool is nil")
	}

	logOpenAIWSModeInfo(
		"ingress_ws_protocol_confirm account_id=%d account_type=%s transport=%s ws_host=%s ws_path=%s ws_mode=%s store_disabled=%v has_session_hash=%v has_previous_response_id=%v",
		account.ID,
		account.Type,
		normalizeOpenAIWSLogValue(string(wsDecision.Transport)),
		wsHost,
		wsPath,
		normalizeOpenAIWSLogValue(ingressMode),
		storeDisabled,
		sessionHash != "",
		firstPayload.previousResponseID != "",
	)

	if debugEnabled {
		logOpenAIWSModeDebug(
			"ingress_ws_start account_id=%d account_type=%s transport=%s ws_host=%s preferred_conn_id=%s has_session_hash=%v has_previous_response_id=%v store_disabled=%v",
			account.ID,
			account.Type,
			normalizeOpenAIWSLogValue(string(wsDecision.Transport)),
			wsHost,
			truncateOpenAIWSLogValue(preferredConnID, openAIWSIDValueMaxLen),
			sessionHash != "",
			firstPayload.previousResponseID != "",
			storeDisabled,
		)
	}
	if firstPayload.previousResponseID != "" {
		firstPreviousResponseIDKind := ClassifyOpenAIPreviousResponseIDKind(firstPayload.previousResponseID)
		logOpenAIWSModeInfo(
			"ingress_ws_continuation_probe account_id=%d turn=%d previous_response_id=%s previous_response_id_kind=%s preferred_conn_id=%s session_hash=%s header_session_id=%s header_conversation_id=%s has_turn_state=%v turn_state_len=%d has_prompt_cache_key=%v store_disabled=%v",
			account.ID,
			1,
			summarizeHeaderValueForLog(firstPayload.previousResponseID),
			normalizeOpenAIWSLogValue(firstPreviousResponseIDKind),
			truncateOpenAIWSLogValue(preferredConnID, openAIWSIDValueMaxLen),
			truncateOpenAIWSLogValue(sessionHash, 12),
			openAIWSHeaderValueForLog(baseAcquireReq.Headers, "session_id"),
			openAIWSHeaderValueForLog(baseAcquireReq.Headers, "conversation_id"),
			turnState != "",
			len(turnState),
			firstPayload.promptCacheKey != "",
			storeDisabled,
		)
	}

	acquireTimeout := s.openAIWSAcquireTimeout()
	if acquireTimeout <= 0 {
		acquireTimeout = 30 * time.Second
	}

	agentTaskRecoveryTried := false
	var acquireTurnLease func(int, string, bool, bool, string) (*openAIWSConnLease, error)
	acquireTurnLease = func(turn int, preferred string, forcePreferredConn bool, forceNewConn bool, canonicalModel string) (*openAIWSConnLease, error) {
		req := cloneOpenAIWSAcquireRequest(baseAcquireReq)
		req.PreferredConnID = strings.TrimSpace(preferred)
		req.ForcePreferredConn = forcePreferredConn
		// dedicated 模式下每次获取均新建连接，避免跨会话复用残留上下文。
		req.ForceNewConn = dedicatedMode || forceNewConn
		acquireCtx, acquireCancel := context.WithTimeout(ctx, acquireTimeout)
		lease, acquireErr := pool.Acquire(acquireCtx, req)
		acquireCancel()
		var dialErr *openAIWSDialError
		if acquireErr != nil && s.isAgentIdentityAccount(ctx, account) && errors.As(acquireErr, &dialErr) && isAgentIdentityTaskInvalidWSDialError(dialErr) && !agentTaskRecoveryTried {
			agentTaskRecoveryTried = true
			if recoveryErr := s.recoverAgentIdentityTask(ctx, account, account.GetCredential("task_id")); recoveryErr != nil {
				return nil, fmt.Errorf("agent identity task recovery failed: %w", recoveryErr)
			}
			return acquireTurnLease(turn, preferred, forcePreferredConn, forceNewConn, canonicalModel)
		}
		if acquireErr != nil {
			if IsOpenAIWSSessionPreempted(ctx, acquireErr) {
				if cause := context.Cause(ctx); cause != nil {
					return nil, cause
				}
				return nil, acquireErr
			}
			if IsOpenAIWSIngressLeaseLost(ctx, acquireErr) {
				cause := context.Cause(ctx)
				if cause == nil {
					cause = acquireErr
				}
				return nil, newOpenAIWSIngressLeaseLostCloseError(cause, false, false)
			}
			dialStatus, dialClass, dialCloseStatus, dialCloseReason, dialRespServer, dialRespVia, dialRespCFRay, dialRespReqID := summarizeOpenAIWSDialError(acquireErr)
			logOpenAIWSModeInfo(
				"ingress_ws_upstream_acquire_fail account_id=%d turn=%d reason=%s dial_status=%d dial_class=%s dial_close_status=%s dial_close_reason=%s dial_resp_server=%s dial_resp_via=%s dial_resp_cf_ray=%s dial_resp_x_request_id=%s cause=%s preferred_conn_id=%s force_preferred_conn=%v ws_host=%s ws_path=%s proxy_enabled=%v",
				account.ID,
				turn,
				normalizeOpenAIWSLogValue(classifyOpenAIWSAcquireError(acquireErr)),
				dialStatus,
				dialClass,
				dialCloseStatus,
				truncateOpenAIWSLogValue(SanitizeOpsErrorText(dialCloseReason), openAIWSHeaderValueMaxLen),
				dialRespServer,
				dialRespVia,
				dialRespCFRay,
				summarizeOptionalOpenAIWSIdentifierForLog(dialRespReqID),
				truncateOpenAIWSLogValue(SanitizeOpsErrorText(acquireErr.Error()), openAIWSLogValueMaxLen),
				truncateOpenAIWSLogValue(preferred, openAIWSIDValueMaxLen),
				forcePreferredConn,
				wsHost,
				wsPath,
				account.ProxyID != nil && account.Proxy != nil,
			)
			var dialErr *openAIWSDialError
			if errors.As(acquireErr, &dialErr) && dialErr != nil {
				if dialErr.StatusCode == http.StatusTooManyRequests {
					s.persistOpenAIWSRateLimitSignal(ctx, account, dialErr.ResponseHeaders, nil, "rate_limit_exceeded", "rate_limit_error", strings.TrimSpace(acquireErr.Error()), canonicalModel)
				}
				if failover := s.openAIWSTeamDialFailover(ctx, account, dialErr, canonicalModel); failover != nil {
					return nil, failover
				}
			}
			if errors.Is(acquireErr, errOpenAIWSPreferredConnUnavailable) {
				return nil, NewOpenAIWSClientCloseError(
					coderws.StatusPolicyViolation,
					"upstream continuation connection is unavailable; please restart the conversation",
					acquireErr,
				)
			}
			if errors.Is(acquireErr, context.DeadlineExceeded) || errors.Is(acquireErr, errOpenAIWSConnQueueFull) {
				return nil, NewOpenAIWSClientCloseError(
					coderws.StatusTryAgainLater,
					"upstream websocket is busy, please retry later",
					acquireErr,
				)
			}
			return nil, acquireErr
		}
		connID := strings.TrimSpace(lease.ConnID())
		if handshakeTurnState := strings.TrimSpace(lease.HandshakeHeader(openAIWSTurnStateHeader)); handshakeTurnState != "" {
			turnState = handshakeTurnState
			if stateStore != nil && sessionHash != "" {
				stateStore.BindSessionTurnState(groupID, sessionHash, handshakeTurnState, s.openAIWSSessionStickyTTL())
			}
			updatedHeaders := cloneHeader(baseAcquireReq.Headers)
			if updatedHeaders == nil {
				updatedHeaders = make(http.Header)
			}
			updatedHeaders.Set(openAIWSTurnStateHeader, handshakeTurnState)
			baseAcquireReq.Headers = updatedHeaders
		}
		logOpenAIWSModeInfo(
			"ingress_ws_upstream_connected account_id=%d turn=%d conn_id=%s conn_reused=%v conn_idle_ms=%d conn_age_ms=%d upstream_pings=%d conn_pick_ms=%d queue_wait_ms=%d preferred_conn_id=%s",
			account.ID,
			turn,
			truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
			lease.Reused(),
			lease.IdleBefore().Milliseconds(),
			lease.AgeBefore().Milliseconds(),
			lease.UpstreamPingCount(),
			lease.ConnPickDuration().Milliseconds(),
			lease.QueueWaitDuration().Milliseconds(),
			truncateOpenAIWSLogValue(preferred, openAIWSIDValueMaxLen),
		)
		return lease, nil
	}

	writeClientMessage := func(message []byte) error {
		writeCtx, cancel := newOpenAIWSDownstreamWriteContext(ctx, hooks, s.openAIWSWriteTimeout())
		defer cancel()
		err := clientConn.Write(writeCtx, coderws.MessageText, message)
		if err != nil && coderws.CloseStatus(err) == -1 {
			if reader := openAIWSClientReaderFromContext(ctx, clientConn); reader != nil {
				if peerErr := reader.ReadErr(); peerErr != nil && coderws.CloseStatus(peerErr) != -1 {
					return peerErr
				}
			}
		}
		return err
	}

	readClientMessage := func() ([]byte, error) {
		msgType, payload, readErr := readOpenAIWSIngressClientMessage(
			ctx,
			clientConn,
			s.openAIWSIngressInterTurnIdleTimeout(),
			coderws.StatusNormalClosure,
			"websocket idle timeout",
		)
		if readErr != nil {
			return nil, readErr
		}
		if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
			return nil, NewOpenAIWSClientCloseError(
				coderws.StatusPolicyViolation,
				fmt.Sprintf("unsupported websocket client message type: %s", msgType.String()),
				nil,
			)
		}
		return payload, nil
	}

	sendAndRelay := func(turn int, lease *openAIWSConnLease, payload []byte, payloadBytes int, originalModel string, upstreamAccountModel string, imageBillingModel string, imageSizeTier string, imageInputSize string) (*OpenAIForwardResult, error) {
		if lease == nil {
			return nil, errors.New("upstream websocket lease is nil")
		}
		turnStart := time.Now()
		wroteDownstream := false
		if err := lease.WriteJSONWithContextTimeout(ctx, json.RawMessage(payload), s.openAIWSWriteTimeout()); err != nil {
			if IsOpenAIWSSessionPreempted(ctx, err) {
				lease.AbortAndMarkBroken()
				if cause := context.Cause(ctx); cause != nil {
					return nil, cause
				}
				return nil, err
			}
			if IsOpenAIWSIngressLeaseLost(ctx, err) {
				lease.AbortAndMarkBroken()
				cause := context.Cause(ctx)
				if cause == nil {
					cause = err
				}
				return nil, newOpenAIWSIngressLeaseLostCloseError(cause, false, false)
			}
			if ctx != nil && ctx.Err() != nil {
				lease.AbortAndMarkBroken()
			}
			return nil, wrapOpenAIWSIngressTurnError(
				"write_upstream",
				fmt.Errorf("write upstream websocket request: %w", err),
				false,
			)
		}
		if debugEnabled {
			logOpenAIWSModeDebug(
				"ingress_ws_turn_request_sent account_id=%d turn=%d conn_id=%s payload_bytes=%d",
				account.ID,
				turn,
				truncateOpenAIWSLogValue(lease.ConnID(), openAIWSIDValueMaxLen),
				payloadBytes,
			)
		}

		responseID := ""
		usage := OpenAIUsage{}
		imageCounter := newOpenAIImageOutputCounter()
		var firstTokenMs *int
		reqStream := openAIWSPayloadBoolFromRaw(payload, "stream", true)
		turnPreviousResponseID := openAIWSPayloadStringFromRaw(payload, "previous_response_id")
		turnPreviousResponseIDKind := ClassifyOpenAIPreviousResponseIDKind(turnPreviousResponseID)
		turnPromptCacheKey := openAIWSPayloadStringFromRaw(payload, "prompt_cache_key")
		turnStoreDisabled := s.isOpenAIWSStoreDisabledInRequestRaw(payload, account)
		turnHasFunctionCallOutput := openAIWSRawPayloadHasToolCallOutput(payload)
		turnToolCallTrace := openAIWSToolCallTraceFromRawPayload(payload)
		if turnToolCallTrace.hasClientContinuationSignal() {
			logOpenAIWSModeInfo(
				"ingress_ws_client_tool_call_trace account_id=%d turn=%d conn_id=%s previous_response_id=%s previous_response_id_kind=%s function_call_output_call_ids=%s tool_call_context_call_ids=%s item_reference_ids=%s store_disabled=%v has_prompt_cache_key=%v",
				account.ID,
				turn,
				truncateOpenAIWSLogValue(lease.ConnID(), openAIWSIDValueMaxLen),
				summarizeHeaderValueForLog(turnPreviousResponseID),
				normalizeOpenAIWSLogValue(turnPreviousResponseIDKind),
				summarizeOpenAIWSTraceIDs(turnToolCallTrace.FunctionCallOutputCallIDs),
				summarizeOpenAIWSTraceIDs(turnToolCallTrace.ToolCallContextCallIDs),
				summarizeOpenAIWSTraceIDs(turnToolCallTrace.ItemReferenceIDs),
				turnStoreDisabled,
				turnPromptCacheKey != "",
			)
		}
		eventCount := 0
		tokenEventCount := 0
		terminalEventCount := 0
		replayCollector := &openAIWSToolCallReplayCollector{}
		firstEventType := ""
		lastEventType := ""
		needModelReplace := false
		clientDisconnected := false
		var disconnectCause error
		mappedModel := strings.TrimSpace(upstreamAccountModel)
		if mappedModel == "" && originalModel != "" {
			mappedModel = normalizeOpenAIModelForUpstream(account, account.GetMappedModel(originalModel))
		}
		var mappedModelBytes []byte
		if originalModel != "" && mappedModel != "" && mappedModel != originalModel {
			needModelReplace = true
			mappedModelBytes = []byte(mappedModel)
		}
		// Per-turn Ops attribution: the same WS connection can switch models
		// between turns, so refresh the attempt snapshot before reading events.
		SetOpsAccountID(c, account.ID)
		SetOpsUpstreamModel(c, mappedModel)
		var cancelDrainDeadline time.Time
		defer func() {
			if clientDisconnected {
				lease.AbortAndMarkBroken()
			}
		}()
		enterCancelDrain := func(cause error) {
			if !clientDisconnected {
				clientDisconnected = true
				cancelDrainDeadline = time.Now().Add(openAIWSCancelDrainTimeout)
			}
			if disconnectCause == nil && cause != nil {
				disconnectCause = cause
			}
		}
		disconnectTurnErr := func() error {
			cause := disconnectCause
			if cause == nil {
				if ctx != nil && ctx.Err() != nil {
					if cCause := context.Cause(ctx); cCause != nil {
						cause = cCause
					} else {
						cause = ctx.Err()
					}
				} else {
					cause = io.EOF
				}
			}
			return wrapOpenAIWSIngressTurnError("client_disconnected", cause, wroteDownstream)
		}
		buildTurnResult := func(upstreamTerminalEvent string, disconnected bool) *OpenAIForwardResult {
			imageCount := imageCounter.Count()
			res := &OpenAIForwardResult{
				RequestID:             responseID,
				Usage:                 usage,
				RequestStartedAt:      turnStart,
				Model:                 originalModel,
				UpstreamModel:         mappedModel,
				ServiceTier:           extractOpenAIServiceTierFromBody(payload),
				ReasoningEffort:       extractOpenAIReasoningEffortFromBody(payload, firstNonEmpty(mappedModel, originalModel)),
				Stream:                reqStream,
				OpenAIWSMode:          true,
				ClientDisconnect:      disconnected,
				UpstreamTerminalEvent: upstreamTerminalEvent,
				ResponseHeaders:       cloneHeader(lease.HandshakeHeaders()),
				Duration:              time.Since(turnStart),
				FirstTokenMs:          firstTokenMs,
			}
			replayInput := replayCollector.Items()
			if account.IsOpenAIOAuthLike() && lease.initializedWithoutWebSearch() {
				// Keep complete output while search activation can require a new socket.
				replayInput = replayCollector.AllItems()
			}
			if len(replayInput) > 0 {
				res.wsReplayInput = replayInput
				res.wsReplayInputExists = true
			}
			if imageCount > 0 {
				res.ImageCount = imageCount
				res.ImageSize = imageSizeTier
				res.ImageInputSize = imageInputSize
				res.ImageOutputSizes = imageCounter.Sizes()
				res.BillingModel = imageBillingModel
			}
			return res
		}
		for {
			var upstreamMessage []byte
			var readErr error
			if clientDisconnected {
				remaining := time.Until(cancelDrainDeadline)
				if remaining <= 0 {
					lease.AbortAndMarkBroken()
					return buildTurnResult("", true), disconnectTurnErr()
				}
				upstreamMessage, readErr = lease.ReadMessageWithContextTimeout(context.WithoutCancel(ctx), remaining)
			} else {
				upstreamMessage, readErr = lease.ReadMessageWithContextTimeoutKeepOpenOnCancel(ctx, s.openAIWSReadTimeout())
				if readErr != nil &&
					errors.Is(ctx.Err(), context.Canceled) &&
					!isOpenAIWSSessionPreempted(ctx) &&
					!errors.Is(context.Cause(ctx), ErrOpenAIWSIngressLeaseLost) {
					enterCancelDrain(context.Cause(ctx))
					if remaining := time.Until(cancelDrainDeadline); remaining > 0 {
						upstreamMessage, readErr = lease.ReadMessageWithContextTimeout(context.WithoutCancel(ctx), remaining)
					}
				}
			}
			if readErr != nil {
				lease.AbortAndMarkBroken()
				if IsOpenAIWSSessionPreempted(ctx, readErr) {
					cause := context.Cause(ctx)
					if cause == nil {
						cause = readErr
					}
					return buildTurnResult("", false), cause
				}
				if cause := context.Cause(ctx); errors.Is(cause, ErrOpenAIWSIngressLeaseLost) {
					terminalWritten := false
					if wroteDownstream && !clientDisconnected {
						failed := buildOpenAIResponseFailedData(responseID, originalModel, turnStart.Unix(), nil, openAIWSIngressLeaseLostCloseReason)
						if writeClientMessage(failed) == nil {
							terminalWritten = true
						}
					}
					return buildTurnResult("response.failed", false), newOpenAIWSIngressLeaseLostCloseError(cause, terminalWritten, false)
				}
				if clientDisconnected {
					return buildTurnResult("", true), disconnectTurnErr()
				}
				return nil, wrapOpenAIWSIngressTurnError(
					"read_upstream",
					fmt.Errorf("read upstream websocket event: %w", readErr),
					wroteDownstream,
				)
			}

			if !json.Valid(upstreamMessage) {
				if clientDisconnected {
					lease.AbortAndMarkBroken()
					return buildTurnResult("", true), disconnectTurnErr()
				}
				lease.MarkBroken()
				if wroteDownstream {
					failed := buildOpenAIResponseFailedData(responseID, originalModel, turnStart.Unix(), nil, "Upstream request failed")
					_ = writeClientMessage(failed)
				}
				return nil, wrapOpenAIWSIngressTurnError("invalid_event_json", errors.New("upstream websocket returned malformed Responses event JSON"), wroteDownstream)
			}

			eventType, eventResponseID, _ := parseOpenAIWSEventEnvelope(upstreamMessage)
			if eventType == "response.failed" && !wroteDownstream && !clientDisconnected && ctx.Err() == nil &&
				isOpenAIStreamAccountAccessState(account, upstreamMessage) {
				// The account is unavailable, not the request. Keep the terminal hidden
				// while the handler decides whether a different account can be used.
				failure := s.newOpenAIAccountAccessStateFailover(ctx, c, account, http.StatusForbidden, lease.HandshakeHeaders().Get("x-request-id"), false)
				return nil, wrapOpenAIWSIngressTurnError(openAIWSIngressStageAccountAccessState, failure, false)
			}
			if eventType == "response.output_item.done" || eventType == "response.completed" || eventType == "response.done" {
				if normalized, changed := normalizeCompletedImageGenerationStatus(upstreamMessage); changed {
					upstreamMessage = normalized
				}
			}
			if responseID == "" && eventResponseID != "" {
				responseID = eventResponseID
			}
			if eventType != "" {
				eventCount++
				if firstEventType == "" {
					firstEventType = eventType
				}
				lastEventType = eventType
			}
			if eventType == "error" {
				errCodeRaw, errTypeRaw, errMsgRaw := parseOpenAIWSErrorEventFields(upstreamMessage)
				s.persistOpenAIWSRateLimitSignal(ctx, account, lease.HandshakeHeaders(), upstreamMessage, errCodeRaw, errTypeRaw, errMsgRaw, originalModel)
				fallbackReason, _ := classifyOpenAIWSErrorEventFromRaw(errCodeRaw, errTypeRaw, errMsgRaw)
				if fallbackReason == openAIWSFallbackReasonInvalidEncryptedContent {
					// 记录被上游拒绝的密文摘要；错误照旧透传，下一轮进场时按摘要预剥离。
					if digests := collectOpenAIEncryptedContentDigestsRaw(payload); len(digests) > 0 {
						s.markOpenAIWSInvalidEncryptedContentLineage(groupID, lineageSessionHash, digests)
						logOpenAIWSModeInfo(
							"ingress_ws_invalid_encrypted_lineage_mark account_id=%d turn=%d digests=%d",
							account.ID,
							turn,
							len(digests),
						)
					}
				}
				errCode, errType, errMessage := summarizeOpenAIWSErrorEventFieldsFromRaw(errCodeRaw, errTypeRaw, errMsgRaw)
				missingToolCallID := extractOpenAIWSMissingToolCallID(errMsgRaw)
				recoverablePrevNotFound := fallbackReason == openAIWSIngressStagePreviousResponseNotFound &&
					turnPreviousResponseID != "" &&
					!turnHasFunctionCallOutput &&
					s.openAIWSIngressPreviousResponseRecoveryEnabled() &&
					!wroteDownstream &&
					!clientDisconnected
				if recoverablePrevNotFound {
					// 可恢复场景使用非 error 关键字日志，避免被 LegacyPrintf 误判为 ERROR 级别。
					logOpenAIWSModeInfo(
						"ingress_ws_prev_response_recoverable account_id=%d turn=%d conn_id=%s idx=%d reason=%s code=%s type=%s message=%s previous_response_id=%s previous_response_id_kind=%s response_id=%s missing_call_id=%s function_call_output_call_ids=%s tool_call_context_call_ids=%s item_reference_ids=%s store_disabled=%v has_prompt_cache_key=%v",
						account.ID,
						turn,
						truncateOpenAIWSLogValue(lease.ConnID(), openAIWSIDValueMaxLen),
						eventCount,
						truncateOpenAIWSLogValue(fallbackReason, openAIWSLogValueMaxLen),
						errCode,
						errType,
						errMessage,
						summarizeHeaderValueForLog(turnPreviousResponseID),
						normalizeOpenAIWSLogValue(turnPreviousResponseIDKind),
						summarizeHeaderValueForLog(responseID),
						truncateOpenAIWSLogValue(missingToolCallID, openAIWSIDValueMaxLen),
						summarizeOpenAIWSTraceIDs(turnToolCallTrace.FunctionCallOutputCallIDs),
						summarizeOpenAIWSTraceIDs(turnToolCallTrace.ToolCallContextCallIDs),
						summarizeOpenAIWSTraceIDs(turnToolCallTrace.ItemReferenceIDs),
						turnStoreDisabled,
						turnPromptCacheKey != "",
					)
				} else {
					logOpenAIWSModeInfo(
						"ingress_ws_error_event account_id=%d turn=%d conn_id=%s idx=%d fallback_reason=%s err_code=%s err_type=%s err_message=%s previous_response_id=%s previous_response_id_kind=%s response_id=%s missing_call_id=%s function_call_output_call_ids=%s tool_call_context_call_ids=%s item_reference_ids=%s store_disabled=%v has_prompt_cache_key=%v",
						account.ID,
						turn,
						truncateOpenAIWSLogValue(lease.ConnID(), openAIWSIDValueMaxLen),
						eventCount,
						truncateOpenAIWSLogValue(fallbackReason, openAIWSLogValueMaxLen),
						errCode,
						errType,
						errMessage,
						summarizeHeaderValueForLog(turnPreviousResponseID),
						normalizeOpenAIWSLogValue(turnPreviousResponseIDKind),
						summarizeHeaderValueForLog(responseID),
						truncateOpenAIWSLogValue(missingToolCallID, openAIWSIDValueMaxLen),
						summarizeOpenAIWSTraceIDs(turnToolCallTrace.FunctionCallOutputCallIDs),
						summarizeOpenAIWSTraceIDs(turnToolCallTrace.ToolCallContextCallIDs),
						summarizeOpenAIWSTraceIDs(turnToolCallTrace.ItemReferenceIDs),
						turnStoreDisabled,
						turnPromptCacheKey != "",
					)
				}
				if !recoverablePrevNotFound {
					statusCode := openAIWSErrorHTTPStatusFromRaw(errCodeRaw, errTypeRaw)
					message := strings.TrimSpace(errMsgRaw)
					if message == "" {
						message = "upstream websocket error"
					}
					setOpsUpstreamError(c, statusCode, sanitizeUpstreamErrorMessage(message), "")
					markOpenAIWSTurnFailure(c, errTypeRaw, errCodeRaw, message, statusCode)
				}
				// previous_response_not_found 在 ingress 模式支持单次恢复重试：
				// 不把该 error 直接下发客户端，而是由上层去掉 previous_response_id 后重放当前 turn。
				if recoverablePrevNotFound {
					lease.MarkBroken()
					errMsg := strings.TrimSpace(errMsgRaw)
					if errMsg == "" {
						errMsg = "previous response not found"
					}
					return nil, wrapOpenAIWSIngressTurnError(
						openAIWSIngressStagePreviousResponseNotFound,
						errors.New(errMsg),
						false,
					)
				}
			}
			if eventType == "response.failed" {
				if hit, code, msg := detectOpenAICyberPolicy(upstreamMessage); hit {
					MarkOpsCyberPolicy(c, CyberPolicyMark{
						Code:           code,
						Message:        msg,
						Body:           truncateString(string(upstreamMessage), 4096),
						UpstreamStatus: http.StatusOK,
						UpstreamInTok:  usage.InputTokens,
						UpstreamOutTok: usage.OutputTokens,
					})
				}
				errCodeRaw, errTypeRaw, errMsgRaw := parseOpenAIWSErrorEventFields(upstreamMessage)
				statusCode := openAIWSErrorHTTPStatusFromRaw(errCodeRaw, errTypeRaw)
				message := strings.TrimSpace(errMsgRaw)
				if message == "" {
					message = "upstream response failed"
				}
				setOpsUpstreamError(c, statusCode, sanitizeUpstreamErrorMessage(message), "")
				markOpenAIWSTurnFailure(c, errTypeRaw, errCodeRaw, message, statusCode)
			}
			isTokenEvent := isOpenAIWSTokenEvent(eventType)
			if isTokenEvent {
				tokenEventCount++
			}
			isTerminalEvent := isOpenAIWSTerminalEvent(eventType)
			if isTerminalEvent {
				terminalEventCount++
			}
			if firstTokenMs == nil && isTokenEvent {
				ms := int(time.Since(turnStart).Milliseconds())
				firstTokenMs = &ms
			}
			parseOpenAIWSEventUsage(eventType, upstreamMessage, &usage)
			imageCounter.AddSSEData(upstreamMessage)
			replayCollector.AddEvent(eventType, upstreamMessage)

			if !clientDisconnected {
				if needModelReplace && len(mappedModelBytes) > 0 && openAIWSEventMayContainModel(eventType) && bytes.Contains(upstreamMessage, mappedModelBytes) {
					upstreamMessage = replaceOpenAIWSMessageModel(upstreamMessage, mappedModel, originalModel)
				}
				if openAIWSEventMayContainToolCalls(eventType) && openAIWSMessageLikelyContainsToolCalls(upstreamMessage) {
					upstreamToolCallIDs := openAIWSUpstreamToolCallIDsFromRawMessage(upstreamMessage)
					toolCallCorrected := false
					if codexImageGenerationExtensionEnabled(c) {
						if normalized, changed := normalizeCodexImageGenerationFunctionCallNamespace(upstreamMessage); changed {
							upstreamMessage = normalized
							toolCallCorrected = true
						}
					}
					if corrected, changed := s.toolCorrector.CorrectToolCallsInSSEBytes(upstreamMessage); changed {
						upstreamMessage = corrected
						toolCallCorrected = true
					}
					if len(upstreamToolCallIDs) > 0 || toolCallCorrected {
						logOpenAIWSModeInfo(
							"ingress_ws_upstream_tool_call_trace account_id=%d turn=%d conn_id=%s idx=%d event_type=%s response_id=%s upstream_function_call_ids=%s corrected=%v previous_response_id=%s store_disabled=%v",
							account.ID,
							turn,
							truncateOpenAIWSLogValue(lease.ConnID(), openAIWSIDValueMaxLen),
							eventCount,
							truncateOpenAIWSLogValue(eventType, openAIWSLogValueMaxLen),
							summarizeHeaderValueForLog(responseID),
							summarizeOpenAIWSTraceIDs(upstreamToolCallIDs),
							toolCallCorrected,
							summarizeHeaderValueForLog(turnPreviousResponseID),
							turnStoreDisabled,
						)
					}
				}
				clientMessage := upstreamMessage
				if eventType == "error" || eventType == "response.failed" {
					if rewritten, changed := sanitizeOpenAICapacityShedErrorCodeForClient(clientMessage); changed {
						clientMessage = rewritten
					}
				}
				if err := writeClientMessage(clientMessage); err != nil {
					if isOpenAIWSClientDisconnectError(err) {
						enterCancelDrain(err)
						closeStatus, closeReason := summarizeOpenAIWSReadCloseError(err)
						logOpenAIWSModeInfo(
							"ingress_ws_client_disconnected_drain account_id=%d turn=%d conn_id=%s close_status=%s close_reason=%s",
							account.ID,
							turn,
							truncateOpenAIWSLogValue(lease.ConnID(), openAIWSIDValueMaxLen),
							closeStatus,
							truncateOpenAIWSLogValue(SanitizeOpsErrorText(closeReason), openAIWSHeaderValueMaxLen),
						)
					} else {
						return nil, wrapOpenAIWSIngressTurnError(
							"write_client",
							fmt.Errorf("write client websocket event: %w", err),
							wroteDownstream,
						)
					}
				} else {
					wroteDownstream = true
				}
			}
			if isTerminalEvent {
				terminalScheduleModel := mappedModel
				if terminalScheduleModel == "" {
					terminalScheduleModel = canonicalOpenAIAccountSchedulingModel(account, originalModel)
				}
				upstreamTerminalEvent := s.handleOpenAIWSTerminalTransientFailure(
					ctx,
					account,
					terminalScheduleModel,
					lease.HandshakeHeaders(),
					upstreamMessage,
				)
				// 客户端已断连时，上游连接的 session 状态不可信，直接强制 abort 避免 5 秒礼貌关闭握手阻塞。
				if clientDisconnected {
					lease.AbortAndMarkBroken()
				}
				firstTokenMsValue := -1
				if firstTokenMs != nil {
					firstTokenMsValue = *firstTokenMs
				}
				if debugEnabled {
					logOpenAIWSModeDebug(
						"ingress_ws_turn_completed account_id=%d turn=%d conn_id=%s response_id=%s duration_ms=%d events=%d token_events=%d terminal_events=%d first_event=%s last_event=%s first_token_ms=%d client_disconnected=%v",
						account.ID,
						turn,
						truncateOpenAIWSLogValue(lease.ConnID(), openAIWSIDValueMaxLen),
						summarizeHeaderValueForLog(responseID),
						time.Since(turnStart).Milliseconds(),
						eventCount,
						tokenEventCount,
						terminalEventCount,
						truncateOpenAIWSLogValue(firstEventType, openAIWSLogValueMaxLen),
						truncateOpenAIWSLogValue(lastEventType, openAIWSLogValueMaxLen),
						firstTokenMsValue,
						clientDisconnected,
					)
				}
				result := buildTurnResult(upstreamTerminalEvent, clientDisconnected)
				if clientDisconnected {
					// Preserve explicit cancellation or non-normal WebSocket
					// close codes (e.g. 1001 StatusGoingAway) through drain
					// completion (V12-R54 / V12-R58 / P2-8). When a live session
					// hits a downstream transport reset/EOF and drains cleanly
					// to a terminal event, return (result, nil) with
					// ClientDisconnect=true so usage is billed without reporting
					// scheduling success or failing the drained turn.
					if (ctx != nil && ctx.Err() != nil) || isOpenAIWSClientDisconnectNonNormalClose(disconnectCause) {
						return result, disconnectTurnErr()
					}
					return result, nil
				}
				return result, nil
			}
		}
	}

	currentPayload := firstPayload.payloadRaw
	currentClientRequestedModel := firstPayload.clientRequestedModel
	currentChannelResolvedModel := firstPayload.channelResolvedModel
	currentUpstreamAccountModel := firstPayload.upstreamAccountModel
	currentImageBillingModel := firstPayload.imageBillingModel
	currentImageSizeTier := firstPayload.imageSizeTier
	currentImageInputSize := firstPayload.imageInputSize
	currentPayloadBytes := firstPayload.payloadBytes
	isStrictAffinityTurn := func(payload []byte) bool {
		if !storeDisabled {
			return false
		}
		return strings.TrimSpace(openAIWSPayloadStringFromRaw(payload, "previous_response_id")) != ""
	}
	var sessionLease *openAIWSConnLease
	sessionConnID := ""
	pinnedSessionConnID := ""
	unpinSessionConn := func(connID string) {
		connID = strings.TrimSpace(connID)
		if connID == "" || pinnedSessionConnID != connID {
			return
		}
		pool.UnpinConn(account.ID, connID)
		pinnedSessionConnID = ""
	}
	pinSessionConn := func(connID string) {
		if !storeDisabled {
			return
		}
		connID = strings.TrimSpace(connID)
		if connID == "" || pinnedSessionConnID == connID {
			return
		}
		if pinnedSessionConnID != "" {
			pool.UnpinConn(account.ID, pinnedSessionConnID)
			pinnedSessionConnID = ""
		}
		if pool.PinConn(account.ID, connID) {
			pinnedSessionConnID = connID
		}
	}
	// lastTurnClean 标记最后一轮 sendAndRelay 是否正常完成（收到终端事件且客户端未断连）。
	// 所有异常路径（读写错误、error 事件、客户端断连）已在各自分支或上层（L3403）中 MarkBroken，
	// 因此 releaseSessionLease 中只需在非正常结束时 MarkBroken。
	lastTurnClean := false
	releaseSessionLease := func() {
		if sessionLease == nil {
			return
		}
		if !lastTurnClean {
			if ctx != nil && ctx.Err() != nil {
				sessionLease.AbortAndMarkBroken()
			} else {
				sessionLease.MarkBroken()
			}
		}
		unpinSessionConn(sessionConnID)
		sessionLease.Release()
		if debugEnabled {
			logOpenAIWSModeDebug(
				"ingress_ws_upstream_released account_id=%d conn_id=%s",
				account.ID,
				truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
			)
		}
	}
	defer releaseSessionLease()

	turn := 1
	turnRetry := 0
	turnPrevRecoveryTried := false
	lastTurnFinishedAt := time.Time{}
	lastTurnResponseID := ""
	lastTurnPayload := []byte(nil)
	var lastTurnStrictState *openAIWSIngressPreviousTurnStrictState
	lastTurnReplayInput := []json.RawMessage(nil)
	lastTurnReplayInputExists := false
	lastTurnReplayInputComplete := false
	currentTurnReplayInput := []json.RawMessage(nil)
	currentTurnReplayInputExists := false
	skipBeforeTurn := false
	hasCurrentOrReplayFunctionCallOutput := func(payload []byte) bool {
		if openAIWSRawPayloadHasToolCallOutput(payload) {
			return true
		}
		return currentTurnReplayInputExists && openAIWSRawItemsHasFunctionCallOutput(currentTurnReplayInput)
	}
	resetSessionLease := func(markBroken bool) {
		if sessionLease == nil {
			return
		}
		if markBroken {
			if ctx != nil && ctx.Err() != nil {
				sessionLease.AbortAndMarkBroken()
			} else {
				sessionLease.MarkBroken()
			}
		}
		releaseSessionLease()
		sessionLease = nil
		sessionConnID = ""
		preferredConnID = ""
	}
	recoverIngressPrevResponseNotFound := func(relayErr error, turn int, connID string) bool {
		if !isOpenAIWSIngressPreviousResponseNotFound(relayErr) {
			return false
		}
		if turnPrevRecoveryTried || !s.openAIWSIngressPreviousResponseRecoveryEnabled() {
			return false
		}
		// 携带 function_call_output 的请求不能丢弃 previous_response_id：
		// 上游 API 需要 response chain 来匹配 tool_result 与之前的 tool_use，
		// 丢弃后会导致 "No tool call found for function call output" 400 错误。
		if hasCurrentOrReplayFunctionCallOutput(currentPayload) {
			return false
		}
		if isStrictAffinityTurn(currentPayload) {
			// Layer 2：严格亲和链路命中 previous_response_not_found 时，降级为“去掉 previous_response_id 后重放一次”。
			// 该错误说明续链锚点已失效，继续 strict fail-close 只会直接中断本轮请求。
			logOpenAIWSModeInfo(
				"ingress_ws_prev_response_recovery_layer2 account_id=%d turn=%d conn_id=%s store_disabled_conn_mode=%s action=drop_previous_response_id_retry",
				account.ID,
				turn,
				truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
				normalizeOpenAIWSLogValue(storeDisabledConnMode),
			)
		}
		turnPrevRecoveryTried = true
		updatedPayload, removed, dropErr := dropPreviousResponseIDFromRawPayload(currentPayload)
		if dropErr != nil || !removed {
			reason := "not_removed"
			if dropErr != nil {
				reason = "drop_error"
			}
			logOpenAIWSModeInfo(
				"ingress_ws_prev_response_recovery_skip account_id=%d turn=%d conn_id=%s reason=%s",
				account.ID,
				turn,
				truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
				normalizeOpenAIWSLogValue(reason),
			)
			return false
		}
		updatedWithInput, setInputErr := setOpenAIWSPayloadInputSequence(
			updatedPayload,
			currentTurnReplayInput,
			currentTurnReplayInputExists,
		)
		if setInputErr != nil {
			logOpenAIWSModeInfo(
				"ingress_ws_prev_response_recovery_skip account_id=%d turn=%d conn_id=%s reason=set_full_input_error cause=%s",
				account.ID,
				turn,
				truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
				truncateOpenAIWSLogValue(setInputErr.Error(), openAIWSLogValueMaxLen),
			)
			return false
		}
		logOpenAIWSModeInfo(
			"ingress_ws_prev_response_recovery account_id=%d turn=%d conn_id=%s action=drop_previous_response_id retry=1",
			account.ID,
			turn,
			truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
		)
		currentPayload = updatedWithInput
		currentPayloadBytes = len(updatedWithInput)
		resetSessionLease(true)
		skipBeforeTurn = true
		return true
	}
	retryIngressTurn := func(relayErr error, turn int, connID string) bool {
		if !isOpenAIWSIngressTurnRetryable(relayErr) || turnRetry >= 1 {
			return false
		}
		if isStrictAffinityTurn(currentPayload) {
			logOpenAIWSModeInfo(
				"ingress_ws_turn_retry_skip account_id=%d turn=%d conn_id=%s reason=strict_affinity",
				account.ID,
				turn,
				truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
			)
			return false
		}
		turnRetry++
		logOpenAIWSModeInfo(
			"ingress_ws_turn_retry account_id=%d turn=%d retry=%d reason=%s conn_id=%s",
			account.ID,
			turn,
			turnRetry,
			truncateOpenAIWSLogValue(openAIWSIngressTurnRetryReason(relayErr), openAIWSLogValueMaxLen),
			truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
		)
		resetSessionLease(true)
		skipBeforeTurn = true
		return true
	}
	for {
		if turn > 1 && !skipBeforeTurn && hooks != nil && hooks.BeforeRequest != nil {
			updatedPayload, nextChanModel, nextUpstreamModel, err := applyBeforeRequestHook(
				turn,
				currentPayload,
				currentClientRequestedModel,
				currentChannelResolvedModel,
				currentUpstreamAccountModel,
			)
			if err != nil {
				return err
			}
			currentPayload = updatedPayload
			currentPayloadBytes = len(updatedPayload)
			currentChannelResolvedModel = nextChanModel
			currentUpstreamAccountModel = nextUpstreamModel
		}
		if !skipBeforeTurn && hooks != nil && hooks.BeforeTurn != nil {
			if err := hooks.BeforeTurn(turn); err != nil {
				return err
			}
		}
		skipBeforeTurn = false
		// 剥离本会话已知失效的加密项，阻断同一失效密文随历史反复触发上游拒绝。
		// 历史序列须同步剥离，否则与已剥离的当前 input 项错位，prefix 复用失配。
		if invalidDigests := s.sessionInvalidEncryptedContentDigests(groupID, lineageSessionHash); len(invalidDigests) > 0 {
			strippedPayload, strippedCount := s.stripSessionInvalidEncryptedContentLogged(
				currentPayload, invalidDigests, "ingress_ws_invalid_encrypted_lineage_strip", account.ID, turn,
			)
			if strippedCount > 0 {
				currentPayload = strippedPayload
				currentPayloadBytes = len(strippedPayload)
			}
			if lastTurnReplayInputExists {
				lastTurnReplayInput, _ = stripOpenAIInvalidEncryptedContentFromReplayItems(lastTurnReplayInput, invalidDigests)
			}
		}
		if turn > 1 {
			normalizedWindowPayload, nextWindowID, brokeContinuation := normalizeOpenAIWSContextWindowBoundary(currentPayload, lastContextWindowID)
			lastContextWindowID = nextWindowID
			if brokeContinuation {
				currentPayload = normalizedWindowPayload
				currentPayloadBytes = len(normalizedWindowPayload)
				lastTurnResponseID = ""
				lastTurnStrictState = nil
				lastTurnReplayInput = nil
				lastTurnReplayInputExists = false
				lastTurnReplayInputComplete = false
				logOpenAIWSModeInfo(
					"ingress_ws_context_window_rollover account_id=%d turn=%d conn_id=%s",
					account.ID,
					turn,
					truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
				)
			}
		}
		currentPreviousResponseID := openAIWSPayloadStringFromRaw(currentPayload, "previous_response_id")
		expectedPrev := strings.TrimSpace(lastTurnResponseID)
		toolSignals := ToolContinuationSignals{
			HasFunctionCallOutput: openAIWSRawPayloadHasToolCallOutput(currentPayload),
		}
		if toolSignals.HasFunctionCallOutput {
			var currentReqBody map[string]any
			if err := json.Unmarshal(currentPayload, &currentReqBody); err == nil {
				toolSignals = AnalyzeToolContinuationSignals(currentReqBody)
			}
		}
		hasFunctionCallOutput := toolSignals.HasFunctionCallOutput
		// store=false + function_call_output 场景必须有续链锚点。
		// 若客户端未传 previous_response_id，优先回填上一轮响应 ID，避免上游报 call_id 无法关联。
		if shouldInferIngressFunctionCallOutputPreviousResponseID(
			storeDisabled,
			turn,
			toolSignals,
			currentPreviousResponseID,
			expectedPrev,
		) {
			updatedPayload, setPrevErr := setPreviousResponseIDToRawPayload(currentPayload, expectedPrev)
			if setPrevErr != nil {
				logOpenAIWSModeInfo(
					"ingress_ws_function_call_output_prev_infer_skip account_id=%d turn=%d conn_id=%s reason=set_previous_response_id_error cause=%s expected_previous_response_id=%s",
					account.ID,
					turn,
					truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
					truncateOpenAIWSLogValue(setPrevErr.Error(), openAIWSLogValueMaxLen),
					summarizeHeaderValueForLog(expectedPrev),
				)
			} else {
				currentPayload = updatedPayload
				currentPayloadBytes = len(updatedPayload)
				currentPreviousResponseID = expectedPrev
				logOpenAIWSModeInfo(
					"ingress_ws_function_call_output_prev_infer account_id=%d turn=%d conn_id=%s action=set_previous_response_id previous_response_id=%s",
					account.ID,
					turn,
					truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
					summarizeHeaderValueForLog(expectedPrev),
				)
			}
		}
		nextReplayInput, nextReplayInputExists, replayInputErr := buildOpenAIWSReplayInputSequence(
			lastTurnReplayInput,
			lastTurnReplayInputExists,
			currentPayload,
			currentPreviousResponseID != "",
		)
		currentTurnReplayInputComplete := replayInputErr == nil && (currentPreviousResponseID == "" ||
			(lastTurnReplayInputComplete && currentPreviousResponseID == lastTurnResponseID))
		if replayInputErr != nil {
			logOpenAIWSModeInfo(
				"ingress_ws_replay_input_skip account_id=%d turn=%d conn_id=%s reason=build_error cause=%s",
				account.ID,
				turn,
				truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
				truncateOpenAIWSLogValue(replayInputErr.Error(), openAIWSLogValueMaxLen),
			)
			currentTurnReplayInput = nil
			currentTurnReplayInputExists = false
		} else {
			currentTurnReplayInput = nextReplayInput
			currentTurnReplayInputExists = nextReplayInputExists
		}
		replayHasFunctionCallOutput := currentTurnReplayInputExists &&
			openAIWSRawItemsHasFunctionCallOutput(currentTurnReplayInput)
		hasFunctionCallOutput = hasFunctionCallOutput || replayHasFunctionCallOutput
		if storeDisabled && turn > 1 && currentPreviousResponseID != "" {
			shouldKeepPreviousResponseID := false
			strictReason := ""
			var strictErr error
			if lastTurnStrictState != nil {
				shouldKeepPreviousResponseID, strictReason, strictErr = shouldKeepIngressPreviousResponseIDWithStrictState(
					lastTurnStrictState,
					currentPayload,
					lastTurnResponseID,
					hasFunctionCallOutput,
				)
			} else {
				shouldKeepPreviousResponseID, strictReason, strictErr = shouldKeepIngressPreviousResponseID(
					lastTurnPayload,
					currentPayload,
					lastTurnResponseID,
					hasFunctionCallOutput,
				)
			}
			if strictErr != nil {
				logOpenAIWSModeInfo(
					"ingress_ws_prev_response_strict_eval account_id=%d turn=%d conn_id=%s action=keep_previous_response_id reason=%s cause=%s previous_response_id=%s expected_previous_response_id=%s has_function_call_output=%v",
					account.ID,
					turn,
					truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
					normalizeOpenAIWSLogValue(strictReason),
					truncateOpenAIWSLogValue(strictErr.Error(), openAIWSLogValueMaxLen),
					summarizeHeaderValueForLog(currentPreviousResponseID),
					summarizeHeaderValueForLog(expectedPrev),
					hasFunctionCallOutput,
				)
			} else if !shouldKeepPreviousResponseID {
				updatedPayload, removed, dropErr := dropPreviousResponseIDFromRawPayload(currentPayload)
				if dropErr != nil || !removed {
					dropReason := "not_removed"
					if dropErr != nil {
						dropReason = "drop_error"
					}
					logOpenAIWSModeInfo(
						"ingress_ws_prev_response_strict_eval account_id=%d turn=%d conn_id=%s action=keep_previous_response_id reason=%s drop_reason=%s previous_response_id=%s expected_previous_response_id=%s has_function_call_output=%v",
						account.ID,
						turn,
						truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
						normalizeOpenAIWSLogValue(strictReason),
						normalizeOpenAIWSLogValue(dropReason),
						summarizeHeaderValueForLog(currentPreviousResponseID),
						summarizeHeaderValueForLog(expectedPrev),
						hasFunctionCallOutput,
					)
				} else {
					updatedWithInput, setInputErr := setOpenAIWSPayloadInputSequence(
						updatedPayload,
						currentTurnReplayInput,
						currentTurnReplayInputExists,
					)
					if setInputErr != nil {
						logOpenAIWSModeInfo(
							"ingress_ws_prev_response_strict_eval account_id=%d turn=%d conn_id=%s action=keep_previous_response_id reason=%s drop_reason=set_full_input_error previous_response_id=%s expected_previous_response_id=%s cause=%s has_function_call_output=%v",
							account.ID,
							turn,
							truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
							normalizeOpenAIWSLogValue(strictReason),
							summarizeHeaderValueForLog(currentPreviousResponseID),
							summarizeHeaderValueForLog(expectedPrev),
							truncateOpenAIWSLogValue(setInputErr.Error(), openAIWSLogValueMaxLen),
							hasFunctionCallOutput,
						)
					} else {
						currentPayload = updatedWithInput
						currentPayloadBytes = len(updatedWithInput)
						logOpenAIWSModeInfo(
							"ingress_ws_prev_response_strict_eval account_id=%d turn=%d conn_id=%s action=drop_previous_response_id_full_create reason=%s previous_response_id=%s expected_previous_response_id=%s has_function_call_output=%v",
							account.ID,
							turn,
							truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
							normalizeOpenAIWSLogValue(strictReason),
							summarizeHeaderValueForLog(currentPreviousResponseID),
							summarizeHeaderValueForLog(expectedPrev),
							hasFunctionCallOutput,
						)
						currentPreviousResponseID = ""
					}
				}
			}
		}
		attachNativeCurrentTurnRetryIfSafe := func(err error, fallbackStage string) error {
			if err == nil || turn <= 1 || !currentTurnReplayInputComplete || !currentTurnReplayInputExists {
				return err
			}
			if OpenAIWSIngressTurnWroteDownstream(err) ||
				isOpenAIWSClientDisconnectTurnErr(err) ||
				IsOpenAIWSIngressLeaseLost(ctx, err) ||
				IsOpenAIWSSessionPreempted(ctx, err) ||
				(ctx != nil && ctx.Err() != nil) {
				return err
			}
			var failoverErr *UpstreamFailoverError
			if !IsOpenAIWSSilentRetrySafe(err) && !(errors.As(err, &failoverErr) && failoverErr != nil) {
				return err
			}
			if !canReplayOpenAIWSInputSequence(currentTurnReplayInput, currentTurnReplayInputExists) {
				return err
			}
			retryPayload, safe, _ := buildOpenAIWSCurrentTurnRetryPayload(
				currentPayload,
				currentTurnReplayInput,
				currentTurnReplayInputExists,
				currentClientRequestedModel,
			)
			if !safe || len(retryPayload) == 0 {
				return err
			}
			stage := fallbackStage
			cause := err
			var turnErr *openAIWSIngressTurnError
			if errors.As(err, &turnErr) && turnErr != nil {
				if strings.TrimSpace(turnErr.stage) != "" {
					stage = turnErr.stage
				}
				if turnErr.cause != nil {
					cause = turnErr.cause
				}
			}
			return wrapOpenAIWSIngressTurnErrorWithRetry(stage, cause, false, retryPayload)
		}
		forcePreferredConn := isStrictAffinityTurn(currentPayload)
		if sessionLease == nil {
			acquiredLease, acquireErr := acquireTurnLease(turn, preferredConnID, forcePreferredConn, turnRetry > 0, currentUpstreamAccountModel)
			if acquireErr != nil {
				if IsOpenAIWSSessionPreempted(ctx, acquireErr) || IsOpenAIWSIngressLeaseLost(ctx, acquireErr) {
					return acquireErr
				}
				return attachNativeCurrentTurnRetryIfSafe(fmt.Errorf("acquire upstream websocket: %w", acquireErr), "acquire_conn")
			}
			sessionLease = acquiredLease
			sessionConnID = strings.TrimSpace(sessionLease.ConnID())
			if storeDisabled {
				pinSessionConn(sessionConnID)
			} else {
				unpinSessionConn(sessionConnID)
			}
		}
		if account.IsOpenAIOAuthLike() && sessionLease.initializedWithoutWebSearch() && openAIWSWebSearchDeclared(currentPayload) {
			fullPayload, safe, err := buildOpenAIWSCurrentTurnRetryPayload(currentPayload, currentTurnReplayInput, currentTurnReplayInputExists, "")
			if err != nil {
				return fmt.Errorf("rebuild websocket input for web search activation: %w", err)
			}
			if !safe || !currentTurnReplayInputComplete {
				return NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "web search activation requires complete input history; please reconnect with full input", nil)
			}
			logOpenAIWSModeInfo("ingress_ws_web_search_activation account_id=%d turn=%d action=reconnect", account.ID, turn)
			resetSessionLease(true)
			acquiredLease, acquireErr := acquireTurnLease(turn, "", false, true, currentUpstreamAccountModel)
			if acquireErr != nil {
				if IsOpenAIWSSessionPreempted(ctx, acquireErr) || IsOpenAIWSIngressLeaseLost(ctx, acquireErr) {
					return acquireErr
				}
				return attachNativeCurrentTurnRetryIfSafe(fmt.Errorf("acquire upstream websocket for web search activation: %w", acquireErr), "acquire_conn")
			}
			sessionLease = acquiredLease
			sessionConnID = strings.TrimSpace(sessionLease.ConnID())
			pinSessionConn(sessionConnID)
			currentPayload = fullPayload
			currentPayloadBytes = len(fullPayload)
			currentPreviousResponseID = ""
			forcePreferredConn = false
		}
		shouldPreflightPing := turn > 1 && sessionLease != nil && turnRetry == 0
		if shouldPreflightPing && openAIWSIngressPreflightPingIdle > 0 && !lastTurnFinishedAt.IsZero() {
			if time.Since(lastTurnFinishedAt) < openAIWSIngressPreflightPingIdle {
				shouldPreflightPing = false
			}
		}
		if shouldPreflightPing {
			if pingErr := sessionLease.PingWithTimeout(openAIWSProbePingTO); pingErr != nil {
				logOpenAIWSModeInfo(
					"ingress_ws_upstream_preflight_ping_fail account_id=%d turn=%d conn_id=%s cause=%s",
					account.ID,
					turn,
					truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
					truncateOpenAIWSLogValue(pingErr.Error(), openAIWSLogValueMaxLen),
				)
				if forcePreferredConn {
					// 携带 function_call_output 的请求不能丢弃 previous_response_id：
					// 上游 API 需要 response chain 来匹配 tool_result 与之前的 tool_use，
					// 丢弃后会导致 "No tool call found for function call output" 400 错误。
					hasFCOutput := hasFunctionCallOutput
					if !turnPrevRecoveryTried && currentPreviousResponseID != "" && !hasFCOutput {
						updatedPayload, removed, dropErr := dropPreviousResponseIDFromRawPayload(currentPayload)
						if dropErr != nil || !removed {
							reason := "not_removed"
							if dropErr != nil {
								reason = "drop_error"
							}
							logOpenAIWSModeInfo(
								"ingress_ws_preflight_ping_recovery_skip account_id=%d turn=%d conn_id=%s reason=%s previous_response_id=%s",
								account.ID,
								turn,
								truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
								normalizeOpenAIWSLogValue(reason),
								summarizeHeaderValueForLog(currentPreviousResponseID),
							)
						} else {
							updatedWithInput, setInputErr := setOpenAIWSPayloadInputSequence(
								updatedPayload,
								currentTurnReplayInput,
								currentTurnReplayInputExists,
							)
							if setInputErr != nil {
								logOpenAIWSModeInfo(
									"ingress_ws_preflight_ping_recovery_skip account_id=%d turn=%d conn_id=%s reason=set_full_input_error previous_response_id=%s cause=%s",
									account.ID,
									turn,
									truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
									summarizeHeaderValueForLog(currentPreviousResponseID),
									truncateOpenAIWSLogValue(setInputErr.Error(), openAIWSLogValueMaxLen),
								)
							} else {
								logOpenAIWSModeInfo(
									"ingress_ws_preflight_ping_recovery account_id=%d turn=%d conn_id=%s action=drop_previous_response_id_retry previous_response_id=%s",
									account.ID,
									turn,
									truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
									summarizeHeaderValueForLog(currentPreviousResponseID),
								)
								turnPrevRecoveryTried = true
								currentPayload = updatedWithInput
								currentPayloadBytes = len(updatedWithInput)
								resetSessionLease(true)
								skipBeforeTurn = true
								continue
							}
						}
					}
					if hasFCOutput && currentPreviousResponseID != "" {
						logOpenAIWSModeInfo(
							"ingress_ws_preflight_ping_recovery_skip account_id=%d turn=%d conn_id=%s reason=function_call_output action=fail_close previous_response_id=%s",
							account.ID,
							turn,
							truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
							summarizeHeaderValueForLog(currentPreviousResponseID),
						)
					}
					resetSessionLease(true)
					return NewOpenAIWSClientCloseError(
						coderws.StatusPolicyViolation,
						"upstream continuation connection is unavailable; please restart the conversation",
						pingErr,
					)
				}
				resetSessionLease(true)

				acquiredLease, acquireErr := acquireTurnLease(turn, preferredConnID, forcePreferredConn, false, currentUpstreamAccountModel)
				if acquireErr != nil {
					if IsOpenAIWSSessionPreempted(ctx, acquireErr) || IsOpenAIWSIngressLeaseLost(ctx, acquireErr) {
						return acquireErr
					}
					return attachNativeCurrentTurnRetryIfSafe(fmt.Errorf("acquire upstream websocket after preflight ping fail: %w", acquireErr), "acquire_conn")
				}
				sessionLease = acquiredLease
				sessionConnID = strings.TrimSpace(sessionLease.ConnID())
				if storeDisabled {
					pinSessionConn(sessionConnID)
				}
			}
		}
		connID := sessionConnID
		if currentPreviousResponseID != "" {
			chainedFromLast := expectedPrev != "" && currentPreviousResponseID == expectedPrev
			currentPreviousResponseIDKind := ClassifyOpenAIPreviousResponseIDKind(currentPreviousResponseID)
			logOpenAIWSModeInfo(
				"ingress_ws_turn_chain account_id=%d turn=%d conn_id=%s previous_response_id=%s previous_response_id_kind=%s last_turn_response_id=%s chained_from_last=%v preferred_conn_id=%s header_session_id=%s header_conversation_id=%s has_turn_state=%v turn_state_len=%d has_prompt_cache_key=%v store_disabled=%v",
				account.ID,
				turn,
				truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
				summarizeHeaderValueForLog(currentPreviousResponseID),
				normalizeOpenAIWSLogValue(currentPreviousResponseIDKind),
				summarizeHeaderValueForLog(expectedPrev),
				chainedFromLast,
				truncateOpenAIWSLogValue(preferredConnID, openAIWSIDValueMaxLen),
				openAIWSHeaderValueForLog(baseAcquireReq.Headers, "session_id"),
				openAIWSHeaderValueForLog(baseAcquireReq.Headers, "conversation_id"),
				turnState != "",
				len(turnState),
				openAIWSPayloadStringFromRaw(currentPayload, "prompt_cache_key") != "",
				storeDisabled,
			)
		}

		lastTurnClean = false
		result, relayErr := sendAndRelay(turn, sessionLease, currentPayload, currentPayloadBytes, currentClientRequestedModel, currentUpstreamAccountModel, currentImageBillingModel, currentImageSizeTier, currentImageInputSize)
		if relayErr != nil {
			lastTurnClean = false
			if IsOpenAIWSSessionPreempted(ctx, relayErr) {
				preemptErr := relayErr
				if !IsOpenAIWSSessionPreemptedError(preemptErr) {
					preemptErr = context.Cause(ctx)
				}
				if hooks != nil && hooks.AfterTurn != nil {
					hooks.AfterTurn(turn, result, preemptErr)
				}
				sessionLease.AbortAndMarkBroken()
				return preemptErr
			}
			if IsOpenAIWSIngressLeaseLost(ctx, relayErr) {
				leaseErr := relayErr
				if !errors.Is(leaseErr, ErrOpenAIWSIngressLeaseLost) {
					leaseErr = newOpenAIWSIngressLeaseLostCloseError(context.Cause(ctx), OpenAIWSTerminalEventWritten(relayErr), OpenAIWSClientAlreadyClosed(relayErr))
				}
				if hooks != nil && hooks.AfterTurn != nil {
					hooks.AfterTurn(turn, result, leaseErr)
				}
				sessionLease.AbortAndMarkBroken()
				return leaseErr
			}
			if !isOpenAIWSClientDisconnectTurnErr(relayErr) {
				if recoverIngressPrevResponseNotFound(relayErr, turn, connID) {
					continue
				}
				if retryIngressTurn(relayErr, turn, connID) {
					continue
				}
			}
			// Keep the ingress-turn wrapper on the returned error and lazily
			// attach a validated current-turn retry payload for turn > 1
			// pre-output failures (V12-R72 / V12-R73 / V12-R93).
			finalErr := attachNativeCurrentTurnRetryIfSafe(relayErr, "read_upstream")
			if hooks != nil && hooks.AfterTurn != nil {
				hooks.AfterTurn(turn, result, finalErr)
			}
			if isOpenAIWSClientDisconnectTurnErr(finalErr) || (ctx != nil && ctx.Err() != nil) {
				sessionLease.AbortAndMarkBroken()
			} else {
				sessionLease.MarkBroken()
			}
			return finalErr
		}
		turnRetry = 0
		turnPrevRecoveryTried = false
		lastTurnFinishedAt = time.Now()
		if result != nil && result.ClientDisconnect {
			lastTurnClean = false
			sessionLease.AbortAndMarkBroken()
			if hooks != nil && hooks.AfterTurn != nil {
				hooks.AfterTurn(turn, result, nil)
			}
			if cause := context.Cause(ctx); errors.Is(cause, ErrOpenAIWSIngressLeaseLost) {
				return newOpenAIWSIngressLeaseLostCloseError(cause, false, false)
			}
			return nil
		}
		lastTurnClean = true
		if hooks != nil && hooks.AfterTurn != nil {
			hooks.AfterTurn(turn, result, nil)
		}
		if result == nil {
			return errors.New("websocket turn result is nil")
		}
		if cause := context.Cause(ctx); errors.Is(cause, ErrOpenAIWSIngressLeaseLost) {
			return newOpenAIWSIngressLeaseLostCloseError(cause, true, false)
		}
		responseID := strings.TrimSpace(result.RequestID)
		lastTurnResponseID = responseID
		lastTurnPayload = cloneOpenAIWSPayloadBytes(currentPayload)
		lastTurnReplayInput = currentTurnReplayInput
		lastTurnReplayInputExists = currentTurnReplayInputExists
		lastTurnReplayInputComplete = currentTurnReplayInputComplete
		if result.wsReplayInputExists {
			lastTurnReplayInput = combineOpenAIWSReplayItems(lastTurnReplayInput, result.wsReplayInput)
			lastTurnReplayInputExists = true
		}
		nextStrictState, strictStateErr := buildOpenAIWSIngressPreviousTurnStrictState(currentPayload)
		if strictStateErr != nil {
			lastTurnStrictState = nil
			logOpenAIWSModeInfo(
				"ingress_ws_prev_response_strict_state_skip account_id=%d turn=%d conn_id=%s reason=build_error cause=%s",
				account.ID,
				turn,
				truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
				truncateOpenAIWSLogValue(strictStateErr.Error(), openAIWSLogValueMaxLen),
			)
		} else {
			lastTurnStrictState = nextStrictState
		}

		if responseID != "" && stateStore != nil {
			ttl := s.openAIWSResponseStickyTTL()
			logOpenAIWSBindResponseAccountWarn(groupID, account.ID, responseID, stateStore.BindResponseAccount(ctx, groupID, responseID, account.ID, ttl))
			stateStore.BindResponseConn(responseID, connID, ttl)
		}
		if stateStore != nil && storeDisabled && sessionHash != "" {
			stateStore.BindSessionConn(groupID, sessionHash, connID, s.openAIWSSessionStickyTTL())
		}
		if connID != "" {
			preferredConnID = connID
		}

		nextClientMessage, readErr := readClientMessage()
		if readErr != nil {
			var clientCloseErr *OpenAIWSClientCloseError
			if errors.As(readErr, &clientCloseErr) {
				return readErr
			}
			if isOpenAIWSClientDisconnectError(readErr) {
				closeStatus, closeReason := summarizeOpenAIWSReadCloseError(readErr)
				logOpenAIWSModeInfo(
					"ingress_ws_client_closed account_id=%d conn_id=%s close_status=%s close_reason=%s",
					account.ID,
					truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
					closeStatus,
					truncateOpenAIWSLogValue(closeReason, openAIWSHeaderValueMaxLen),
				)
				return nil
			}
			return fmt.Errorf("read client websocket request: %w", readErr)
		}

		nextPayload, parseErr := parseClientPayload(nextClientMessage, false, false, inheritedModel)
		if parseErr != nil {
			return parseErr
		}
		nextRoutingFields := gjson.GetManyBytes(nextPayload.payloadRaw, "model", "service_tier")
		if nextPayload.promptCacheKey != "" {
			// ingress 会话在整个客户端 WS 生命周期内复用同一上游连接；
			// prompt_cache_key 对握手头的更新仅在未来需要重新建连时生效。
			updatedHeaders, _ := s.buildOpenAIWSHeaders(
				c, account, token, wsDecision, isCodexCLI, turnState,
				strings.TrimSpace(c.GetHeader(openAIWSTurnMetadataHeader)), nextPayload.promptCacheKey,
				nextRoutingFields[0].String(), nextRoutingFields[1].String(),
			)
			baseAcquireReq.Headers = updatedHeaders
		} else {
			baseAcquireReq.Headers = cloneHeader(baseAcquireReq.Headers)
		}
		// 每轮按本轮模型和 tier 更新路由提示，仅在需要重新建连时生效（上游 815035fcc）。
		setOpenAICodexRoutingHint(baseAcquireReq.Headers, account, nextRoutingFields[0].String(), nextRoutingFields[1].String())
		if nextPayload.previousResponseID != "" {
			expectedPrev := strings.TrimSpace(lastTurnResponseID)
			chainedFromLast := expectedPrev != "" && nextPayload.previousResponseID == expectedPrev
			nextPreviousResponseIDKind := ClassifyOpenAIPreviousResponseIDKind(nextPayload.previousResponseID)
			logOpenAIWSModeInfo(
				"ingress_ws_next_turn_chain account_id=%d turn=%d next_turn=%d conn_id=%s previous_response_id=%s previous_response_id_kind=%s last_turn_response_id=%s chained_from_last=%v has_prompt_cache_key=%v store_disabled=%v",
				account.ID,
				turn,
				turn+1,
				truncateOpenAIWSLogValue(connID, openAIWSIDValueMaxLen),
				summarizeHeaderValueForLog(nextPayload.previousResponseID),
				normalizeOpenAIWSLogValue(nextPreviousResponseIDKind),
				summarizeHeaderValueForLog(expectedPrev),
				chainedFromLast,
				nextPayload.promptCacheKey != "",
				storeDisabled,
			)
		}
		if stateStore != nil && nextPayload.previousResponseID != "" {
			if stickyConnID, ok := stateStore.GetResponseConn(nextPayload.previousResponseID); ok {
				if sessionConnID != "" && stickyConnID != "" && stickyConnID != sessionConnID {
					logOpenAIWSModeInfo(
						"ingress_ws_keep_session_conn account_id=%d turn=%d conn_id=%s sticky_conn_id=%s previous_response_id=%s",
						account.ID,
						turn,
						truncateOpenAIWSLogValue(sessionConnID, openAIWSIDValueMaxLen),
						truncateOpenAIWSLogValue(stickyConnID, openAIWSIDValueMaxLen),
						summarizeHeaderValueForLog(nextPayload.previousResponseID),
					)
				} else {
					preferredConnID = stickyConnID
				}
			}
		}
		currentPayload = nextPayload.payloadRaw
		currentClientRequestedModel = nextPayload.clientRequestedModel
		currentChannelResolvedModel = nextPayload.channelResolvedModel
		currentUpstreamAccountModel = nextPayload.upstreamAccountModel
		currentImageBillingModel = nextPayload.imageBillingModel
		currentImageSizeTier = nextPayload.imageSizeTier
		currentImageInputSize = nextPayload.imageInputSize
		currentPayloadBytes = nextPayload.payloadBytes
		storeDisabled = s.isOpenAIWSStoreDisabledInRequestRaw(currentPayload, account)
		if !storeDisabled {
			unpinSessionConn(sessionConnID)
		}
		turn++
	}
}

// openAIWSTeamDialFailover keeps the native ctx_pool handshake path on the
// same durable Team breaker contract as passthrough and HTTP bridge paths.
func (s *OpenAIGatewayService) openAIWSTeamDialFailover(ctx context.Context, account *Account, dialErr *openAIWSDialError, canonicalModel ...string) *UpstreamFailoverError {
	if account == nil || dialErr == nil || account.Platform != PlatformOpenAI ||
		!IsOpenAITeamWorkspaceDeactivated(dialErr.StatusCode, dialErr.ResponseBody) {
		return nil
	}
	s.handleOpenAIAccountUpstreamError(ctx, account, dialErr.StatusCode, dialErr.ResponseHeaders, dialErr.ResponseBody, firstRequestedModel(canonicalModel))
	return &UpstreamFailoverError{
		StatusCode:        dialErr.StatusCode,
		ResponseBody:      append([]byte(nil), dialErr.ResponseBody...),
		ResponseHeaders:   cloneHeader(dialErr.ResponseHeaders),
		NextAccountAction: NextAccountRetry,
	}
}

func (s *OpenAIGatewayService) isOpenAIWSGeneratePrewarmEnabled() bool {
	return s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled
}

// performOpenAIWSGeneratePrewarm 在 WSv2 下执行可选的 generate=false 预热。
// 预热默认关闭，仅在配置开启后生效；失败时按可恢复错误回退到 HTTP。
func (s *OpenAIGatewayService) performOpenAIWSGeneratePrewarm(
	ctx context.Context,
	lease *openAIWSConnLease,
	decision OpenAIWSProtocolDecision,
	payload map[string]any,
	previousResponseID string,
	reqBody map[string]any,
	account *Account,
	stateStore OpenAIWSStateStore,
	groupID int64,
) error {
	prewarmModel, _ := reqBody["model"].(string)
	if s == nil {
		return nil
	}
	if lease == nil || account == nil {
		logOpenAIWSModeInfo("prewarm_skip reason=invalid_state has_lease=%v has_account=%v", lease != nil, account != nil)
		return nil
	}
	connID := strings.TrimSpace(lease.ConnID())
	if !s.isOpenAIWSGeneratePrewarmEnabled() {
		return nil
	}
	if decision.Transport != OpenAIUpstreamTransportResponsesWebsocketV2 {
		logOpenAIWSModeInfo(
			"prewarm_skip account_id=%d conn_id=%s reason=transport_not_v2 transport=%s",
			account.ID,
			connID,
			normalizeOpenAIWSLogValue(string(decision.Transport)),
		)
		return nil
	}
	if strings.TrimSpace(previousResponseID) != "" {
		logOpenAIWSModeInfo(
			"prewarm_skip account_id=%d conn_id=%s reason=has_previous_response_id previous_response_id=%s",
			account.ID,
			connID,
			summarizeHeaderValueForLog(previousResponseID),
		)
		return nil
	}
	if lease.IsPrewarmed() || lease.IsInitialized() {
		logOpenAIWSModeInfo("prewarm_skip account_id=%d conn_id=%s reason=already_prewarmed", account.ID, connID)
		return nil
	}
	if NeedsToolContinuation(reqBody) {
		logOpenAIWSModeInfo("prewarm_skip account_id=%d conn_id=%s reason=tool_continuation", account.ID, connID)
		return nil
	}
	prewarmStart := time.Now()
	logOpenAIWSModeInfo("prewarm_start account_id=%d conn_id=%s", account.ID, connID)

	prewarmPayload := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		prewarmPayload[k] = v
	}
	prewarmPayload["generate"] = false
	prewarmPayloadJSON := payloadAsJSONBytes(prewarmPayload)

	if err := lease.WriteJSONWithContextTimeout(ctx, prewarmPayload, s.openAIWSWriteTimeout()); err != nil {
		lease.MarkBroken()
		logOpenAIWSModeInfo(
			"prewarm_write_fail account_id=%d conn_id=%s cause=%s",
			account.ID,
			connID,
			truncateOpenAIWSLogValue(err.Error(), openAIWSLogValueMaxLen),
		)
		return wrapOpenAIWSFallback("prewarm_write", err)
	}
	logOpenAIWSModeInfo("prewarm_write_sent account_id=%d conn_id=%s payload_bytes=%d", account.ID, connID, len(prewarmPayloadJSON))

	prewarmResponseID := ""
	prewarmEventCount := 0
	prewarmTerminalCount := 0
	for {
		message, readErr := lease.ReadMessageWithContextTimeout(ctx, s.openAIWSReadTimeout())
		if readErr != nil {
			lease.MarkBroken()
			closeStatus, closeReason := summarizeOpenAIWSReadCloseError(readErr)
			logOpenAIWSModeInfo(
				"prewarm_read_fail account_id=%d conn_id=%s close_status=%s close_reason=%s cause=%s events=%d",
				account.ID,
				connID,
				closeStatus,
				closeReason,
				truncateOpenAIWSLogValue(readErr.Error(), openAIWSLogValueMaxLen),
				prewarmEventCount,
			)
			return wrapOpenAIWSFallback("prewarm_"+classifyOpenAIWSReadFallbackReason(readErr), readErr)
		}

		eventType, eventResponseID, _ := parseOpenAIWSEventEnvelope(message)
		if eventType == "" {
			continue
		}
		prewarmEventCount++
		if prewarmResponseID == "" && eventResponseID != "" {
			prewarmResponseID = eventResponseID
		}
		if prewarmEventCount <= openAIWSPrewarmEventLogHead || eventType == "error" || isOpenAIWSTerminalEvent(eventType) {
			logOpenAIWSModeInfo(
				"prewarm_event account_id=%d conn_id=%s idx=%d type=%s bytes=%d",
				account.ID,
				connID,
				prewarmEventCount,
				truncateOpenAIWSLogValue(eventType, openAIWSLogValueMaxLen),
				len(message),
			)
		}

		if eventType == "error" {
			errCodeRaw, errTypeRaw, errMsgRaw := parseOpenAIWSErrorEventFields(message)
			s.persistOpenAIWSRateLimitSignal(ctx, account, lease.HandshakeHeaders(), message, errCodeRaw, errTypeRaw, errMsgRaw, prewarmModel)
			errMsg := strings.TrimSpace(errMsgRaw)
			if errMsg == "" {
				errMsg = "OpenAI websocket prewarm error"
			}
			fallbackReason, canFallback := classifyOpenAIWSErrorEventFromRaw(errCodeRaw, errTypeRaw, errMsgRaw)
			errCode, errType, errMessage := summarizeOpenAIWSErrorEventFieldsFromRaw(errCodeRaw, errTypeRaw, errMsgRaw)
			logOpenAIWSModeInfo(
				"prewarm_error_event account_id=%d conn_id=%s idx=%d fallback_reason=%s can_fallback=%v err_code=%s err_type=%s err_message=%s",
				account.ID,
				connID,
				prewarmEventCount,
				truncateOpenAIWSLogValue(fallbackReason, openAIWSLogValueMaxLen),
				canFallback,
				errCode,
				errType,
				errMessage,
			)
			lease.MarkBroken()
			if canFallback {
				return wrapOpenAIWSFallback("prewarm_"+fallbackReason, errors.New(errMsg))
			}
			return wrapOpenAIWSFallback("prewarm_error_event", errors.New(errMsg))
		}

		if isOpenAIWSTerminalEvent(eventType) {
			prewarmTerminalCount++
			break
		}
	}

	lease.MarkPrewarmed()
	if prewarmResponseID != "" && stateStore != nil {
		ttl := s.openAIWSResponseStickyTTL()
		logOpenAIWSBindResponseAccountWarn(groupID, account.ID, prewarmResponseID, stateStore.BindResponseAccount(ctx, groupID, prewarmResponseID, account.ID, ttl))
		stateStore.BindResponseConn(prewarmResponseID, lease.ConnID(), ttl)
	}
	logOpenAIWSModeInfo(
		"prewarm_done account_id=%d conn_id=%s response_id=%s events=%d terminal_events=%d duration_ms=%d",
		account.ID,
		connID,
		summarizeOptionalOpenAIWSIdentifierForLog(prewarmResponseID),
		prewarmEventCount,
		prewarmTerminalCount,
		time.Since(prewarmStart).Milliseconds(),
	)
	return nil
}

func payloadAsJSON(payload map[string]any) string {
	return string(payloadAsJSONBytes(payload))
}

func payloadAsJSONBytes(payload map[string]any) []byte {
	if len(payload) == 0 {
		return []byte("{}")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return []byte("{}")
	}
	return body
}

func isOpenAIWSTerminalEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
		return true
	default:
		return false
	}
}

func normalizeOpenAIWSTerminalEvent(eventType string) string {
	switch strings.TrimSpace(eventType) {
	case "response.completed":
		return "response.completed"
	case "response.done":
		return "response.done"
	case "response.failed":
		return "response.failed"
	case "response.incomplete":
		return "response.incomplete"
	case "response.cancelled", "response.canceled":
		return "response.cancelled"
	default:
		return ""
	}
}

func openAIWSPayloadTransientStatus(payload []byte) int {
	if len(payload) == 0 {
		return 0
	}
	status := int(gjson.GetBytes(payload, "response.error.status_code").Int())
	if status == 0 {
		status = int(gjson.GetBytes(payload, "response.error.status").Int())
	}
	if status == 0 {
		status = int(gjson.GetBytes(payload, "error.status_code").Int())
	}
	if status == 0 {
		status = int(gjson.GetBytes(payload, "error.status").Int())
	}
	if shouldCooldownOpenAITransientUpstreamError(status, payload) {
		return status
	}
	if status != 0 {
		return 0
	}
	code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "response.error.code").String()))
	errType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "response.error.type").String()))
	if code == "" {
		code = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.code").String()))
	}
	if errType == "" {
		errType = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.type").String()))
	}
	switch {
	case code == "server_is_overloaded", code == "slow_down":
		return http.StatusServiceUnavailable
	case strings.Contains(code, "server_error"),
		strings.Contains(code, "internal_error"),
		strings.Contains(code, "upstream_error"),
		strings.Contains(errType, "server_error"),
		strings.Contains(errType, "internal_error"),
		strings.Contains(errType, "upstream_error"):
		return http.StatusInternalServerError
	default:
		return 0
	}
}

func (s *OpenAIGatewayService) handleOpenAIWSTerminalTransientFailure(
	ctx context.Context,
	account *Account,
	canonicalModel string,
	headers http.Header,
	payload []byte,
) string {
	eventType, _, _ := parseOpenAIWSEventEnvelope(payload)
	terminalEvent := normalizeOpenAIWSTerminalEvent(eventType)
	if terminalEvent != "response.failed" {
		return terminalEvent
	}
	status := openAIWSPayloadTransientStatus(payload)
	if status != 0 {
		if status == http.StatusTooManyRequests {
			// payload 是已建立连接后的语义错误事件，握手 quota 头只保留给 OAuth Spark。
			headers = openAIWSSemantic429Headers(account, canonicalModel, headers)
		}
		s.handleOpenAIAccountUpstreamError(ctx, account, status, headers, payload, canonicalModel)
	}
	return terminalEvent
}

func isOpenAIWSTokenEvent(eventType string) bool {
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return false
	}
	switch eventType {
	case "response.created", "response.in_progress", "response.output_item.added", "response.output_item.done":
		return false
	}
	if strings.Contains(eventType, ".delta") {
		return true
	}
	if strings.HasPrefix(eventType, "response.output_text") {
		return true
	}
	if strings.HasPrefix(eventType, "response.output") {
		return true
	}
	// 终止事件（response.completed/done/failed/...）由 isOpenAIWSTerminalEvent 单独处理。
	// 不能把它们当作 token event，否则当上游没有可识别的 delta 时，
	// firstTokenMs 会被填到终止时刻，等于把"总耗时"误报为"首 token 延迟"。
	return false
}

func replaceOpenAIWSMessageModel(message []byte, fromModel, toModel string) []byte {
	if len(message) == 0 {
		return message
	}
	if strings.TrimSpace(fromModel) == "" || strings.TrimSpace(toModel) == "" || fromModel == toModel {
		return message
	}
	if !bytes.Contains(message, []byte(`"model"`)) || !bytes.Contains(message, []byte(fromModel)) {
		return message
	}
	modelValues := gjson.GetManyBytes(message, "model", "response.model")
	replaceModel := modelValues[0].Exists() && modelValues[0].Str == fromModel
	replaceResponseModel := modelValues[1].Exists() && modelValues[1].Str == fromModel
	if !replaceModel && !replaceResponseModel {
		return message
	}
	updated := message
	if replaceModel {
		if next, err := sjson.SetBytes(updated, "model", toModel); err == nil {
			updated = next
		}
	}
	if replaceResponseModel {
		if next, err := sjson.SetBytes(updated, "response.model", toModel); err == nil {
			updated = next
		}
	}
	return updated
}

func populateOpenAIUsageFromResponseJSON(body []byte, usage *OpenAIUsage) {
	if usage == nil || len(body) == 0 {
		return
	}
	if parsed, ok := extractOpenAIUsageFromJSONBytes(body); ok {
		// A terminal snapshot with any tokens is authoritative as a whole; an
		// all-zero terminal must not erase progressive counters (V07-T50).
		if !openAIUsageHasTokens(&parsed) && openAIUsageHasTokens(usage) {
			return
		}
		*usage = parsed
	}
}

func getOpenAIGroupIDFromContext(c *gin.Context) int64 {
	if c == nil {
		return 0
	}
	value, exists := c.Get("api_key")
	if !exists {
		return 0
	}
	apiKey, ok := value.(*APIKey)
	if !ok || apiKey == nil || apiKey.GroupID == nil {
		return 0
	}
	return *apiKey.GroupID
}

// SelectAccountByPreviousResponseID 按 previous_response_id 命中账号粘连。
// 未命中或账号不可用时返回 (nil, nil)，由调用方继续走常规调度；
// 存储读取或 DB 复核发生真实错误/超时/取消时保留绑定并返回错误，避免误删有效粘连。
func (s *OpenAIGatewayService) SelectAccountByPreviousResponseID(
	ctx context.Context,
	groupID *int64,
	previousResponseID string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requireCompact bool,
) (*AccountSelectionResult, error) {
	if s == nil {
		return nil, nil
	}
	ctx = s.withOpenAIQuotaAutoPauseContext(ctx)
	ctx = s.withOpenAIGroupPrivacyRequirement(ctx, groupID)
	responseID := strings.TrimSpace(previousResponseID)
	if responseID == "" {
		return nil, nil
	}
	store := s.getOpenAIWSStateStore()
	if store == nil {
		return nil, nil
	}

	accountID, err := store.GetResponseAccount(ctx, derefGroupID(groupID), responseID)
	if err != nil || accountID <= 0 {
		return nil, nil
	}
	if excludedIDs != nil {
		if _, excluded := excludedIDs[accountID]; excluded {
			return nil, nil
		}
	}

	account, err := s.getSchedulableAccount(ctx, accountID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			_ = store.DeleteResponseAccount(ctx, derefGroupID(groupID), responseID)
			return nil, nil
		}
		rememberOpenAISelectionFailure(ctx, err)
		return nil, fmt.Errorf("recheck OpenAI selection: %w", err)
	}
	if account == nil {
		_ = store.DeleteResponseAccount(ctx, derefGroupID(groupID), responseID)
		return nil, nil
	}
	// 非 WSv2 场景（如 force_http/全局关闭）不应使用 previous_response_id 粘连，
	// 以保持“回滚到 HTTP”后的历史行为一致性。
	if s.getOpenAIWSProtocolResolver().Resolve(account).Transport != OpenAIUpstreamTransportResponsesWebsocketV2 {
		return nil, nil
	}
	if shouldClearStickySession(account, requestedModel) || !account.IsOpenAI() || !account.IsSchedulable() {
		_ = store.DeleteResponseAccount(ctx, derefGroupID(groupID), responseID)
		return nil, nil
	}
	if !s.openAIAccountMatchesCurrentGroup(ctx, account, groupID) {
		return nil, nil
	}
	if s.openAIGroupRequiresPrivacySet(ctx, groupID) && !account.IsPrivacySet() {
		return nil, nil
	}
	// previous_response_id 粘连到的账号同样要过退役判定，否则 OAuth 账号上的 gpt-5.5 会话
	// 会一直粘在被上游拒绝的账号上（V02-T18）。
	if requestedModel != "" && !supportsOpenAIRequestModel(account, requestedModel, requireCompact) {
		return nil, nil
	}
	// Quota auto-pause must gate previous_response_id at both the snapshot and
	// DB-recheck stages; auto-pause is transient, so preserve the response binding.
	if paused, reason := shouldAutoPauseOpenAIAccountByQuota(ctx, account); paused {
		logOpenAIAccountAutoPausedByQuota(ctx, account, reason)
		return nil, nil
	}
	if s.schedulerSnapshot != nil && s.accountRepo != nil {
		if err := reserveOpenAISelectionAttempt(ctx, true); err != nil {
			rememberOpenAISelectionFailure(ctx, err)
			return nil, err
		}
		latest, latestErr := s.accountRepo.GetByID(ctx, account.ID)
		if latestErr != nil {
			if errors.Is(latestErr, ErrAccountNotFound) {
				_ = store.DeleteResponseAccount(ctx, derefGroupID(groupID), responseID)
				return nil, nil
			}
			rememberOpenAISelectionFailure(ctx, latestErr)
			return nil, fmt.Errorf("recheck OpenAI selection: %w", latestErr)
		}
		if latest == nil || latest.ID != account.ID {
			_ = store.DeleteResponseAccount(ctx, derefGroupID(groupID), responseID)
			return nil, nil
		}
		if shouldClearStickySession(latest, requestedModel) || !latest.IsOpenAI() || !latest.IsSchedulable() {
			_ = store.DeleteResponseAccount(ctx, derefGroupID(groupID), responseID)
			return nil, nil
		}
		if !s.openAIAccountMatchesCurrentGroup(ctx, latest, groupID) {
			return nil, nil
		}
		if s.openAIGroupRequiresPrivacySet(ctx, groupID) && !latest.IsPrivacySet() {
			return nil, nil
		}
		if requestedModel != "" && !supportsOpenAIRequestModel(latest, requestedModel, requireCompact) {
			return nil, nil
		}
		if paused, reason := shouldAutoPauseOpenAIAccountByQuota(ctx, latest); paused {
			logOpenAIAccountAutoPausedByQuota(ctx, latest, reason)
			return nil, nil
		}
		account = s.validateOpenAIDBAccount(ctx, latest, requestedModel, requireCompact)
		if account == nil {
			_ = store.DeleteResponseAccount(ctx, derefGroupID(groupID), responseID)
			return nil, nil
		}
	} else {
		var recheckErr error
		account, recheckErr = s.recheckSelectedOpenAIAccountFromDBWithError(ctx, account, requestedModel, requireCompact)
		if recheckErr != nil {
			rememberOpenAISelectionFailure(ctx, recheckErr)
			return nil, fmt.Errorf("recheck OpenAI selection: %w", recheckErr)
		}
		if account == nil {
			_ = store.DeleteResponseAccount(ctx, derefGroupID(groupID), responseID)
			return nil, nil
		}
	}
	// 兜底：若上游 compact 能力刚被探测为不支持，但 sticky 还在，需要主动放弃。
	if requireCompact && openAICompactSupportTier(account) == 0 {
		_ = store.DeleteResponseAccount(ctx, derefGroupID(groupID), responseID)
		return nil, nil
	}

	result, acquireErr := s.tryAcquireAccountSlot(ctx, accountID, account.Concurrency)
	if acquireErr == nil && result.Acquired {
		logOpenAIWSBindResponseAccountWarn(
			derefGroupID(groupID),
			accountID,
			responseID,
			store.BindResponseAccount(ctx, derefGroupID(groupID), responseID, accountID, s.openAIWSResponseStickyTTL()),
		)
		return &AccountSelectionResult{
			Account:     account,
			Acquired:    true,
			ReleaseFunc: result.ReleaseFunc,
		}, nil
	}

	cfg := s.schedulingConfig()
	if s.concurrencyService != nil {
		return &AccountSelectionResult{
			Account: account,
			WaitPlan: &AccountWaitPlan{
				AccountID:      accountID,
				MaxConcurrency: account.Concurrency,
				Timeout:        cfg.StickySessionWaitTimeout,
				MaxWaiting:     cfg.StickySessionMaxWaiting,
			},
		}, nil
	}
	return nil, nil
}

func classifyOpenAIWSAcquireError(err error) string {
	if err == nil {
		return "acquire_conn"
	}
	var dialErr *openAIWSDialError
	if errors.As(err, &dialErr) {
		switch dialErr.StatusCode {
		case 426:
			return "upgrade_required"
		case 401, 403:
			return "auth_failed"
		case 429:
			return "upstream_rate_limited"
		}
		if dialErr.StatusCode >= 500 {
			return "upstream_5xx"
		}
		return "dial_failed"
	}
	if errors.Is(err, errOpenAIWSConnQueueFull) {
		return "conn_queue_full"
	}
	if errors.Is(err, errOpenAIWSPreferredConnUnavailable) {
		return "preferred_conn_unavailable"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "acquire_timeout"
	}
	return "acquire_conn"
}

func isOpenAIWSRateLimitError(codeRaw, errTypeRaw, msgRaw string) bool {
	code := strings.ToLower(strings.TrimSpace(codeRaw))
	errType := strings.ToLower(strings.TrimSpace(errTypeRaw))
	msg := strings.ToLower(strings.TrimSpace(msgRaw))

	if strings.Contains(errType, "rate_limit") || strings.Contains(errType, "usage_limit") {
		return true
	}
	if strings.Contains(code, "rate_limit") || strings.Contains(code, "usage_limit") || strings.Contains(code, "insufficient_quota") {
		return true
	}
	if strings.Contains(msg, "usage limit") && strings.Contains(msg, "reached") {
		return true
	}
	if strings.Contains(msg, "rate limit") && (strings.Contains(msg, "reached") || strings.Contains(msg, "exceeded")) {
		return true
	}
	return false
}

func (s *OpenAIGatewayService) persistOpenAIWSRateLimitSignal(ctx context.Context, account *Account, headers http.Header, responseBody []byte, codeRaw, errTypeRaw, msgRaw, model string) {
	if s == nil || s.rateLimitService == nil || account == nil || account.Platform != PlatformOpenAI {
		return
	}
	if !isOpenAIWSRateLimitError(codeRaw, errTypeRaw, msgRaw) {
		return
	}
	// 非空 responseBody 表示已建立连接后收到的语义错误事件；握手响应头可能只是
	// 连接成功时的全局快照，不能用于普通模型的 429 账号级限流。实际拨号 HTTP 429
	// 使用 nil responseBody，必须保留响应头。
	if len(responseBody) > 0 {
		headers = openAIWSSemantic429Headers(account, model, headers)
	}
	s.handleOpenAIAccountUpstreamError(ctx, account, http.StatusTooManyRequests, headers, responseBody, canonicalOpenAIAccountSchedulingModel(account, model))
}

// newOpenAIWSRateLimitFailoverError classifies a WS-side 429 so non-shadow
// OpenAI OAuth/SetupToken keeps the same-account retry window with its bounded
// deadline; API-key and shadow accounts do not get a deadline.
func (s *OpenAIGatewayService) newOpenAIWSRateLimitFailoverError(account *Account, headers http.Header, responseBody []byte, message string) *UpstreamFailoverError {
	return s.newOpenAIAccountFailoverError(
		account,
		http.StatusTooManyRequests,
		headers,
		responseBody,
		strings.TrimSpace(message),
		false,
		false,
	)
}

// openAIWSSemantic429Headers 只为 OAuth Spark 保留语义 429 的 quota 响应头；
// 其他模型丢弃握手快照，让 429 回到可配置的兜底冷却。
func openAIWSSemantic429Headers(account *Account, model string, headers http.Header) http.Header {
	if isCodexSparkModel(model) && isOpenAIOAuthAccount(account) {
		return headers
	}
	return nil
}

func classifyOpenAIWSErrorEventFromRaw(codeRaw, errTypeRaw, msgRaw string) (string, bool) {
	code := strings.ToLower(strings.TrimSpace(codeRaw))
	errType := strings.ToLower(strings.TrimSpace(errTypeRaw))
	msg := strings.ToLower(strings.TrimSpace(msgRaw))

	switch code {
	case "upgrade_required":
		return "upgrade_required", true
	case "websocket_not_supported", "websocket_unsupported":
		return "ws_unsupported", true
	case "websocket_connection_limit_reached":
		return "ws_connection_limit_reached", true
	case "invalid_encrypted_content":
		return "invalid_encrypted_content", true
	case "previous_response_not_found":
		return "previous_response_not_found", true
	}
	if isOpenAIWSRateLimitError(codeRaw, errTypeRaw, msgRaw) {
		return "upstream_rate_limited", false
	}
	if strings.Contains(msg, "upgrade required") || strings.Contains(msg, "status 426") {
		return "upgrade_required", true
	}
	if strings.Contains(errType, "upgrade") {
		return "upgrade_required", true
	}
	if strings.Contains(msg, "websocket") && strings.Contains(msg, "unsupported") {
		return "ws_unsupported", true
	}
	if strings.Contains(msg, "connection limit") && strings.Contains(msg, "websocket") {
		return "ws_connection_limit_reached", true
	}
	if strings.Contains(msg, "invalid_encrypted_content") ||
		(strings.Contains(msg, "encrypted content") && strings.Contains(msg, "could not be verified")) {
		return "invalid_encrypted_content", true
	}
	if strings.Contains(msg, "previous_response_not_found") ||
		(strings.Contains(msg, "previous response") && strings.Contains(msg, "not found")) {
		return "previous_response_not_found", true
	}
	if strings.Contains(errType, "server_error") || strings.Contains(code, "server_error") {
		return "upstream_error_event", true
	}
	return "event_error", false
}

func classifyOpenAIWSErrorEvent(message []byte) (string, bool) {
	if len(message) == 0 {
		return "event_error", false
	}
	return classifyOpenAIWSErrorEventFromRaw(parseOpenAIWSErrorEventFields(message))
}

func openAIWSErrorHTTPStatusFromRaw(codeRaw, errTypeRaw string) int {
	code := strings.ToLower(strings.TrimSpace(codeRaw))
	errType := strings.ToLower(strings.TrimSpace(errTypeRaw))
	switch {
	case strings.Contains(errType, "invalid_request"),
		strings.Contains(code, "invalid_request"),
		strings.Contains(code, "bad_request"),
		code == "invalid_encrypted_content",
		code == "previous_response_not_found":
		return http.StatusBadRequest
	case strings.Contains(errType, "authentication"),
		strings.Contains(code, "invalid_api_key"),
		strings.Contains(code, "unauthorized"):
		return http.StatusUnauthorized
	case strings.Contains(errType, "permission"),
		strings.Contains(code, "forbidden"):
		return http.StatusForbidden
	case isOpenAIWSRateLimitError(codeRaw, errTypeRaw, ""):
		return http.StatusTooManyRequests
	default:
		return http.StatusBadGateway
	}
}

func openAIWSErrorHTTPStatus(message []byte) int {
	if len(message) == 0 {
		return http.StatusBadGateway
	}
	codeRaw, errTypeRaw, _ := parseOpenAIWSErrorEventFields(message)
	return openAIWSErrorHTTPStatusFromRaw(codeRaw, errTypeRaw)
}

func (s *OpenAIGatewayService) openAIWSFallbackCooldown() time.Duration {
	if s == nil || s.cfg == nil {
		return 30 * time.Second
	}
	seconds := s.cfg.Gateway.OpenAIWS.FallbackCooldownSeconds
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func (s *OpenAIGatewayService) isOpenAIWSFallbackCooling(accountID int64) bool {
	if s == nil || accountID <= 0 {
		return false
	}
	cooldown := s.openAIWSFallbackCooldown()
	if cooldown <= 0 {
		return false
	}
	rawUntil, ok := s.openaiWSFallbackUntil.Load(accountID)
	if !ok || rawUntil == nil {
		return false
	}
	until, ok := rawUntil.(time.Time)
	if !ok || until.IsZero() {
		s.openaiWSFallbackUntil.Delete(accountID)
		return false
	}
	if time.Now().Before(until) {
		return true
	}
	s.openaiWSFallbackUntil.Delete(accountID)
	return false
}

func (s *OpenAIGatewayService) markOpenAIWSFallbackCooling(accountID int64, _ string) {
	if s == nil || accountID <= 0 {
		return
	}
	cooldown := s.openAIWSFallbackCooldown()
	if cooldown <= 0 {
		return
	}
	s.openaiWSFallbackUntil.Store(accountID, time.Now().Add(cooldown))
}

func (s *OpenAIGatewayService) clearOpenAIWSFallbackCooling(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	s.openaiWSFallbackUntil.Delete(accountID)
}
