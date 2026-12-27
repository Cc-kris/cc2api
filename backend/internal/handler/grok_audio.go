package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const statusClientClosedRequest = 499

// GrokRealtime exposes xAI's native Voice Realtime WebSocket.
// Only Grok-platform API keys may use this endpoint.
func (h *OpenAIGatewayHandler) GrokRealtime(c *gin.Context) {
	if c == nil || c.Request == nil || !isOpenAIWSUpgradeRequest(c.Request) {
		h.errorResponse(c, http.StatusUpgradeRequired, "invalid_request_error", "WebSocket upgrade required (Upgrade: websocket)")
		return
	}
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil || apiKey.Group == nil || apiKey.Group.Platform != service.PlatformGrok {
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Realtime API is not supported for this platform")
		return
	}
	if !h.ensureResponsesDependencies(c, nil) {
		return
	}
	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}

	reqLog := requestLogger(c, "handler.openai_gateway.grok_realtime")
	model := c.Query("model")
	if strings.TrimSpace(model) == "" {
		model = "grok-voice-latest"
	}
	// 余额模式在途预留（与计费同口径估算；计费任务扣减余额缓存后才释放）。
	inflightDone, inflightErr := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, service.InflightEstimateRequest{Model: model, Kind: service.InflightEstimateAudio, AudioMode: "realtime", AudioUnits: 1})
	if inflightErr != nil {
		status, code, message, retryAfter := billingErrorDetails(inflightErr)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}
	defer inflightDone()

	// Keep the HTTP response uncommitted while selecting and probing an account.
	// Realtime is not an HTTP streaming response; using reqStream=true here would
	// let the wait queue flush an SSE ping before the WebSocket handshake succeeds.
	// All pre-accept attempts share a single 12s dial timeout budget.
	preAcceptCtx, cancelPreAccept := context.WithTimeout(c.Request.Context(), service.DefaultGrokRealtimeDialTimeout)
	defer cancelPreAccept()

	failed := map[int64]struct{}{}
	var selection *service.AccountSelectionResult
	var release func()
	var token string
	var upstream *service.GrokRealtimeUpstream
	var candidateSeen bool
	for attempts := 0; attempts < 4; attempts++ {
		if preAcceptCtx.Err() != nil || failoverClientGone(c) {
			break
		}
		// Realtime's voice model is not a text-model capability. Passing a
		// concrete text model here would reject accounts mapped only to an
		// older/default text model before the upstream handshake can decide.
		// An empty requested model keeps account selection capability-based;
		// the actual voice model remains in the upstream WS query below.
		candidate, _, selectErr := h.gatewayService.SelectAccountWithSchedulerForCapability(
			preAcceptCtx, apiKey.GroupID, "", "", "", failed,
			service.OpenAIUpstreamTransportHTTPSSE,
			service.OpenAIEndpointCapabilityChatCompletions,
			false, false, false, service.PlatformGrok,
		)
		if selectErr != nil || candidate == nil || candidate.Account == nil {
			break
		}
		candidateSeen = true
		account := candidate.Account
		var slotOK bool
		release, slotOK = h.tryAcquireGrokVoiceAccountSlot(preAcceptCtx, c, apiKey.GroupID, "", candidate, reqLog)
		if !slotOK {
			if failoverClientGone(c) {
				return
			}
			failed[account.ID] = struct{}{}
			continue
		}
		var credErr error
		token, _, credErr = h.gatewayService.GetRequestCredential(preAcceptCtx, c, account)
		if credErr != nil {
			release()
			release = nil
			failed[account.ID] = struct{}{}
			continue
		}
		candidateUpstream, openErr := h.gatewayService.OpenGrokRealtime(preAcceptCtx, account, token, model, c.Request.URL.Query())
		if openErr != nil {
			reqLog.Warn("grok_realtime.pre_accept_failed", zap.Int64("account_id", account.ID), zap.Error(openErr))
			statusCode := http.StatusBadGateway
			var dialErr *service.GrokRealtimeDialError
			if errors.As(openErr, &dialErr) && dialErr.StatusCode > 0 {
				statusCode = dialErr.StatusCode
			}
			h.gatewayService.HandleGrokRealtimeUpstreamError(c.Request.Context(), account, statusCode, []byte(openErr.Error()))
			release()
			release = nil
			failed[account.ID] = struct{}{}
			continue
		}
		selection, upstream = candidate, candidateUpstream
		break
	}
	if selection == nil || selection.Account == nil || release == nil || upstream == nil {
		if !candidateSeen {
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No available Grok accounts")
		} else {
			h.errorResponse(c, http.StatusBadGateway, "upstream_error", "Grok realtime upstream unavailable")
		}
		return
	}
	cancelPreAccept()
	defer release()
	defer func() { _ = upstream.Close() }()

	conn, err := coderws.Accept(c.Writer, c.Request, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()

	started := time.Now()
	audioObserved, proxyErr := h.gatewayService.ProxyGrokRealtimeConn(c.Request.Context(), c, conn, upstream)
	elapsed := time.Since(started)
	if proxyErr != nil {
		reqLog.Info("grok_realtime.proxy_failed", zap.Error(proxyErr))
		if !isExpectedGrokRealtimeClose(proxyErr) {
			_ = conn.Close(coderws.StatusInternalError, "upstream realtime websocket failed")
			return
		}
	}
	if result := grokRealtimeBillingResult(model, elapsed, audioObserved); result != nil {
		h.recordGrokVoiceUsage(c, apiKey, selection.Account, subscription, "realtime", nil, result)
	}
}

func grokRealtimeBillingResult(model string, elapsed time.Duration, audioObserved bool) *service.OpenAIForwardResult {
	if !audioObserved || elapsed <= 0 {
		return nil
	}
	billingRequestID := service.StableGrokRealtimeBillingRequestID("")
	return &service.OpenAIForwardResult{
		RequestID:              billingRequestID,
		ForcedBillingRequestID: billingRequestID,
		Model:                  model,
		Duration:               elapsed,
		AudioUsage:             &service.AudioUsage{Mode: "realtime", DurationOrUnits: elapsed.Minutes()},
	}
}

func isExpectedGrokRealtimeClose(err error) bool {
	if err == nil {
		return true
	}
	switch coderws.CloseStatus(err) {
	case coderws.StatusNormalClosure, coderws.StatusGoingAway,
		coderws.StatusNoStatusRcvd, coderws.StatusAbnormalClosure:
		return true
	default:
		return false
	}
}

// GrokVoice handles xAI Voice HTTP endpoints. endpoint is "tts", "stt", or "custom-voices[/...]".
func (h *OpenAIGatewayHandler) GrokVoice(c *gin.Context, endpoint string) {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil || apiKey.Group == nil || apiKey.Group.Platform != service.PlatformGrok {
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Voice API is not supported for this platform")
		return
	}
	if !h.ensureResponsesDependencies(c, nil) {
		return
	}
	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}

	readStart := time.Now()
	body, err := readGrokVoiceGatewayBody(c)
	if err != nil {
		if errors.Is(err, errGrokVoiceBodyRequired) {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		bodyLog := requestLogger(c, "handler.openai_gateway.grok_voice", zap.String("endpoint", endpoint))
		status, message := classifyGrokVoiceBodyReadFailure(c, bodyLog, err, time.Since(readStart))
		h.errorResponse(c, status, "invalid_request_error", message)
		return
	}
	if endpoint == "tts" {
		subject, _ := middleware2.GetAuthSubjectFromContext(c)
		reqLog := requestLogger(c, "handler.openai_gateway.grok_voice", zap.String("endpoint", endpoint))
		// TTS bodies use {"input":"..."} (and variants). Normalize to chat messages so
		// content moderation extractors see the spoken text.
		auditBody := body
		if input := extractGrokTTSInputText(body); input != "" {
			if b, marshalErr := json.Marshal(map[string]any{
				"messages": []map[string]any{{"role": "user", "content": input}},
			}); marshalErr == nil {
				auditBody = b
			}
		}
		if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIChat, "grok-4.5", auditBody); decision != nil && !decision.AllowNextStage {
			h.openAISecurityAuditError(c, decision)
			return
		}
	}
	// 余额模式在途预留（与计费同口径估算；计费任务扣减余额缓存后才释放）。
	inflightDone, inflightErr := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, grokVoiceInflightEstimate(endpoint, body))
	if inflightErr != nil {
		status, code, message, retryAfter := billingErrorDetails(inflightErr)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}
	defer inflightDone()

	contentType := c.GetHeader("Content-Type")
	failed := map[int64]struct{}{}
	var last *service.UpstreamFailoverError
	reqLog := requestLogger(c, "handler.openai_gateway.grok_voice", zap.String("endpoint", endpoint))
	selectionModel := "grok-4.5"

	for attempts := 0; attempts < 4; attempts++ {
		if failoverClientGone(c) {
			return
		}
		selection, _, selectErr := h.gatewayService.SelectAccountWithSchedulerForCapability(
			c.Request.Context(),
			apiKey.GroupID,
			"",
			"",
			selectionModel,
			failed,
			service.OpenAIUpstreamTransportHTTPSSE,
			service.OpenAIEndpointCapabilityChatCompletions,
			false,
			false,
			false,
			service.PlatformGrok,
		)
		if selectErr != nil || selection == nil || selection.Account == nil {
			if last != nil {
				h.handleFailoverExhausted(c, last, false)
			} else {
				h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No available Grok accounts")
			}
			return
		}
		account := selection.Account
		release, slotOK := h.tryAcquireGrokVoiceAccountSlot(c.Request.Context(), c, apiKey.GroupID, "", selection, reqLog)
		if !slotOK {
			if failoverClientGone(c) {
				return
			}
			failed[account.ID] = struct{}{}
			continue
		}
		result, forwardErr := func() (*service.OpenAIForwardResult, error) {
			defer release()
			return h.gatewayService.ForwardGrokVoice(c.Request.Context(), c, account, endpoint, body, contentType)
		}()
		if forwardErr == nil {
			h.recordGrokVoiceUsage(c, apiKey, account, subscription, endpoint, body, result)
			return
		}
		var failoverErr *service.UpstreamFailoverError
		if errors.As(forwardErr, &failoverErr) && failoverErr.ShouldRetryNextAccount() {
			failed[account.ID] = struct{}{}
			last = failoverErr
			continue
		}
		// Non-failover errors: handleGrokMediaErrorResponse / transport already wrote response.
		return
	}
	if last != nil {
		h.handleFailoverExhausted(c, last, false)
	} else {
		h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No available Grok accounts")
	}
}

func safeGrokVoiceRelease(ctx context.Context, releaseFunc func()) func() {
	if wrapped := wrapReleaseOnDone(ctx, releaseFunc); wrapped != nil {
		return wrapped
	}
	return func() {}
}

// tryAcquireGrokVoiceAccountSlot acquires an account concurrency slot in non-stream
// mode (never flushing SSE queue-ping headers) and avoids writing an HTTP error on
// per-candidate slot failure so the caller can exclude the candidate and retry another.
func (h *OpenAIGatewayHandler) tryAcquireGrokVoiceAccountSlot(
	ctx context.Context,
	c *gin.Context,
	groupID *int64,
	sessionHash string,
	selection *service.AccountSelectionResult,
	reqLog *zap.Logger,
) (func(), bool) {
	if selection == nil || selection.Account == nil {
		return nil, false
	}
	sessionCtx := c.Request.Context()
	account := selection.Account
	if selection.Acquired {
		return safeGrokVoiceRelease(sessionCtx, selection.ReleaseFunc), true
	}
	if selection.WaitPlan == nil || h.concurrencyHelper == nil {
		return nil, false
	}

	fastReleaseFunc, fastAcquired, err := h.concurrencyHelper.TryAcquireAccountSlot(
		ctx,
		account.ID,
		selection.WaitPlan.MaxConcurrency,
	)
	if err != nil {
		if reqLog != nil {
			reqLog.Warn("grok_voice.account_slot_quick_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		}
		return nil, false
	}
	if fastAcquired {
		if sessionHash != "" {
			if bindErr := h.gatewayService.BindStickySession(sessionCtx, groupID, sessionHash, account.ID); bindErr != nil && reqLog != nil {
				reqLog.Warn("grok_voice.bind_sticky_session_failed", zap.Int64("account_id", account.ID), zap.Error(bindErr))
			}
		}
		return safeGrokVoiceRelease(sessionCtx, fastReleaseFunc), true
	}

	canWait, waitErr := h.concurrencyHelper.IncrementAccountWaitCount(ctx, account.ID, selection.WaitPlan.MaxWaiting)
	if waitErr != nil {
		if reqLog != nil {
			reqLog.Warn("grok_voice.account_wait_counter_increment_failed", zap.Int64("account_id", account.ID), zap.Error(waitErr))
		}
		return nil, false
	}
	if !canWait {
		if reqLog != nil {
			reqLog.Info("grok_voice.account_wait_queue_full",
				zap.Int64("account_id", account.ID),
				zap.Int("max_waiting", selection.WaitPlan.MaxWaiting),
			)
		}
		return nil, false
	}

	accountWaitCounted := true
	releaseWait := func() {
		if accountWaitCounted {
			h.concurrencyHelper.DecrementAccountWaitCount(sessionCtx, account.ID)
			accountWaitCounted = false
		}
	}
	defer releaseWait()

	waitTimeout := selection.WaitPlan.Timeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, false
		}
		if waitTimeout <= 0 || remaining < waitTimeout {
			waitTimeout = remaining
		}
	}
	var streamStarted bool
	accountReleaseFunc, err := h.concurrencyHelper.AcquireAccountSlotWithWaitTimeout(
		c,
		account.ID,
		selection.WaitPlan.MaxConcurrency,
		waitTimeout,
		false,
		&streamStarted,
	)
	if err != nil {
		if reqLog != nil {
			reqLog.Warn("grok_voice.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		}
		return nil, false
	}
	releaseWait()
	if sessionHash != "" {
		if bindErr := h.gatewayService.BindStickySession(sessionCtx, groupID, sessionHash, account.ID); bindErr != nil && reqLog != nil {
			reqLog.Warn("grok_voice.bind_sticky_session_failed", zap.Int64("account_id", account.ID), zap.Error(bindErr))
		}
	}
	return safeGrokVoiceRelease(sessionCtx, accountReleaseFunc), true
}

// recordGrokVoiceUsage bills TTS/STT/realtime via group audio prices when AudioUsage is set.
func (h *OpenAIGatewayHandler) recordGrokVoiceUsage(
	c *gin.Context,
	apiKey *service.APIKey,
	account *service.Account,
	subscription *service.UserSubscription,
	endpoint string,
	body []byte,
	result *service.OpenAIForwardResult,
) {
	if h == nil || c == nil || apiKey == nil || account == nil || result == nil {
		return
	}
	if result.AudioUsage == nil {
		return
	}
	// Ensure forced durable request ids even if callers forget (realtime/tts/stt money path).
	if mode := strings.TrimSpace(result.AudioUsage.Mode); mode == "realtime" {
		result.RequestID = service.StableGrokRealtimeBillingRequestID(result.RequestID)
	} else {
		result.RequestID = service.StableGrokAudioBillingRequestID(result.RequestID)
	}
	result.ForcedBillingRequestID = result.RequestID

	userAgent := c.GetHeader("User-Agent")
	clientIP := middleware2.SecurityClientIP(c)
	sessionID := service.ExtractClientSessionID(c)
	requestPayloadHash := service.HashUsageRequestPayload(body)
	if requestPayloadHash == "" {
		requestPayloadHash = service.HashUsageRequestPayload([]byte(endpoint))
	}
	inboundEndpoint := GetInboundEndpoint(c)
	upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)
	model := strings.TrimSpace(result.Model)
	if model == "" {
		model = endpoint
	}
	channelUsageFields := service.ChannelUsageFields{
		OriginalModel:      model,
		ChannelMappedModel: model,
	}
	upstreamCostMultiplier := service.CloneDecimalSnapshot(account.UpstreamCostMultiplier)
	var userID int64
	if apiKey.User != nil {
		userID = apiKey.User.ID
	}

	h.submitMandatoryUsageRecordTask(c.Request.Context(), func(ctx context.Context) {
		if err := h.gatewayService.RecordUsage(ctx, &service.OpenAIRecordUsageInput{
			Result:                 result,
			APIKey:                 apiKey,
			User:                   apiKey.User,
			Account:                account,
			Subscription:           subscription,
			InboundEndpoint:        inboundEndpoint,
			UpstreamEndpoint:       upstreamEndpoint,
			UserAgent:              userAgent,
			IPAddress:              clientIP,
			SessionID:              sessionID,
			RequestPayloadHash:     requestPayloadHash,
			APIKeyService:          h.apiKeyService,
			UpstreamCostMultiplier: upstreamCostMultiplier,
			ChannelUsageFields:     channelUsageFields,
		}); err != nil {
			logger.L().With(
				zap.String("component", "handler.openai_gateway.grok_voice"),
				zap.Int64("user_id", userID),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Any("group_id", apiKey.GroupID),
				zap.String("endpoint", endpoint),
				zap.Int64("account_id", account.ID),
			).Error("grok_voice.record_usage_failed", zap.Error(err))
		}
	})
}

var errGrokVoiceBodyRequired = errors.New("request body is required")

// readGrokVoiceGatewayBody returns errGrokVoiceBodyRequired for a missing body;
// any other error comes from the shared bounded/classified reader.
func readGrokVoiceGatewayBody(c *gin.Context) ([]byte, error) {
	if c == nil || c.Request == nil {
		return nil, errGrokVoiceBodyRequired
	}
	if c.Request.Body == nil {
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodDelete {
			return nil, nil
		}
		return nil, errGrokVoiceBodyRequired
	}
	return pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
}

// classifyGrokVoiceBodyReadFailure maps body read failures from Grok Voice routes
// to accurate HTTP status codes (413 too large, 408 timeout, 499 client disconnect,
// 400 incomplete/malformed) while recording strictly payload-free diagnostics.
func classifyGrokVoiceBodyReadFailure(c *gin.Context, reqLog *zap.Logger, err error, readDuration time.Duration) (int, string) {
	setOpsRequestBodyDiagnostics(c, err, readDuration)
	if maxErr, ok := extractMaxBytesError(err); ok {
		return http.StatusRequestEntityTooLarge, buildBodyTooLargeMessage(maxErr.Limit)
	}
	logRequestBodyReadFailure(reqLog, c.Request, err)
	info, _ := pkghttputil.RequestBodyReadErrorInfo(err)
	// Check timeout before client disconnect because an HTTP/1 read deadline
	// can also cancel the request context.
	if (info != nil && info.Kind == pkghttputil.RequestBodyReadTimeout) || isGrokVoiceBodyReadTimeout(err) {
		return http.StatusRequestTimeout, requestBodyReadClientMessage(err)
	}
	if (info != nil && info.Kind == pkghttputil.RequestBodyReadClientDisconnected) ||
		errors.Is(err, context.Canceled) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		failoverClientGone(c) {
		return statusClientClosedRequest, requestBodyReadClientMessage(err)
	}
	return http.StatusBadRequest, requestBodyReadClientMessage(err)
}

func isGrokVoiceBodyReadTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// extractGrokTTSInputText pulls the primary spoken text from a TTS JSON body.
func extractGrokTTSInputText(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	for _, key := range []string{"input", "text", "prompt"} {
		if v, ok := payload[key]; ok {
			if s, ok := v.(string); ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
