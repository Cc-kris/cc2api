package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// chatCompletionsImageModelUnsupportedMessage is the shared 400 message returned
// when a GPT image-generation model is sent to a Chat Completions endpoint.
// Image models must go through the Images/Responses image paths instead.
const chatCompletionsImageModelUnsupportedMessage = "This model is not supported on the Chat Completions endpoint"

// ChatCompletions handles OpenAI Chat Completions API endpoint for Anthropic platform groups.
// POST /v1/chat/completions
// This converts Chat Completions requests to Anthropic format (via Responses format chain),
// forwards to Anthropic upstream, and converts responses back to Chat Completions format.
func (h *GatewayHandler) ChatCompletions(c *gin.Context) {
	streamStarted := false

	requestStart := time.Now()

	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.chatCompletionsErrorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.chatCompletionsErrorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	if rejectSystemOneOnlyPlatform(c, apiKey, h.chatCompletionsErrorResponse) {
		return
	}
	reqLog := requestLogger(
		c,
		"handler.gateway.chat_completions",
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
		h.chatCompletionsErrorResponse(c, status, "invalid_request_error", message)
		return
	}

	if len(body) == 0 {
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	setOpsRequestContext(c, "", false)

	// Validate JSON
	if !gjson.ValidBytes(body) {
		logRequestBodyParseFailure(requestLogger(c, "handler.gateway.chat_completions"), body, nil)
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}

	// Extract model and stream
	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || modelResult.String() == "" {
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := modelResult.String()
	reqStream, ok := parseOpenAICompatibleStream(body)
	if !ok {
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", invalidStreamFieldTypeMessage)
		return
	}
	if service.IsGPTImageGenerationModel(reqModel) {
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", chatCompletionsImageModelUnsupportedMessage)
		return
	}
	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))

	setOpsRequestContext(c, reqModel, reqStream)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(reqStream, false)))

	// 解析渠道级模型映射
	channelMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, reqModel)
	selectionModel := resolveChannelMappedAccountSelectionModel(reqModel, channelMapping, true)
	// A channel may map a text model onto a GPT image model; reject that too
	// before any account selection or concurrency slot is acquired.
	if service.IsGPTImageGenerationModel(selectionModel) {
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", chatCompletionsImageModelUnsupportedMessage)
		return
	}

	// Claude Code only restriction: /v1/chat/completions is never a Claude Code
	// endpoint. With a fallback group the request continues and account selection
	// (checkClaudeCodeRestriction) schedules it in the fallback group; without one
	// it is rejected here.
	if apiKey.Group != nil && apiKey.Group.ClaudeCodeOnly && apiKey.Group.FallbackGroupID == nil {
		h.chatCompletionsErrorResponse(c, http.StatusForbidden, "permission_error",
			"This group is restricted to Claude Code clients (/v1/messages only)")
		return
	}

	if geminiImageGenerationRejected(c, apiKey, nil, reqModel, channelMapping.MappedModel) {
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", service.ImageGenerationPermissionMessage())
		return
	}

	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIChat, reqModel, body); decision != nil && !decision.AllowNextStage {
		h.openAISecurityAuditError(c, decision)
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
		reqLog.Warn("gateway.cc.user_slot_acquire_failed", zap.Error(err))
		h.handleConcurrencyError(c, err, "user", streamStarted)
		return
	}
	userReleaseFunc = wrapReleaseOnDone(c.Request.Context(), userReleaseFunc)
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	// 2. Re-check billing
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("gateway.cc.billing_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.chatCompletionsErrorResponse(c, status, code, message)
		return
	}

	// 余额模式在途预占（V03-R12），计费落库后释放；换号复用同一个预占。
	inflightDone, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription,
		withGeminiImageEstimate(tokenInflightEstimate(reqModel, body, ""), body, reqModel, channelMapping.MappedModel))
	if err != nil {
		reqLog.Info("gateway.cc.inflight_reservation_rejected", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.chatCompletionsErrorResponse(c, status, code, message)
		return
	}
	defer inflightDone()

	// Parse request for session hash
	parsedReq, _ := service.ParseGatewayRequest(body, "chat_completions")
	if parsedReq == nil {
		parsedReq = &service.ParsedRequest{Model: reqModel, Stream: reqStream, Body: body}
	}
	parsedReq.SessionContext = &service.SessionContext{
		ClientIP:  middleware2.SecurityClientIP(c),
		UserAgent: c.GetHeader("User-Agent"),
		APIKeyID:  apiKey.ID,
	}
	sessionHash := h.gatewayService.GenerateSessionHash(parsedReq)
	groupPlatform := effectiveGatewayGroupPlatform(c.Request.Context(), apiKey)
	selectionSessionHash := sessionHash
	if groupPlatform == service.PlatformGemini && selectionSessionHash != "" {
		selectionSessionHash = "gemini:" + selectionSessionHash
	}

	// 3. Account selection + failover loop
	c.Request = c.Request.WithContext(service.WithProfitVetoBudget(c.Request.Context()))
	fs := NewFailoverState(h.maxAccountSwitches, false).WithAnyErrorFailover(c.Request.Context(), h.cfg)
	if groupPlatform == service.PlatformGemini {
		fs = NewFailoverState(h.maxAccountSwitchesGemini, false).WithAnyErrorFailover(c.Request.Context(), h.cfg)
	}

	sessionTracker := newSessionLeaseTracker(h.gatewayService, selectionSessionHash)
	defer sessionTracker.releaseUnserved(context.Background())

	for {
		if clientDisconnectedBeforeCommit(c) {
			return
		}
		selection, err := h.gatewayService.SelectAccountWithLoadAwareness(c.Request.Context(), apiKey.GroupID, selectionSessionHash, selectionModel, fs.FailedAccountIDs, "", int64(0))
		if err != nil {
			if clientDisconnectedBeforeCommit(c) {
				reqLog.Info("gateway.cc.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			if len(fs.FailedAccountIDs) == 0 {
				markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				diagnosis := classifySelectionFailureError(err, classifyNoAccountErrorFromGin(c, h.gatewayService, apiKey, selectionModel, reqModel, groupPlatform))
				h.chatCompletionsErrorResponse(c, diagnosis.Status, diagnosis.ErrType, diagnosis.Message)
				return
			}
			action := fs.HandleSelectionExhausted(c.Request.Context())
			switch action {
			case FailoverContinue:
				continue
			case FailoverCanceled:
				markGatewayClientCanceledStatus(c)
				return
			default:
				if fs.LastFailoverErr != nil {
					h.handleCCFailoverExhausted(c, fs.LastFailoverErr, streamStarted)
				} else {
					h.chatCompletionsErrorResponse(c, http.StatusBadGateway, "server_error", "All available accounts exhausted")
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
				h.chatCompletionsErrorResponse(c, http.StatusServiceUnavailable, "api_error", "No available accounts")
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
				reqLog.Warn("gateway.cc.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
				h.handleConcurrencyError(c, err, "account", streamStarted)
				return
			}
		}
		accountReleaseFunc = wrapReleaseOnDone(c.Request.Context(), accountReleaseFunc)

		if groupPlatform == service.PlatformGemini && account.Platform != service.PlatformGemini {
			if accountReleaseFunc != nil {
				accountReleaseFunc()
			}
			sessionTracker.release(c.Request.Context(), account.ID)
			fs.FailedAccountIDs[account.ID] = struct{}{}
			continue
		}

		// 5. Forward request
		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		forwardStart := time.Now()
		writerSizeBeforeForward := c.Writer.Size()
		forwardBody := body
		if channelMapping.Mapped {
			forwardBody = h.gatewayService.ReplaceModelInBody(body, channelMapping.MappedModel)
		}
		var result *service.ForwardResult
		setActualUpstreamEndpoint(c, "")
		if account.Platform == service.PlatformGemini {
			if h.geminiCompatService == nil {
				h.chatCompletionsErrorResponse(c, http.StatusBadGateway, "upstream_error", "Gemini compatibility service is not configured")
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				return
			}
			result, err = h.geminiCompatService.ForwardAsChatCompletions(c.Request.Context(), c, account, forwardBody)
		} else if shouldUseAntigravityCompat(account) {
			if h.antigravityGatewayService == nil {
				h.chatCompletionsErrorResponse(c, http.StatusBadGateway, "upstream_error", "Antigravity compatibility service is not configured")
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				return
			}
			setActualUpstreamEndpoint(c, EndpointAntigravityGenerateContent)
			result, err = h.antigravityGatewayService.ForwardAsChatCompletions(c.Request.Context(), c, account, forwardBody, parsedReq)
		} else {
			result, err = h.gatewayService.ForwardAsChatCompletions(c.Request.Context(), c, account, forwardBody, parsedReq)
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
				if c.Writer.Size() != writerSizeBeforeForward {
					h.handleCCFailoverExhausted(c, failoverErr, true)
					return
				}
				action := fs.HandleFailoverError(c.Request.Context(), h.gatewayService, account.ID, account.Platform, failoverErr, account)
				switch action {
				case FailoverContinue:
					sessionTracker.release(c.Request.Context(), account.ID)
					continue
				case FailoverExhausted:
					h.handleCCFailoverExhausted(c, fs.LastFailoverErr, streamStarted)
					return
				case FailoverCanceled:
					markGatewayClientCanceledStatus(c)
					return
				}
			}
			if isGatewayClientCanceled(c, err) {
				markGatewayClientCanceledStatus(c)
				return
			}
			upstreamErrorAlreadyCommunicated := gatewayForwardErrorAlreadyCommunicated(c, writerSizeBeforeForward, err)
			wroteFallback := false
			if !upstreamErrorAlreadyCommunicated && !service.IsResponseCommitted(c) {
				wroteFallback = h.ensureForwardErrorResponse(c, streamStarted)
			}
			reqLog.Error("gateway.cc.forward_failed",
				zap.Int64("account_id", account.ID),
				zap.Bool("fallback_error_response_written", wroteFallback),
				zap.Bool("upstream_error_response_already_written", upstreamErrorAlreadyCommunicated),
				zap.Error(err),
			)
			return
		}

		// 6. Record usage
		sessionTracker.markServed(c.Request.Context(), account)
		userAgent := c.GetHeader("User-Agent")
		clientIP := middleware2.SecurityClientIP(c)
		requestPayloadHash := service.HashUsageRequestPayload(body)
		inboundEndpoint := GetInboundEndpoint(c)
		upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)

		quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
		upstreamAttempts := usageUpstreamAttemptsSnapshot(c)
		// V03-R11 审计：在 gin.Context 有效时补齐只读审计字段。
		stampForwardUsageAudit(c, result)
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
				APIKeyService:          h.apiKeyService,
				ChannelUsageFields:     channelUsageFields,
				RequestedPublicModel:   requestedPublicModel,
				UpstreamAttempts:       clonedAttempts,
			}); err != nil {
				reqLog.Error("gateway.cc.record_usage_failed",
					zap.Int64("account_id", account.ID),
					zap.Error(err),
				)
			}
		})
		return
	}
}

// chatCompletionsErrorResponse writes an error in OpenAI Chat Completions format.
// When SSE admission heartbeats were already flushed without a semantic response,
// it emits a single Chat SSE error frame instead of bare JSON.
func (h *GatewayHandler) chatCompletionsErrorResponse(c *gin.Context, status int, errType, message string) {
	if c == nil || c.Writer == nil || service.IsResponseCommitted(c) {
		return
	}
	if gatewayStreamHasOnlyHeartbeats(c) {
		service.MarkOpsStreamError(c, errType, message, status)
		writeChatCompletionsSSEError(c, errType, message)
		return
	}
	if c.Writer.Written() {
		return
	}
	service.MarkResponseCommitted(c)
	c.JSON(status, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}

func writeChatCompletionsSSEError(c *gin.Context, errType, message string) {
	if c == nil || c.Writer == nil || service.IsResponseCommitted(c) {
		return
	}
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		return
	}
	payload, err := json.Marshal(gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
	if err != nil {
		return
	}
	if _, writeErr := fmt.Fprintf(c.Writer, "event: error\ndata: %s\n\n", payload); writeErr != nil {
		_ = c.Error(writeErr)
	}
	flusher.Flush()
	service.MarkResponseCommitted(c)
}

// handleCCFailoverExhausted writes a failover-exhausted error in CC format.
func (h *GatewayHandler) handleCCFailoverExhausted(c *gin.Context, lastErr *service.UpstreamFailoverError, streamStarted bool) {
	if c == nil || c.Writer == nil || service.IsResponseCommitted(c) {
		return
	}
	if writeGrokMissingUsageChatError(c, lastErr, streamStarted) {
		return
	}
	statusCode := http.StatusBadGateway
	if lastErr != nil && lastErr.StatusCode > 0 {
		statusCode = lastErr.StatusCode
	}
	if streamStarted {
		if gatewayStreamHasOnlyHeartbeats(c) {
			if lastErr != nil && lastErr.Reason == service.AntigravityCredentialRejectedReason && lastErr.ClientMessage != "" {
				clientStatus := lastErr.ClientStatusCode
				if clientStatus == 0 {
					clientStatus = http.StatusBadGateway
				}
				service.SetOpsUpstreamError(c, clientStatus, lastErr.ClientMessage, "")
				service.MarkOpsStreamError(c, "authentication_error", lastErr.ClientMessage, clientStatus)
				writeChatCompletionsSSEError(c, "authentication_error", lastErr.ClientMessage)
				return
			}
			if lastErr != nil && service.IsOpenAISilentRefusalErrorBody(lastErr.ResponseBody) {
				service.SetOpsUpstreamError(c, statusCode, service.OpenAISilentRefusalClientMessage(), "")
				service.MarkOpsStreamError(c, "upstream_error", service.OpenAISilentRefusalClientMessage(), http.StatusBadGateway)
				writeChatCompletionsSSEError(c, "upstream_error", service.OpenAISilentRefusalClientMessage())
				return
			}
			mappedStatus, errType, errMsg := h.mapUpstreamError(statusCode)
			service.MarkOpsStreamError(c, errType, errMsg, mappedStatus)
			writeChatCompletionsSSEError(c, errType, errMsg)
		}
		return
	}
	if lastErr != nil && lastErr.Reason == service.AntigravityCredentialRejectedReason && lastErr.ClientMessage != "" {
		clientStatus := lastErr.ClientStatusCode
		if clientStatus == 0 {
			clientStatus = http.StatusBadGateway
		}
		service.SetOpsUpstreamError(c, clientStatus, lastErr.ClientMessage, "")
		h.chatCompletionsErrorResponse(c, clientStatus, "authentication_error", lastErr.ClientMessage)
		return
	}
	if lastErr != nil && service.IsOpenAISilentRefusalErrorBody(lastErr.ResponseBody) {
		service.SetOpsUpstreamError(c, statusCode, service.OpenAISilentRefusalClientMessage(), "")
		h.chatCompletionsErrorResponse(c, http.StatusBadGateway, "upstream_error", service.OpenAISilentRefusalClientMessage())
		return
	}
	// Keep the native Messages failover-exhausted HTTP status policy; only the
	// error envelope is specific to the client protocol.
	statusCode, _, _ = h.mapUpstreamError(statusCode)
	h.chatCompletionsErrorResponse(c, statusCode, "server_error", "All available accounts exhausted")
}
