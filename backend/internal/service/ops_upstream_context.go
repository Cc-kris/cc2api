package service

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
)

// Gin context keys used by Ops error logger for capturing upstream error details.
// These keys are set by gateway services and consumed by handler/ops_error_logger.go.
const (
	OpsUpstreamStatusCodeKey   = "ops_upstream_status_code"
	OpsUpstreamErrorMessageKey = "ops_upstream_error_message"
	OpsUpstreamErrorDetailKey  = "ops_upstream_error_detail"
	OpsUpstreamErrorsKey       = "ops_upstream_errors"
	OpsUpstreamModelKey        = "ops_upstream_model"
	// OpsAccountIDKey mirrors handler/ops_error_logger.go's account attribution
	// key. Per-turn snapshots prefer it over live request context values.
	OpsAccountIDKey = "ops_account_id"

	// Optional stage latencies (milliseconds) for troubleshooting and alerting.
	OpsAuthLatencyMsKey      = "ops_auth_latency_ms"
	OpsRoutingLatencyMsKey   = "ops_routing_latency_ms"
	OpsUpstreamLatencyMsKey  = "ops_upstream_latency_ms"
	OpsResponseLatencyMsKey  = "ops_response_latency_ms"
	OpsTimeToFirstTokenMsKey = "ops_time_to_first_token_ms"
	// OpenAI WS 关键观测字段
	OpsOpenAIWSQueueWaitMsKey = "ops_openai_ws_queue_wait_ms"
	OpsOpenAIWSConnPickMsKey  = "ops_openai_ws_conn_pick_ms"
	OpsOpenAIWSConnReusedKey  = "ops_openai_ws_conn_reused"
	OpsOpenAIWSConnIDKey      = "ops_openai_ws_conn_id"

	// OpsSkipPassthroughKey 由 applyErrorPassthroughRule 在命中 skip_monitoring=true 的规则时设置。
	// ops_error_logger 中间件检查此 key，为 true 时跳过错误记录。
	OpsSkipPassthroughKey = "ops_skip_passthrough"
	OpsStreamErrorKey     = "ops_stream_error"
	OpsStreamErrorsKey    = "ops_stream_errors"
	OpsStreamTurnKey      = "ops_stream_turn"

	// Client-side configuration denials should remain visible in ops_error_logs,
	// but should be excluded from SLA/error-rate calculations.
	OpsClientBusinessLimitedKey                     = "ops_client_business_limited"
	OpsClientBusinessLimitedReasonKey               = "ops_client_business_limited_reason"
	OpsClientBusinessLimitedReasonIPRestriction     = "api_key_ip_restriction"
	OpsClientBusinessLimitedReasonLocalPolicyDenied = "local_policy_denied"
	// OpsClientBusinessLimitedReasonLocalModelConfiguration 表示分组内没有配置可承接
	// 该生图尺寸档位/能力的账号，属于本地账号配置问题而非上游容量问题。
	OpsClientBusinessLimitedReasonLocalModelConfiguration = "local_model_configuration"
	ResponseCommittedKey                                  = "response_committed"
)

func MarkResponseCommitted(c *gin.Context) {
	if c != nil {
		c.Set(ResponseCommittedKey, true)
	}
}

func IsResponseCommitted(c *gin.Context) bool {
	if c == nil {
		return false
	}
	v, ok := c.Get(ResponseCommittedKey)
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}

func SetOpsLatencyMs(c *gin.Context, key string, value int64) {
	if c == nil || strings.TrimSpace(key) == "" || value < 0 {
		return
	}
	c.Set(key, value)
}

// SetOpsUpstreamModel stores only the effective model slug for final Ops
// attribution. Call it immediately before an upstream attempt is dispatched.
func SetOpsUpstreamModel(c *gin.Context, model string) {
	if c == nil {
		return
	}
	if model = strings.TrimSpace(model); model != "" {
		c.Set(OpsUpstreamModelKey, model)
	}
}

// ClearOpsUpstreamModel invalidates attempt-scoped model attribution before a
// newly selected account starts credential resolution or upstream dispatch.
func ClearOpsUpstreamModel(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(OpsUpstreamModelKey, "")
}

// SetOpsAccountID records the account selected for the current attempt. A
// long-lived WS connection switches accounts between turns, so the value is
// snapshotted per failure instead of read from the live request context.
func SetOpsAccountID(c *gin.Context, accountID int64) {
	if c == nil || accountID <= 0 {
		return
	}
	c.Set(OpsAccountIDKey, accountID)
}

func MarkOpsClientBusinessLimited(c *gin.Context, reason string) {
	if c == nil {
		return
	}
	c.Set(OpsClientBusinessLimitedKey, true)
	if reason = strings.TrimSpace(reason); reason != "" {
		c.Set(OpsClientBusinessLimitedReasonKey, reason)
	}
}

func HasOpsClientBusinessLimited(c *gin.Context) bool {
	if c == nil {
		return false
	}
	v, ok := c.Get(OpsClientBusinessLimitedKey)
	if !ok {
		return false
	}
	marked, _ := v.(bool)
	return marked
}

// maxOpsStreamErrorsPerRequest bounds the per-request Ops stream error list.
// Older turns are dropped first so the latest failures stay visible.
const maxOpsStreamErrorsPerRequest = 64

// OpsStreamError describes an error carried inside an otherwise successful response.
// RequestScoped results are client policy outcomes and must not inherit stale upstream attribution.
type OpsStreamError struct {
	Turn            int
	ErrType         string
	Code            string
	Message         string
	IntendedStatus  int
	CountTowardsSLA bool
	SkipMonitoring  bool
	RequestScoped   bool
	NonStream       bool
	// AccountID and UpstreamModel snapshot the attempt that produced this
	// failure. A WS connection may use a different account/model on the next
	// turn, so the logger must not read them from live context afterwards.
	AccountID       int64
	UpstreamModel   string
	UpstreamStatus  int
	UpstreamMessage string
	UpstreamDetail  string
	UpstreamErrors  []*OpsUpstreamErrorEvent
}

// MarkOpsStreamFailure records an in-band upstream failure that counts toward SLA.
func MarkOpsStreamFailure(c *gin.Context, errType, code, message string, intendedStatus int) {
	MarkOpsStreamErrorValue(c, OpsStreamError{ErrType: errType, Code: code, Message: message, IntendedStatus: intendedStatus, CountTowardsSLA: true})
}

// BeginOpsStreamTurn starts a new WebSocket response turn and clears only the
// turn-scoped upstream attribution. Earlier stream errors keep their snapshots.
func BeginOpsStreamTurn(c *gin.Context, turn int) {
	if c == nil || turn <= 0 {
		return
	}
	c.Set(OpsStreamTurnKey, turn)
	c.Set(OpsSkipPassthroughKey, false)
	c.Set(OpsUpstreamErrorsKey, []*OpsUpstreamErrorEvent{})
	c.Set(OpsUpstreamStatusCodeKey, 0)
	c.Set(OpsUpstreamErrorMessageKey, "")
	c.Set(OpsUpstreamErrorDetailKey, "")
	c.Set(OpsUpstreamModelKey, "")
	c.Set(OpsAccountIDKey, int64(0))
	c.Set(OpsStreamErrorKey, nil)
}

// MarkOpsStreamErrorValue records an in-band failure without changing client bytes.
// HTTP keeps its historical first-error behavior; WebSocket requests retain one
// sanitized snapshot for each turn, de-duplicating repeated failures in a turn.
func MarkOpsStreamErrorValue(c *gin.Context, streamErr OpsStreamError) {
	if c == nil {
		return
	}
	_, isWebSocketTurn := c.Get(OpsStreamTurnKey)
	if !isWebSocketTurn {
		if _, exists := c.Get(OpsStreamErrorKey); exists {
			return
		}
	}
	streamErr.ErrType = strings.TrimSpace(streamErr.ErrType)
	streamErr.Code = strings.TrimSpace(streamErr.Code)
	streamErr.Message = strings.TrimSpace(streamErr.Message)
	if isWebSocketTurn {
		if value, ok := c.Get(OpsStreamTurnKey); ok {
			streamErr.Turn, _ = value.(int)
		}
	}
	if !streamErr.RequestScoped {
		streamErr.SkipMonitoring = currentOpsFailureSkipMonitoring(c)
		snapshotOpsStreamErrorContext(c, &streamErr)
		if status, ok := c.Get(OpsUpstreamStatusCodeKey); ok {
			switch value := status.(type) {
			case int:
				streamErr.UpstreamStatus = value
			case int64:
				streamErr.UpstreamStatus = int(value)
			}
		}
		if value, ok := c.Get(OpsUpstreamErrorMessageKey); ok {
			streamErr.UpstreamMessage, _ = value.(string)
		}
		if value, ok := c.Get(OpsUpstreamErrorDetailKey); ok {
			streamErr.UpstreamDetail, _ = value.(string)
		}
		if events, ok := c.Get(OpsUpstreamErrorsKey); ok {
			if values, ok := events.([]*OpsUpstreamErrorEvent); ok {
				streamErr.UpstreamErrors = make([]*OpsUpstreamErrorEvent, 0, len(values))
				for _, event := range values {
					if event == nil {
						streamErr.UpstreamErrors = append(streamErr.UpstreamErrors, nil)
						continue
					}
					copyOfEvent := *event
					streamErr.UpstreamErrors = append(streamErr.UpstreamErrors, &copyOfEvent)
				}
			}
		}
	}
	if isWebSocketTurn {
		var errorsForRequest []OpsStreamError
		if value, ok := c.Get(OpsStreamErrorsKey); ok {
			errorsForRequest, _ = value.([]OpsStreamError)
		}
		if len(errorsForRequest) > 0 && errorsForRequest[len(errorsForRequest)-1].Turn == streamErr.Turn {
			return
		}
		errorsForRequest = append(errorsForRequest, streamErr)
		if len(errorsForRequest) > maxOpsStreamErrorsPerRequest {
			errorsForRequest = append([]OpsStreamError(nil), errorsForRequest[len(errorsForRequest)-maxOpsStreamErrorsPerRequest:]...)
		}
		c.Set(OpsStreamErrorsKey, errorsForRequest)
	}
	c.Set(OpsStreamErrorKey, streamErr)
}

// snapshotOpsStreamErrorContext freezes the attempt identity and upstream
// attribution that belong to this failure. Later turns on the same WS
// connection may switch accounts or models without rewriting earlier entries.
func snapshotOpsStreamErrorContext(c *gin.Context, streamErr *OpsStreamError) {
	if c == nil || streamErr == nil {
		return
	}
	if value, ok := c.Get(OpsAccountIDKey); ok {
		if id, ok := value.(int64); ok && id > 0 {
			streamErr.AccountID = id
		}
	}
	if streamErr.AccountID <= 0 && c.Request != nil {
		if accountID, ok := c.Request.Context().Value(ctxkey.AccountID).(int64); ok && accountID > 0 {
			streamErr.AccountID = accountID
		}
	}
	if value, ok := c.Get(OpsUpstreamModelKey); ok {
		model, _ := value.(string)
		streamErr.UpstreamModel = strings.TrimSpace(model)
	}
	if streamErr.AccountID <= 0 {
		if events, ok := c.Get(OpsUpstreamErrorsKey); ok {
			if values, ok := events.([]*OpsUpstreamErrorEvent); ok {
				for i := len(values) - 1; i >= 0; i-- {
					if values[i] != nil && values[i].AccountID > 0 {
						streamErr.AccountID = values[i].AccountID
						break
					}
				}
			}
		}
	}
}

func currentOpsFailureSkipMonitoring(c *gin.Context) bool {
	if c == nil {
		return false
	}
	if skip, _ := c.Get(OpsSkipPassthroughKey); skip == true {
		return true
	}
	if events, ok := c.Get(OpsUpstreamErrorsKey); ok {
		if values, ok := events.([]*OpsUpstreamErrorEvent); ok {
			for i := len(values) - 1; i >= 0; i-- {
				if values[i] != nil {
					return values[i].SkipMonitoring
				}
			}
		}
	}
	return false
}

func GetOpsStreamError(c *gin.Context) (OpsStreamError, bool) {
	if c == nil {
		return OpsStreamError{}, false
	}
	value, ok := c.Get(OpsStreamErrorKey)
	streamErr, valid := value.(OpsStreamError)
	return streamErr, ok && valid
}

func GetOpsStreamErrors(c *gin.Context) []OpsStreamError {
	if c == nil {
		return nil
	}
	if value, ok := c.Get(OpsStreamErrorsKey); ok {
		if errorsForRequest, valid := value.([]OpsStreamError); valid && len(errorsForRequest) > 0 {
			return append([]OpsStreamError(nil), errorsForRequest...)
		}
	}
	if streamErr, ok := GetOpsStreamError(c); ok {
		return []OpsStreamError{streamErr}
	}
	return nil
}

// SetOpsUpstreamError is the exported wrapper for setOpsUpstreamError, used by
// handler-layer code (e.g. failover-exhausted paths) that needs to record the
// original upstream status code before mapping it to a client-facing code.
func SetOpsUpstreamError(c *gin.Context, upstreamStatusCode int, upstreamMessage, upstreamDetail string) {
	setOpsUpstreamError(c, upstreamStatusCode, upstreamMessage, upstreamDetail)
}

func setOpsUpstreamError(c *gin.Context, upstreamStatusCode int, upstreamMessage, upstreamDetail string) {
	if c == nil {
		return
	}
	if upstreamStatusCode > 0 {
		c.Set(OpsUpstreamStatusCodeKey, upstreamStatusCode)
	}
	if msg := strings.TrimSpace(upstreamMessage); msg != "" {
		c.Set(OpsUpstreamErrorMessageKey, msg)
	}
	if detail := strings.TrimSpace(upstreamDetail); detail != "" {
		c.Set(OpsUpstreamErrorDetailKey, detail)
	}
}

// OpsUpstreamErrorEvent describes one upstream error attempt during a single gateway request.
// It is stored in ops_error_logs.upstream_errors as a JSON array.
type OpsUpstreamErrorEvent struct {
	AtUnixMs int64 `json:"at_unix_ms,omitempty"`

	// Passthrough 表示本次请求是否命中“原样透传（仅替换认证）”分支。
	// 该字段用于排障与灰度评估；存入 JSON，不涉及 DB schema 变更。
	Passthrough bool `json:"passthrough,omitempty"`

	// Context
	Platform       string `json:"platform,omitempty"`
	AccountID      int64  `json:"account_id,omitempty"`
	AccountName    string `json:"account_name,omitempty"`
	SkipMonitoring bool   `json:"-"`

	// Outcome
	UpstreamStatusCode int    `json:"upstream_status_code,omitempty"`
	UpstreamRequestID  string `json:"upstream_request_id,omitempty"`

	// UpstreamURL is the actual upstream URL that was called (host + path, query/fragment stripped).
	// Helps debug 404/routing errors by showing which endpoint was targeted.
	UpstreamURL string `json:"upstream_url,omitempty"`

	// Best-effort upstream response capture (sanitized+trimmed).
	UpstreamResponseBody string `json:"upstream_response_body,omitempty"`

	// Kind: http_error | request_error | retry_exhausted | failover
	Kind string `json:"kind,omitempty"`
	// Stage/Scope/Reason distinguish credential acquisition from inference.
	Stage  string `json:"stage,omitempty"`
	Scope  string `json:"scope,omitempty"`
	Reason string `json:"reason,omitempty"`

	Message string `json:"message,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// AppendOpsUpstreamError appends an upstream error event to the gin context for
// later consumption by OpsErrorLoggerMiddleware. Used by WS handlers that bypass
// the normal HTTP response flow.
func AppendOpsUpstreamError(c *gin.Context, ev OpsUpstreamErrorEvent) {
	appendOpsUpstreamError(c, ev)
}

func appendOpsUpstreamError(c *gin.Context, ev OpsUpstreamErrorEvent) {
	if c == nil {
		return
	}
	if ev.AtUnixMs <= 0 {
		ev.AtUnixMs = time.Now().UnixMilli()
	}
	ev.Platform = strings.TrimSpace(ev.Platform)
	ev.UpstreamRequestID = strings.TrimSpace(ev.UpstreamRequestID)
	ev.UpstreamResponseBody = strings.TrimSpace(ev.UpstreamResponseBody)
	ev.Kind = strings.TrimSpace(ev.Kind)
	ev.UpstreamURL = strings.TrimSpace(ev.UpstreamURL)
	ev.Message = strings.TrimSpace(ev.Message)
	ev.Detail = strings.TrimSpace(ev.Detail)
	if ev.Message != "" {
		ev.Message = sanitizeUpstreamErrorMessage(ev.Message)
	}

	var existing []*OpsUpstreamErrorEvent
	if v, ok := c.Get(OpsUpstreamErrorsKey); ok {
		if arr, ok := v.([]*OpsUpstreamErrorEvent); ok {
			existing = arr
		}
	}

	evCopy := ev
	existing = append(existing, &evCopy)
	c.Set(OpsUpstreamErrorsKey, existing)

	checkSkipMonitoringForUpstreamEvent(c, &evCopy)
}

// checkSkipMonitoringForUpstreamEvent checks whether the upstream error event
// matches a passthrough rule with skip_monitoring=true and, if so, sets the
// OpsSkipPassthroughKey on the context.  This ensures intermediate retry /
// failover errors (which never go through the final applyErrorPassthroughRule
// path) can still suppress ops_error_logs recording.
func checkSkipMonitoringForUpstreamEvent(c *gin.Context, ev *OpsUpstreamErrorEvent) {
	if ev.UpstreamStatusCode == 0 {
		return
	}

	svc := getBoundErrorPassthroughService(c)
	if svc == nil {
		return
	}

	// Use the best available body representation for keyword matching.
	// Even when body is empty, MatchRule can still match rules that only
	// specify ErrorCodes (no Keywords), so we always call it.
	body := ev.Detail
	if body == "" {
		body = ev.Message
	}

	rule := svc.MatchRule(ev.Platform, ev.UpstreamStatusCode, []byte(body))
	if rule != nil && rule.SkipMonitoring {
		ev.SkipMonitoring = true
	}
}

func marshalOpsUpstreamErrors(events []*OpsUpstreamErrorEvent) *string {
	if len(events) == 0 {
		return nil
	}
	// Ensure we always store a valid JSON value.
	raw, err := json.Marshal(events)
	if err != nil || len(raw) == 0 {
		return nil
	}
	s := string(raw)
	return &s
}

func ParseOpsUpstreamErrors(raw string) ([]*OpsUpstreamErrorEvent, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []*OpsUpstreamErrorEvent{}, nil
	}
	var out []*OpsUpstreamErrorEvent
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// safeUpstreamURL returns scheme + host + path from a URL, stripping query/fragment
// to avoid leaking sensitive query parameters (e.g. OAuth tokens).
func safeUpstreamURL(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	if idx := strings.IndexByte(rawURL, '?'); idx >= 0 {
		rawURL = rawURL[:idx]
	}
	if idx := strings.IndexByte(rawURL, '#'); idx >= 0 {
		rawURL = rawURL[:idx]
	}
	return rawURL
}
