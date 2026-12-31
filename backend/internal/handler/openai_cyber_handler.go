package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

// advanceOpenAIWSCyberBlockState decides whether the current WebSocket
// connection should reject further turns after a cyber hit. A failover error
// keeps the block pending so the replacement account still receives the
// current logical turn, while the next completed turn is blocked.
func advanceOpenAIWSCyberBlockState(blocked, pending, marked bool, turnErr error) (bool, bool) {
	var failoverErr *service.UpstreamFailoverError
	isFailover := errors.As(turnErr, &failoverErr)
	if marked {
		if isFailover {
			return false, true
		}
		return true, false
	}
	if pending && !isFailover {
		return true, false
	}
	return blocked, pending
}

// cyberPolicyOpsErrorMeta carries request-scoped fields captured before the
// async audit/usage goroutine starts.
type cyberPolicyOpsErrorMeta struct {
	RequestID       string
	ClientRequestID string
	Platform        string
	Model           string
	RequestPath     string
	Stream          bool
	InboundEndpoint string
	UserAgent       string
	UserID          int64
	APIKeyID        int64
	AccountID       int64
	GroupID         *int64
	ClientIP        string
	CreatedAt       time.Time
	SessionBlockKey string
}

// buildCyberPolicyOpsErrorEntry builds the ops_error_logs entry for an upstream
// cyber_policy hit. StatusCode mirrors what the client actually received
// (400 non-stream / 200 stream).
func buildCyberPolicyOpsErrorEntry(meta cyberPolicyOpsErrorMeta, mark *service.CyberPolicyMark) *service.OpsInsertErrorLogInput {
	if mark == nil {
		mark = &service.CyberPolicyMark{}
	}
	rt := int16(service.RequestTypeCyberBlocked)
	entry := &service.OpsInsertErrorLogInput{
		RequestID:         meta.RequestID,
		ClientRequestID:   meta.ClientRequestID,
		Platform:          meta.Platform,
		Model:             meta.Model,
		RequestPath:       meta.RequestPath,
		Stream:            meta.Stream,
		InboundEndpoint:   meta.InboundEndpoint,
		RequestType:       &rt,
		UserAgent:         meta.UserAgent,
		ErrorPhase:        "request",
		ErrorType:         "cyber_policy",
		Severity:          "P3",
		IsBusinessLimited: true,
		ErrorMessage:      "cyber_policy: " + mark.Message,
		ErrorBody:         mark.Body,
		ErrorSource:       "upstream_http",
		ErrorOwner:        "provider",
		CreatedAt:         meta.CreatedAt,
	}
	entry.StatusCode = mark.UpstreamStatus
	if meta.UserID > 0 {
		entry.UserID = &meta.UserID
	}
	if meta.APIKeyID > 0 {
		entry.APIKeyID = &meta.APIKeyID
	}
	if meta.AccountID > 0 {
		entry.AccountID = &meta.AccountID
	}
	entry.GroupID = meta.GroupID
	if meta.ClientIP != "" {
		entry.ClientIP = &meta.ClientIP
	}
	return entry
}

// 双语单串：网关客户端面向中英用户，且本错误无 i18n 协商通道。
const cyberSessionBlockedClientMsg = "该会话已被网络安全策略屏蔽，请开启新会话 / This session is blocked by cyber-security policy, please start a new session"

// buildCyberSessionBlockedOpsEntry builds the ops_error_logs entry for a
// request rejected locally by the cyber session block. It is distinct from an
// upstream cyber_policy hit and never feeds moderation/violation counting.
func buildCyberSessionBlockedOpsEntry(meta cyberPolicyOpsErrorMeta) *service.OpsInsertErrorLogInput {
	rt := int16(service.RequestTypeCyberBlocked)
	entry := &service.OpsInsertErrorLogInput{
		RequestID:         meta.RequestID,
		ClientRequestID:   meta.ClientRequestID,
		Platform:          meta.Platform,
		Model:             meta.Model,
		RequestPath:       meta.RequestPath,
		Stream:            meta.Stream,
		InboundEndpoint:   meta.InboundEndpoint,
		RequestType:       &rt,
		UserAgent:         meta.UserAgent,
		ErrorPhase:        "request",
		ErrorType:         "cyber_policy_session_blocked",
		Severity:          "P3",
		StatusCode:        http.StatusForbidden,
		IsBusinessLimited: true,
		ErrorMessage:      "cyber_policy_session_blocked: request rejected locally by session block",
		ErrorSource:       "gateway_local",
		ErrorOwner:        "platform",
		CreatedAt:         meta.CreatedAt,
		// AccountID 有意不设：请求在账号选择前即被拒绝。
	}
	if meta.SessionBlockKey != "" {
		entry.ErrorBody = "session_block_key=" + meta.SessionBlockKey
	}
	if meta.UserID > 0 {
		entry.UserID = &meta.UserID
	}
	if meta.APIKeyID > 0 {
		entry.APIKeyID = &meta.APIKeyID
	}
	entry.GroupID = meta.GroupID
	if meta.ClientIP != "" {
		entry.ClientIP = &meta.ClientIP
	}
	return entry
}

// cyberSessionBlockFormat selects the per-endpoint error envelope for a locally
// blocked session.
type cyberSessionBlockFormat int

const (
	cyberBlockFormatResponses cyberSessionBlockFormat = iota
	cyberBlockFormatChat
	cyberBlockFormatAnthropic
)

// rejectIfCyberSessionBlocked checks the session-block table BEFORE account
// selection. Returns true when the request was rejected (response already
// written + ops entry queued). Fail-open on disabled switch/store error.
func (h *OpenAIGatewayHandler) rejectIfCyberSessionBlocked(c *gin.Context, apiKey *service.APIKey, body []byte, model string, format cyberSessionBlockFormat) bool {
	if h == nil || h.gatewayService == nil || apiKey == nil || c == nil || c.Request == nil {
		return false
	}
	if enabled, _ := h.gatewayService.CyberSessionBlockRuntime(c.Request.Context()); !enabled {
		return false
	}
	key := h.findBlockedCyberSessionForAPIKey(c, apiKey, body)
	if key == "" {
		return false
	}
	// 长等待后 compact 心跳可能已提交 200 响应头：以 response.failed 终止事件回传。
	if service.StopOpenAICompactSSEKeepaliveCommitted(c) {
		service.MarkOpsStreamFailure(c, "permission_error", "", cyberSessionBlockedClientMsg, http.StatusForbidden)
		if writeResponsesFailedSSE(c, "permission_error", "", cyberSessionBlockedClientMsg) {
			h.enqueueCyberSessionBlockedOpsEntry(c, apiKey, model, key)
			return true
		}
	}
	switch format {
	case cyberBlockFormatAnthropic:
		c.JSON(http.StatusForbidden, gin.H{"type": "error", "error": gin.H{
			"type":    "permission_error",
			"message": cyberSessionBlockedClientMsg,
		}})
	default: // responses 与 chat：同构的 OpenAI error envelope
		c.JSON(http.StatusForbidden, gin.H{"error": gin.H{
			"type":    "permission_error",
			"code":    "session_blocked_by_cyber_policy",
			"message": cyberSessionBlockedClientMsg,
		}})
	}
	h.enqueueCyberSessionBlockedOpsEntry(c, apiKey, model, key)
	return true
}

// buildCyberSessionBlock derives the exact explicit and transcript keys to
// persist for one cyber hit. Transcript keys carry their history length so
// future lookups can recompute precisely that prefix.
func buildCyberSessionBlock(apiKeyID int64, c *gin.Context, body []byte) service.CyberSessionBlock {
	block := service.CyberSessionBlock{APIKeyID: apiKeyID}
	if key := service.CyberSessionExplicitBlockKey(apiKeyID, c, body); key != "" {
		block.Keys = append(block.Keys, key)
	}
	transcriptBlocks := service.CyberSessionTranscriptBlocks(apiKeyID, body)
	for _, transcript := range transcriptBlocks {
		block.Keys = append(block.Keys, transcript.Key)
		block.TranscriptLengths = append(block.TranscriptLengths, transcript.Length)
	}
	if len(transcriptBlocks) > 0 {
		block.ScopeKey = cyberSessionScopeKey(apiKeyID, c)
	}
	return block
}

func findBlockedCyberSessionKey(ctx context.Context, gatewayService *service.OpenAIGatewayService, apiKeyID int64, c *gin.Context, body []byte) string {
	if gatewayService == nil {
		return ""
	}
	clientIP, userAgent := "", ""
	if c != nil {
		clientIP = strings.TrimSpace(middleware.SecurityClientIP(c))
		userAgent = c.GetHeader("User-Agent")
	}
	return gatewayService.FindCyberSessionBlockedForRequest(ctx, apiKeyID, c, body, clientIP, userAgent)
}

func cyberSessionScopeKey(apiKeyID int64, c *gin.Context) string {
	if c == nil {
		return ""
	}
	return service.CyberSessionScopeKey(apiKeyID, strings.TrimSpace(middleware.SecurityClientIP(c)), c.GetHeader("User-Agent"))
}

// enqueueCyberSessionBlockedOpsEntry captures request meta and queues the
// dedicated ops_error_logs entry. The middleware flushes it because this
// handler has no OpsService dependency.
func (h *OpenAIGatewayHandler) enqueueCyberSessionBlockedOpsEntry(c *gin.Context, apiKey *service.APIKey, model string, sessionBlockKey string) {
	meta := cyberPolicyOpsErrorMeta{
		Model:           model,
		InboundEndpoint: GetInboundEndpoint(c),
		CreatedAt:       time.Now(),
		SessionBlockKey: sessionBlockKey,
	}
	if c != nil {
		meta.RequestID = c.Writer.Header().Get("X-Request-Id")
		if c.Request != nil && c.Request.URL != nil {
			meta.RequestPath = c.Request.URL.Path
		}
		if v, ok := c.Get(opsStreamKey); ok {
			if b, ok := v.(bool); ok {
				meta.Stream = b
			}
		}
		if c.Request != nil {
			meta.ClientRequestID, _ = c.Request.Context().Value(ctxkey.ClientRequestID).(string)
			meta.UserAgent = c.GetHeader("User-Agent")
			meta.ClientIP = strings.TrimSpace(middleware.SecurityClientIP(c))
		}
	}
	if apiKey != nil {
		meta.Platform = resolveOpsPlatform(apiKey, guessPlatformFromPath(meta.RequestPath))
		meta.APIKeyID = apiKey.ID
		meta.GroupID = apiKey.GroupID
		if apiKey.User != nil {
			meta.UserID = apiKey.User.ID
		}
	} else {
		meta.Platform = guessPlatformFromPath(meta.RequestPath)
	}
	appendOpsDedicatedErrorEntry(c, buildCyberSessionBlockedOpsEntry(meta))
}

// (h *OpenAIGatewayHandler) cyberPolicyLogOnly reports whether the API key's
// user is on the trusted allowlist. Such users keep evidence but are never
// locally blocked.
func (h *OpenAIGatewayHandler) cyberPolicyLogOnly(c *gin.Context, apiKey *service.APIKey) bool {
	return h != nil && c != nil && c.Request != nil && h.gatewayService != nil &&
		h.gatewayService.CyberPolicyLogOnly(c.Request.Context(), apiKey)
}

// findBlockedCyberSessionForAPIKey skips existing blocks for trusted users.
func (h *OpenAIGatewayHandler) findBlockedCyberSessionForAPIKey(c *gin.Context, apiKey *service.APIKey, body []byte) string {
	if h == nil || apiKey == nil || h.cyberPolicyLogOnly(c, apiKey) {
		return ""
	}
	if c == nil || c.Request == nil {
		return ""
	}
	return findBlockedCyberSessionKey(c.Request.Context(), h.gatewayService, apiKey.ID, c, body)
}

// recordCyberPolicyIfMarked checks the cyber mark after a forward attempt,
// persists the audit row, writes the cyber usage row when forward errored, and
// blocks the session. Each logical request/turn records at most once.
func (h *OpenAIGatewayHandler) recordCyberPolicyIfMarked(c *gin.Context, apiKey *service.APIKey, account *service.Account, subscription *service.UserSubscription, model string, forwardErrored bool, cyberBlockBody []byte, channelFields service.ChannelUsageFields, requestPayloadHash string) {
	mark := service.GetOpsCyberPolicy(c)
	if mark == nil {
		return
	}
	if IsCyberPolicyRecorded(c) {
		return
	}
	MarkCyberPolicyRecorded(c)
	model = strings.TrimSpace(model)

	var (
		requestID       string
		requestPath     string
		clientRequestID string
		userAgent       string
		clientIPStr     string
		stream          bool
		inboundEndpoint = GetInboundEndpoint(c)
	)
	if c != nil {
		requestID = c.Writer.Header().Get("X-Request-Id")
		if c.Request != nil && c.Request.URL != nil {
			requestPath = c.Request.URL.Path
		}
		if v, ok := c.Get(opsStreamKey); ok {
			if b, ok := v.(bool); ok {
				stream = b
			}
		}
		if c.Request != nil {
			clientRequestID, _ = c.Request.Context().Value(ctxkey.ClientRequestID).(string)
			userAgent = c.GetHeader("User-Agent")
			clientIPStr = strings.TrimSpace(middleware.SecurityClientIP(c))
		}
	}

	var (
		userID, apiKeyID, accountID int64
		userEmail, apiKeyName       string
		groupName                   string
		groupID                     *int64
		upstreamEndpoint            string
	)
	if apiKey != nil {
		apiKeyID = apiKey.ID
		apiKeyName = apiKey.Name
		groupID = apiKey.GroupID
		if apiKey.User != nil {
			userID = apiKey.User.ID
			userEmail = apiKey.User.Email
		}
		if apiKey.Group != nil {
			groupName = apiKey.Group.Name
		}
	}
	if account != nil {
		accountID = account.ID
		upstreamEndpoint = GetUpstreamEndpoint(c, account.Platform)
	}
	platform := resolveOpsPlatform(apiKey, guessPlatformFromPath(requestPath))

	opsMeta := cyberPolicyOpsErrorMeta{
		RequestID:       requestID,
		ClientRequestID: clientRequestID,
		Platform:        platform,
		Model:           model,
		RequestPath:     requestPath,
		Stream:          stream,
		InboundEndpoint: inboundEndpoint,
		UserAgent:       userAgent,
		UserID:          userID,
		APIKeyID:        apiKeyID,
		AccountID:       accountID,
		GroupID:         groupID,
		ClientIP:        clientIPStr,
		CreatedAt:       time.Now(),
	}

	cyberLogOnly := h.cyberPolicyLogOnly(c, apiKey)
	if h.gatewayService != nil && apiKey != nil && !cyberLogOnly {
		block := buildCyberSessionBlock(apiKey.ID, c, cyberBlockBody)
		if len(block.Keys) > 0 {
			blockCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			h.gatewayService.MarkCyberSessionBlocked(blockCtx, block)
			cancel()
		}
	}
	// Queue the dedicated Ops row synchronously: the gin context is only valid
	// until the handler returns.
	appendOpsDedicatedErrorEntry(c, buildCyberPolicyOpsErrorEntry(opsMeta, mark))

	cmSvc := h.contentModerationService
	gwSvc := h.gatewayService
	apiKeySvc := h.apiKeyService
	sessionID := service.ExtractClientSessionID(c)
	nativeCompactionV2 := service.IsOpenAINativeCompactionV2(c)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if cmSvc != nil {
			cmSvc.RecordCyberPolicyEvent(ctx, service.CyberPolicyRecordInput{
				LogOnly:         cyberLogOnly,
				RequestID:       requestID,
				UserID:          userID,
				UserEmail:       userEmail,
				APIKeyID:        apiKeyID,
				APIKeyName:      apiKeyName,
				GroupID:         groupID,
				GroupName:       groupName,
				Endpoint:        inboundEndpoint,
				Model:           model,
				UpstreamMessage: mark.Message,
				UpstreamBody:    mark.Body,
				UpstreamStatus:  mark.UpstreamStatus,
				UpstreamInTok:   mark.UpstreamInTok,
				UpstreamOutTok:  mark.UpstreamOutTok,
			})
		}
		if forwardErrored && gwSvc != nil {
			gwSvc.RecordCyberPolicyUsageLog(ctx, service.CyberPolicyUsageInput{
				APIKey:             apiKey,
				Account:            account,
				Subscription:       subscription,
				RequestID:          requestID,
				Model:              model,
				Stream:             stream,
				InputTokens:        mark.UpstreamInTok,
				OutputTokens:       mark.UpstreamOutTok,
				InboundEndpoint:    inboundEndpoint,
				UpstreamEndpoint:   upstreamEndpoint,
				UserAgent:          userAgent,
				IPAddress:          clientIPStr,
				SessionID:          sessionID,
				RequestPayloadHash: requestPayloadHash,
				APIKeyService:      apiKeySvc,
				NativeCompactionV2: nativeCompactionV2,
				ChannelUsageFields: channelFields,
			})
		}
	}()
}

// clearCyberPolicyTurnState resets the mark and recorded guard after one
// logical WS turn finishes.
func clearCyberPolicyTurnState(c *gin.Context) {
	clearCyberPolicyAttemptState(c, true)
}

// clearCyberPolicyAttemptState always clears the mark; the recorded guard is
// preserved across failover attempts so one logical turn never records twice.
func clearCyberPolicyAttemptState(c *gin.Context, resetRecorded bool) {
	if c == nil {
		return
	}
	service.ClearOpsCyberPolicy(c)
	if resetRecorded {
		c.Set(cyberPolicyRecordedKey, false)
	}
}

// writeCyberSessionBlockedWSError sends an error frame telling the client this
// session is blocked before closing.
func writeCyberSessionBlockedWSError(ctx context.Context, conn *coderws.Conn) {
	if conn == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	payload, err := jsonMarshalCyberBlockedWSError()
	if err != nil {
		payload = []byte(`{"event_id":"evt_cyber_session_blocked","type":"error","error":{"type":"permission_error","code":"session_blocked_by_cyber_policy","message":"This session is blocked by cyber-security policy, please start a new session"}}`)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = conn.Write(writeCtx, coderws.MessageText, payload)
}

func jsonMarshalCyberBlockedWSError() ([]byte, error) {
	return json.Marshal(gin.H{
		"event_id": "evt_cyber_session_blocked",
		"type":     "error",
		"error": gin.H{
			"type":    "permission_error",
			"code":    "session_blocked_by_cyber_policy",
			"message": cyberSessionBlockedClientMsg,
		},
	})
}

// --- dedicated Ops entries queued from the gateway handler ---
//
// OpenAIGatewayHandler has no OpsService, so it parks dedicated entries on the
// gin context; OpsErrorLoggerMiddleware flushes them and skips generic logging
// for the same request.
const opsDedicatedEntriesKey = "ops_dedicated_entries"

func appendOpsDedicatedErrorEntry(c *gin.Context, entry *service.OpsInsertErrorLogInput) {
	if c == nil || entry == nil {
		return
	}
	var entries []*service.OpsInsertErrorLogInput
	if v, ok := c.Get(opsDedicatedEntriesKey); ok {
		entries, _ = v.([]*service.OpsInsertErrorLogInput)
	}
	entries = append(entries, entry)
	c.Set(opsDedicatedEntriesKey, entries)
}

func takeOpsDedicatedErrorEntries(c *gin.Context) []*service.OpsInsertErrorLogInput {
	if c == nil {
		return nil
	}
	v, ok := c.Get(opsDedicatedEntriesKey)
	if !ok {
		return nil
	}
	entries, _ := v.([]*service.OpsInsertErrorLogInput)
	c.Set(opsDedicatedEntriesKey, nil)
	return entries
}
