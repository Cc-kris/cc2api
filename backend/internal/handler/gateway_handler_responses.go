package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// Responses handles OpenAI Responses API endpoint for Anthropic platform groups.
// POST /v1/responses
// This converts Responses API requests to Anthropic format, forwards to Anthropic
// upstream, and converts responses back to Responses format.
func (h *GatewayHandler) Responses(c *gin.Context) {
	streamStarted := false

	requestStart := time.Now()

	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.responsesErrorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.responsesErrorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	if rejectSystemOneOnlyPlatform(c, apiKey, h.responsesErrorResponse) {
		return
	}
	reqLog := requestLogger(
		c,
		"handler.gateway.responses",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)

	// Read request body
	body, err := readRequestBodyWithDiagnostics(c)
	if err != nil {
		if handleRequestBodyReadError(c, reqLog, err) {
			return
		}
		status, message := requestBodyReadFailure(reqLog, c.Request, err)
		h.responsesErrorResponse(c, status, "invalid_request_error", message)
		return
	}

	if len(body) == 0 {
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	setOpsRequestContext(c, "", false)

	// Validate JSON
	if !gjson.ValidBytes(body) {
		logRequestBodyParseFailure(requestLogger(c, "handler.gateway.responses"), body, nil)
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}

	// Extract model and stream using gjson (like OpenAI handler)
	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || modelResult.String() == "" {
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := modelResult.String()
	reqStream, ok := parseOpenAICompatibleStream(body)
	if !ok {
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", invalidStreamFieldTypeMessage)
		return
	}
	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))

	setOpsRequestContext(c, reqModel, reqStream)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(reqStream, false)))

	// 解析渠道级模型映射
	channelMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, reqModel)
	selectionModel := resolveChannelMappedAccountSelectionModel(reqModel, channelMapping, true)

	// Claude Code only restriction: /v1/responses is never a Claude Code
	// endpoint. With a fallback group the request continues and account selection
	// (checkClaudeCodeRestriction) schedules it in the fallback group; without one
	// it is rejected here.
	if apiKey.Group != nil && apiKey.Group.ClaudeCodeOnly && apiKey.Group.FallbackGroupID == nil {
		h.responsesErrorResponse(c, http.StatusForbidden, "permission_error",
			"This group is restricted to Claude Code clients (/v1/messages only)")
		return
	}

	if geminiImageGenerationRejected(c, apiKey, nil, reqModel, channelMapping.MappedModel) {
		h.responsesErrorResponse(c, http.StatusBadRequest, "invalid_request_error", service.ImageGenerationPermissionMessage())
		return
	}

	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, reqModel, body); decision != nil && !decision.AllowNextStage {
		h.responsesSecurityAuditError(c, decision)
		return
	}

	// Error passthrough binding
	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}

	subscription, _ := middleware2.GetSubscriptionFromContext(c)

	service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())
	routingStart := time.Now()

	userReleaseFunc, err := h.concurrencyHelper.AcquireUserSlotWithWait(c, subject.UserID, subject.Concurrency, reqStream, &streamStarted)
	if err != nil {
		reqLog.Warn("gateway.responses.user_slot_acquire_failed", zap.Error(err))
		h.handleConcurrencyError(c, err, "user", streamStarted)
		return
	}
	userReleaseFunc = wrapReleaseOnDone(c.Request.Context(), userReleaseFunc)
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	// 2. Re-check billing
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("gateway.responses.billing_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.responsesErrorResponse(c, status, code, message)
		return
	}

	// 余额模式在途预占（V03-R12），计费落库后释放；换号复用同一个预占。
	inflightDone, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription,
		withGeminiImageEstimate(tokenInflightEstimate(reqModel, body, ""), body, reqModel, channelMapping.MappedModel))
	if err != nil {
		reqLog.Info("gateway.responses.inflight_reservation_rejected", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.responsesErrorResponse(c, status, code, message)
		return
	}
	defer inflightDone()

	// Parse request for session hash
	parsedReq, _ := service.ParseGatewayRequest(body, "responses")
	if parsedReq == nil {
		parsedReq = &service.ParsedRequest{Model: reqModel, Stream: reqStream, Body: body}
	}
	parsedReq.SessionContext = &service.SessionContext{
		ClientIP:  middleware2.SecurityClientIP(c),
		UserAgent: c.GetHeader("User-Agent"),
		APIKeyID:  apiKey.ID,
	}
	sessionHash := h.gatewayService.GenerateSessionHash(parsedReq)

	// 3. Account selection + failover loop
	c.Request = c.Request.WithContext(service.WithProfitVetoBudget(c.Request.Context()))
	fs := NewFailoverState(h.maxAccountSwitches, false).WithAnyErrorFailover(c.Request.Context(), h.cfg)
	submitUsageFor := func(account *service.Account, result *service.ForwardResult, upstreamEndpoint string, forceCacheBilling bool) {
		userAgent := c.GetHeader("User-Agent")
		clientIP := middleware2.SecurityClientIP(c)
		requestPayloadHash := service.HashUsageRequestPayload(body)
		inboundEndpoint := GetInboundEndpoint(c)
		quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
		upstreamAttempts := usageUpstreamAttemptsSnapshot(c)
		usageSessionID := service.ExtractClientSessionID(c)
		usageResult := result.CloneForUsageRecord(account)
		upstreamCostMultiplier := service.CloneDecimalSnapshot(account.UpstreamCostMultiplier)
		channelUsageFields := channelMapping.ToUsageFields(reqModel, usageResult.UpstreamModel)
		requestedPublicModel := compositeRequestedPublicModel(apiKey, reqModel)
		clonedAttempts := service.CloneUsageUpstreamAttempts(upstreamAttempts)
		h.submitUsageRecordTask(c.Request.Context(), func(ctx context.Context) {
			if err := h.gatewayService.RecordUsage(ctx, &service.RecordUsageInput{
				Result:                 usageResult,
				QuotaPlatform:          quotaPlatform,
				APIKey:                 apiKey,
				User:                   apiKey.User,
				Account:                account,
				UpstreamCostMultiplier: upstreamCostMultiplier,
				Subscription:           subscription,
				InboundEndpoint:        inboundEndpoint,
				UpstreamEndpoint:       upstreamEndpoint,
				UserAgent:              userAgent,
				IPAddress:              clientIP,
				SessionID:              usageSessionID,
				RequestPayloadHash:     requestPayloadHash,
				ForceCacheBilling:      forceCacheBilling,
				APIKeyService:          h.apiKeyService,
				ChannelUsageFields:     channelUsageFields,
				RequestedPublicModel:   requestedPublicModel,
				UpstreamAttempts:       clonedAttempts,
			}); err != nil {
				reqLog.Error("gateway.responses.record_usage_failed",
					zap.Int64("account_id", account.ID),
					zap.Error(err),
				)
			}
		})
	}
	sessionTracker := newSessionLeaseTracker(h.gatewayService, sessionHash)
	defer sessionTracker.releaseUnserved(context.Background())

	var lastObservedAccount *service.Account
	var lastObservedEndpoint string
	continuingResponse := false
	observedSettled := false
	settleObservedAttempt := func() {
		// A successful continuation settles through the success path only.
		if observedSettled || !streamStarted || fs.LastObservedResult == nil || lastObservedAccount == nil {
			return
		}
		observedSettled = true
		sessionTracker.markServed(context.Background(), lastObservedAccount)
		submitUsageFor(lastObservedAccount, fs.LastObservedResult, lastObservedEndpoint, fs.LastObservedForceCacheBilling)
	}
	finishExhausted := func(lastErr *service.UpstreamFailoverError) {
		if !service.IsResponseCommitted(c) {
			if continuingResponse {
				// The last attempt may reject the request before writing any SSE.
				service.StreamContinuationFromContext(c).WriteResponsesExhaustedFailure(c, "All available accounts exhausted")
			} else {
				h.handleResponsesFailoverExhausted(c, lastErr, streamStarted)
			}
		}
		settleObservedAttempt()
	}

	for {
		if clientDisconnectedBeforeCommit(c) {
			settleObservedAttempt()
			return
		}
		selection, err := h.gatewayService.SelectAccountWithLoadAwareness(c.Request.Context(), apiKey.GroupID, sessionHash, selectionModel, fs.FailedAccountIDs, "", int64(0))
		if err != nil {
			if clientDisconnectedBeforeCommit(c) {
				reqLog.Info("gateway.responses.account_select_aborted_client_disconnected", zap.Error(err))
				settleObservedAttempt()
				return
			}
			if len(fs.FailedAccountIDs) == 0 {
				markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				diagnosis := classifySelectionFailureError(err, classifyNoAccountErrorFromGin(c, h.gatewayService, apiKey, selectionModel, reqModel, platformForModelDiagnosis(apiKey, service.PlatformAnthropic)))
				h.responsesErrorResponse(c, diagnosis.Status, diagnosis.ErrType, diagnosis.Message)
				settleObservedAttempt()
				return
			}
			action := fs.HandleSelectionExhausted(c.Request.Context())
			switch action {
			case FailoverContinue:
				continue
			case FailoverCanceled:
				markGatewayClientCanceledStatus(c)
				settleObservedAttempt()
				return
			default:
				if fs.LastFailoverErr != nil {
					finishExhausted(fs.LastFailoverErr)
				} else {
					h.responsesErrorResponse(c, http.StatusBadGateway, "server_error", "All available accounts exhausted")
					settleObservedAttempt()
				}
				return
			}
		}
		account := selection.Account
		sessionTracker.track(selection)
		setOpsSelectedAccount(c, account.ID, account.Platform)

		// 4. Acquire account concurrency slot
		accountReleaseFunc := selection.ReleaseFunc
		if !selection.Acquired {
			if selection.WaitPlan == nil {
				markOpsRoutingCapacityLimited(c)
				h.responsesErrorResponse(c, http.StatusServiceUnavailable, "api_error", "No available accounts")
				settleObservedAttempt()
				return
			}
			accountReleaseFunc, err = h.concurrencyHelper.AcquireAccountSlotWithWaitTimeout(
				c,
				account.ID,
				selection.WaitPlan.MaxConcurrency,
				selection.WaitPlan.Timeout,
				reqStream,
				&streamStarted,
			)
			if err != nil {
				reqLog.Warn("gateway.responses.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
				h.handleConcurrencyError(c, err, "account", streamStarted)
				settleObservedAttempt()
				return
			}
		}
		accountReleaseFunc = wrapReleaseOnDone(c.Request.Context(), accountReleaseFunc)

		// 5. Forward request
		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		forwardStart := time.Now()
		writerSizeBeforeForward := c.Writer.Size()
		forwardBody := body
		if channelMapping.Mapped {
			forwardBody = h.gatewayService.ReplaceModelInBody(body, channelMapping.MappedModel)
		}
		streamCont := service.StreamContinuationFromContext(c)
		if streamCont == nil && reqStream && anyErrorFailoverEnabled(c.Request.Context(), h.cfg) {
			streamCont = service.AttachStreamContinuation(c)
		}
		var result *service.ForwardResult
		setActualUpstreamEndpoint(c, "")
		if shouldUseAntigravityCompat(account) {
			if h.antigravityGatewayService == nil {
				h.responsesErrorResponse(c, http.StatusBadGateway, "upstream_error", "Antigravity compatibility service is not configured")
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				settleObservedAttempt()
				return
			}
			setActualUpstreamEndpoint(c, EndpointAntigravityGenerateContent)
			result, err = h.antigravityGatewayService.ForwardAsResponses(c.Request.Context(), c, account, forwardBody, parsedReq)
		} else {
			result, err = h.gatewayService.ForwardAsResponses(c.Request.Context(), c, account, forwardBody, parsedReq)
		}
		forwardDurationMs := time.Since(forwardStart).Milliseconds()
		upstreamLatencyMs, _ := getContextInt64(c, service.OpsUpstreamLatencyMsKey)
		responseLatencyMs := forwardDurationMs
		if upstreamLatencyMs > 0 && forwardDurationMs > upstreamLatencyMs {
			responseLatencyMs = forwardDurationMs - upstreamLatencyMs
		}
		service.SetOpsLatencyMs(c, service.OpsResponseLatencyMsKey, responseLatencyMs)
		if err == nil && result != nil && result.FirstTokenMs != nil {
			service.SetOpsLatencyMs(c, service.OpsTimeToFirstTokenMsKey, int64(*result.FirstTokenMs))
		}

		if accountReleaseFunc != nil {
			accountReleaseFunc()
		}

		// Persist observed usage if a native read timed out or the bridge already
		// ended the stream with a protocol error. Never append a second terminal.
		// A buffered result reaches here only for the idle error after observed usage
		// (the service returns nil otherwise), and only when the JSON 502 was committed.
		billPartialStream := result != nil && ((result.Stream && (errors.Is(err, service.ErrAnthropicNativeStreamIdle) || service.IsResponseCommitted(c))) ||
			(!result.Stream && errors.Is(err, service.ErrAnthropicNativeStreamIdle) && service.IsResponseCommitted(c)))
		if err != nil && !billPartialStream {
			var failoverErr *service.UpstreamFailoverError
			if errors.As(err, &failoverErr) {
				appendBillableUsageAttemptFromFailover(c, account, reqModel, failoverErr)
				wroteDuringForward := c.Writer.Size() != writerSizeBeforeForward
				if wroteDuringForward && !failoverErr.SafeToFailoverAfterWrite {
					streamStarted = true
					h.handleResponsesFailoverExhausted(c, failoverErr, true)
					settleObservedAttempt()
					return
				}
				if wroteDuringForward || streamCont.Active() {
					streamStarted = true
				}
				prevObservedID := fs.LastObservedAccountID
				action := fs.HandleFailoverError(c.Request.Context(), h.gatewayService, account.ID, account.Platform, failoverErr, account)
				if failoverErr.ObservedUsage != nil && fs.LastObservedResult != nil && fs.LastObservedAccountID == account.ID {
					lastObservedAccount = account
					lastObservedEndpoint = GetUpstreamEndpoint(c, account.Platform)
					stampForwardUsageAudit(c, fs.LastObservedResult)
					if prevObservedID != 0 && prevObservedID != account.ID {
						sessionTracker.release(c.Request.Context(), prevObservedID)
					}
				}
				switch action {
				case FailoverContinue:
					if fs.LastObservedResult == nil || fs.LastObservedAccountID != account.ID {
						sessionTracker.release(c.Request.Context(), account.ID)
					}
					if failoverErr.Reason == service.GatewayFailureReasonStreamInterrupted && failoverErr.SafeToFailoverAfterWrite && streamCont.Active() {
						continuingResponse = true
					}
					continue
				case FailoverExhausted:
					finishExhausted(fs.LastFailoverErr)
					return
				case FailoverCanceled:
					markGatewayClientCanceledStatus(c)
					settleObservedAttempt()
					return
				}
			}
			if isGatewayClientCanceled(c, err) {
				markGatewayClientCanceledStatus(c)
				if result != nil {
					sessionTracker.markServed(context.Background(), account)
					stampForwardUsageAudit(c, result)
					submitUsageFor(account, result, GetUpstreamEndpoint(c, account.Platform), false)
				} else {
					settleObservedAttempt()
				}
				return
			}
			upstreamErrorAlreadyCommunicated := gatewayForwardErrorAlreadyCommunicated(c, writerSizeBeforeForward, err)
			wroteFallback := false
			if !upstreamErrorAlreadyCommunicated && !service.IsResponseCommitted(c) {
				wroteFallback = h.ensureForwardErrorResponse(c, streamStarted)
			}
			reqLog.Error("gateway.responses.forward_failed",
				zap.Int64("account_id", account.ID),
				zap.Bool("fallback_error_response_written", wroteFallback),
				zap.Bool("upstream_error_response_already_written", upstreamErrorAlreadyCommunicated),
				zap.Error(err),
			)
			settleObservedAttempt()
			return
		}

		// 6. Record usage
		sessionTracker.markServed(c.Request.Context(), account)
		stampForwardUsageAudit(c, result)
		submitUsageFor(account, result, GetUpstreamEndpoint(c, account.Platform), false)
		return
	}
}

// responsesErrorResponse writes an error in OpenAI Responses API format.
// When SSE admission heartbeats were already flushed without a semantic response,
// it emits a single protocol-valid response.failed SSE frame instead of bare JSON.
func (h *GatewayHandler) responsesErrorResponse(c *gin.Context, status int, code, message string) {
	if c == nil || c.Writer == nil || service.IsResponseCommitted(c) {
		return
	}
	if streamCont := service.StreamContinuationFromContext(c); streamCont != nil && streamCont.Active() {
		streamCont.WriteResponsesExhaustedFailure(c, message)
		return
	}
	if gatewayStreamHasOnlyHeartbeats(c) {
		service.MarkOpsStreamError(c, code, message, status)
		writeResponsesFailedSSE(c, code, "", message)
		return
	}
	if c.Writer.Written() {
		return
	}
	service.MarkResponseCommitted(c)
	c.JSON(status, gin.H{
		"error": gin.H{
			"code":    code,
			"message": message,
		},
	})
}

// handleResponsesFailoverExhausted writes a failover-exhausted error in Responses format.
func (h *GatewayHandler) handleResponsesFailoverExhausted(c *gin.Context, lastErr *service.UpstreamFailoverError, streamStarted bool) {
	if c == nil || c.Writer == nil || service.IsResponseCommitted(c) {
		return
	}
	statusCode := http.StatusBadGateway
	if lastErr != nil && lastErr.StatusCode > 0 {
		statusCode = lastErr.StatusCode
	}
	if streamStarted {
		// Only continuation failovers leave an open stream for this handler to end.
		if lastErr != nil && lastErr.SafeToFailoverAfterWrite {
			switch lastErr.Reason {
			case service.GatewayFailureReasonStreamInterrupted, service.GatewayFailureReasonStreamContinuationUnsupported:
				service.StreamContinuationFromContext(c).WriteResponsesExhaustedFailure(c, "All available accounts exhausted")
			}
			return
		}
		// A slot-wait heartbeat commits HTTP 200 before any upstream response.
		// Emit a single protocol-valid response.failed frame when only heartbeats exist.
		if gatewayStreamHasOnlyHeartbeats(c) {
			if lastErr != nil && lastErr.Reason == service.AntigravityCredentialRejectedReason && lastErr.ClientMessage != "" {
				clientStatus := lastErr.ClientStatusCode
				if clientStatus == 0 {
					clientStatus = http.StatusBadGateway
				}
				service.SetOpsUpstreamError(c, clientStatus, lastErr.ClientMessage, "")
				service.MarkOpsStreamError(c, "authentication_error", lastErr.ClientMessage, clientStatus)
				writeResponsesFailedSSE(c, "authentication_error", "", lastErr.ClientMessage)
				return
			}
			if lastErr != nil && service.IsOpenAISilentRefusalErrorBody(lastErr.ResponseBody) {
				service.SetOpsUpstreamError(c, statusCode, service.OpenAISilentRefusalClientMessage(), "")
				service.MarkOpsStreamError(c, "upstream_error", service.OpenAISilentRefusalClientMessage(), http.StatusBadGateway)
				writeResponsesFailedSSE(c, "upstream_error", "", service.OpenAISilentRefusalClientMessage())
				return
			}
			mappedStatus, errType, errMsg := h.mapUpstreamError(statusCode)
			service.MarkOpsStreamError(c, errType, errMsg, mappedStatus)
			writeResponsesFailedSSE(c, errType, "", errMsg)
		}
		return
	}
	if lastErr != nil && lastErr.Reason == service.AntigravityCredentialRejectedReason && lastErr.ClientMessage != "" {
		clientStatus := lastErr.ClientStatusCode
		if clientStatus == 0 {
			clientStatus = http.StatusBadGateway
		}
		service.SetOpsUpstreamError(c, clientStatus, lastErr.ClientMessage, "")
		h.responsesErrorResponse(c, clientStatus, "authentication_error", lastErr.ClientMessage)
		return
	}
	if lastErr != nil && service.IsOpenAISilentRefusalErrorBody(lastErr.ResponseBody) {
		service.SetOpsUpstreamError(c, statusCode, service.OpenAISilentRefusalClientMessage(), "")
		h.responsesErrorResponse(c, http.StatusBadGateway, "upstream_error", service.OpenAISilentRefusalClientMessage())
		return
	}
	// Keep the native Messages failover-exhausted HTTP status policy; only the
	// error envelope is specific to the client protocol.
	statusCode, _, _ = h.mapUpstreamError(statusCode)
	h.responsesErrorResponse(c, statusCode, "server_error", "All available accounts exhausted")
}
