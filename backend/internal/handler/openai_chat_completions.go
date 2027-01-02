package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

func (h *OpenAIGatewayHandler) handleChatUsageFailoverExhausted(c *gin.Context, err *service.UpstreamFailoverError, streamStarted bool) {
	if !writeGrokMissingUsageChatError(c, err, streamStarted) {
		h.handleFailoverExhausted(c, err, streamStarted)
	}
}

// ChatCompletions handles OpenAI Chat Completions API requests.
// POST /v1/chat/completions
func (h *OpenAIGatewayHandler) ChatCompletions(c *gin.Context) {
	streamStarted := false
	defer h.recoverResponsesPanic(c, &streamStarted)

	requestStart := time.Now()

	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(
		c,
		"handler.openai_gateway.chat_completions",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)

	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}

	body, err := readRequestBodyWithDiagnostics(c)
	if err != nil {
		if handleRequestBodyReadError(c, reqLog, err) {
			return
		}
		status, message := requestBodyReadFailure(reqLog, c.Request, err)
		if h.writeBodyTooLargePassthrough(c, status, message) {
			return
		}
		h.errorResponse(c, status, "invalid_request_error", message)
		return
	}
	if len(body) == 0 {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	if !gjson.ValidBytes(body) {
		logRequestBodyParseFailure(requestLogger(c, "handler.openai.chat_completions"), body, nil)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}

	modelResult := gjson.GetBytes(body, "model")
	reqModel, validModelField := extractOpenAIRequestModel(body)
	if !validModelField {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqStream, ok := parseOpenAICompatibleStream(body)
	if !ok {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", invalidStreamFieldTypeMessage)
		return
	}
	if service.IsGPTImageGenerationModel(reqModel) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", chatCompletionsImageModelUnsupportedMessage)
		return
	}
	requestPlatform := openAICompatibleRequestPlatform(apiKey, c.Request.Context())
	if requestPlatform == service.PlatformOpenAI && shouldFallbackOpenAIClientModel(reqModel) {
		fallbackModel := ""
		if h.gatewayService != nil {
			fallbackModel = h.gatewayService.ResolveOpenAIPlatformFallbackModel(c.Request.Context())
		}
		if fallbackModel == "" {
			fallbackModel = service.OpenAIDefaultFallbackModel()
		}
		updatedBody, fallbackReqModel, fallbackApplied, fallbackErr := applyOpenAIClientDefaultModelFallback(body, reqModel, fallbackModel)
		if fallbackErr != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
			return
		}
		if fallbackApplied {
			reqLog.Info("openai_chat_completions.model_default_fallback_applied",
				zap.String("requested_model", modelResult.String()),
				zap.String("fallback_model", fallbackReqModel),
			)
			body = updatedBody
			reqModel = fallbackReqModel
		}
	}

	if cappedBody, changed, policyErr := applyOpenAIReasoningEffortPolicyForRequest(c, apiKey, body); policyErr != nil {
		respondOpenAIReasoningEffortPolicyError(c, policyErr, h.errorResponse)
		return
	} else if changed {
		body = cappedBody
	}

	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))

	setOpsRequestContext(c, reqModel, reqStream)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(reqStream, false)))

	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIChat, reqModel, body); decision != nil && !decision.AllowNextStage {
		h.openAISecurityAuditError(c, decision)
		return
	}
	if h.rejectIfCyberSessionBlocked(c, apiKey, body, reqModel, cyberBlockFormatChat) {
		return
	}

	// 解析渠道级模型映射
	channelMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, reqModel)
	if channelMapping.Mapped {
		c.Request = c.Request.WithContext(service.WithChannelRequestedModel(c.Request.Context(), reqModel))
	}
	forwardModel := openAIChannelForwardModel(channelMapping, reqModel)
	// A channel may map a text model onto a GPT image model; reject that too
	// before any account selection or concurrency slot is acquired.
	if service.IsGPTImageGenerationModel(forwardModel) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", chatCompletionsImageModelUnsupportedMessage)
		return
	}

	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}

	subscription, _ := middleware2.GetSubscriptionFromContext(c)

	service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())
	routingStart := time.Now()

	userReleaseFunc, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, reqStream, &streamStarted, reqLog)
	if !acquired {
		return
	}
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("openai_chat_completions.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.handleStreamingAwareError(c, status, code, message, streamStarted)
		return
	}

	// 余额模式在途预占（V03-R12），计费落库后释放；换号复用同一个预占。
	inflightDone, inflightErr := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription,
		tokenInflightEstimate(reqModel, body, service.InflightOpenAIServiceTier(body)))
	if inflightErr != nil {
		reqLog.Info("openai_chat_completions.inflight_reservation_rejected", zap.Error(inflightErr))
		status, code, message, retryAfter := billingErrorDetails(inflightErr)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.handleStreamingAwareError(c, status, code, message, streamStarted)
		return
	}
	defer inflightDone()

	// Keep HTTP Chat Completions turns on the account that owns the upstream
	// prompt cache when the client does not provide an explicit session key.
	sessionHash := h.gatewayService.GenerateHTTPStableSessionHash(c, body)
	promptCacheKey := h.gatewayService.ExtractSessionID(c, body)

	maxAccountSwitches := effectiveMaxAccountSwitches(c.Request.Context(), h.cfg, h.maxAccountSwitches)
	switchCount := 0
	failedAccountIDs := make(map[int64]struct{})
	sameAccountRetryCount := make(map[int64]int)
	var lastFailoverErr *service.UpstreamFailoverError
	var oauth429FailoverState service.OpenAIOAuth429FailoverState

	for {
		if clientDisconnectedBeforeCommit(c) {
			return
		}
		reqLog.Debug("openai_chat_completions.account_selecting", zap.Int("excluded_account_count", len(failedAccountIDs)))
		selection, scheduleDecision, err := h.gatewayService.SelectAccountWithSchedulerForCapability(
			c.Request.Context(),
			apiKey.GroupID,
			"",
			sessionHash,
			forwardModel,
			failedAccountIDs,
			service.OpenAIUpstreamTransportAny,
			service.OpenAIEndpointCapabilityChatCompletions,
			false,
			false,
			true,
			requestPlatform,
		)
		if err != nil {
			if clientDisconnectedBeforeCommit(c) {
				reqLog.Info("openai_chat_completions.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			reqLog.Warn("openai_chat_completions.account_select_failed",
				zap.Error(err),
				zap.Int("excluded_account_count", len(failedAccountIDs)),
			)
			if len(failedAccountIDs) == 0 {
				// 没有账号支持该模型 → 404 model_not_found；其他原因仍 503（V02-T28）。
				// 永久配置诊断（404）优先于瞬时冷却提示；都未命中时保留 V02 的容量占用标记（V04 AC16）。
				cls := classifyOpenAINoAccountError(c, h.gatewayService, apiKey.GroupID, forwardModel, reqModel, requestPlatform)
				diagnosis := classifySelectionFailureError(err, cls)
				if !diagnosis.ModelNotFound {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				}
				h.handleStreamingAwareError(c, diagnosis.Status, diagnosis.ErrType, diagnosis.Message, streamStarted)
				return
			} else {
				if lastFailoverErr != nil {
					h.handleChatUsageFailoverExhausted(c, lastFailoverErr, streamStarted)
				} else {
					h.handleStreamingAwareError(c, http.StatusBadGateway, "api_error", "Upstream request failed", streamStarted)
				}
				return
			}
		}
		if selection == nil || selection.Account == nil {
			if lastFailoverErr.IsCredentialFailure() {
				h.handleFailoverExhausted(c, lastFailoverErr, streamStarted)
				return
			}
			cls := classifyOpenAINoAccountError(c, h.gatewayService, apiKey.GroupID, forwardModel, reqModel, requestPlatform)
			if !cls.ModelNotFound {
				markOpsRoutingCapacityLimited(c)
			}
			h.handleStreamingAwareError(c, cls.Status, cls.ErrType, cls.Message, streamStarted)
			return
		}
		account := selection.Account
		sessionHash = ensureOpenAIPoolModeSessionHash(sessionHash, account)
		reqLog.Debug("openai_chat_completions.account_selected", zap.Int64("account_id", account.ID), zap.String("account_name", account.Name))
		_ = scheduleDecision
		setOpsSelectedAccount(c, account.ID, account.Platform)

		accountReleaseFunc, acquired := h.acquireResponsesAccountSlot(c, apiKey.GroupID, sessionHash, selection, reqStream, &streamStarted, reqLog)
		if !acquired {
			return
		}

		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		forwardStart := time.Now()

		forwardBody := body
		if channelMapping.Mapped {
			forwardBody = h.gatewayService.ReplaceModelInBody(body, channelMapping.MappedModel)
		}
		writerSizeBeforeForward := c.Writer.Size()
		result, err := func() (*service.OpenAIForwardResult, error) {
			defer func() {
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
			}()
			return h.gatewayService.ForwardAsChatCompletions(c.Request.Context(), c, account, forwardBody, promptCacheKey, "")
		}()
		var cyberBlockBodyChat []byte
		if service.GetOpsCyberPolicy(c) != nil {
			cyberBlockBodyChat = body
		}
		h.recordCyberPolicyIfMarked(c, apiKey, account, subscription, reqModel, err != nil, cyberBlockBodyChat, channelMapping.ToUsageFields(reqModel, ""), service.HashUsageRequestPayload(body))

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
		if err != nil {
			if account.IsGrokOAuth() && c.Request != nil && c.Request.Context().Err() != nil {
				markGatewayClientCanceledStatus(c)
				if !result.HasObservedBillableUsage() {
					return
				}
			} else if result != nil && result.ImageCount > 0 {
				reqLog.Warn("openai_chat_completions.forward_partial_error_with_image_result",
					zap.Int64("account_id", account.ID),
					zap.Int("image_count", result.ImageCount),
					zap.Error(err),
				)
			} else {
				var failoverErr *service.UpstreamFailoverError
				if errors.As(err, &failoverErr) {
					appendBillableUsageAttemptFromFailover(c, account, reqModel, failoverErr)
					if c.Request.Context().Err() != nil {
						// The client is gone, so nothing can receive a replay. Stop without switching accounts.
						markGatewayClientCanceledStatus(c)
						return
					}
					if c.Writer.Size() != writerSizeBeforeForward {
						h.handleChatUsageFailoverExhausted(c, failoverErr, true)
						return
					}
					if failoverErr.ShouldReportAccountScheduleFailure() && !service.ShouldSkipOpenAISchedulerFailureReport(failoverErr) {
						h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(forwardModel, nil), false, nil, failoverErr)
					}
					if grokCredentialStopsFailover(failoverErr) {
						h.handleFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					// Pool mode: retry on the same account
					if retryLimit := sameAccountRetryLimit(c.Request.Context(), h.cfg, account, failoverErr); retryLimit > 0 {
						if sameAccountRetryCount[account.ID] < retryLimit {
							sameAccountRetryCount[account.ID]++
							reqLog.Warn("openai_chat_completions.pool_mode_same_account_retry",
								zap.Int64("account_id", account.ID),
								zap.Int("upstream_status", failoverErr.StatusCode),
								zap.Int("retry_limit", retryLimit),
								zap.Int("retry_count", sameAccountRetryCount[account.ID]),
							)
							select {
							case <-c.Request.Context().Done():
								markGatewayClientCanceledStatus(c)
								return
							case <-time.After(sameAccountRetryDelay):
							}
							continue
						}
					}
					h.gatewayService.RecordOpenAIAccountSwitch()
					failedAccountIDs[account.ID] = struct{}{}
					lastFailoverErr = failoverErr
					if switchCount >= maxAccountSwitches {
						h.handleChatUsageFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					switchCount++
					if shouldRespectOAuth429StormStop(c.Request.Context(), h.cfg) && h.gatewayService.ShouldStopOpenAIOAuth429Failover(account, failoverErr.StatusCode, switchCount, &oauth429FailoverState) {
						h.handleChatUsageFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					failoverSwitchFields := appendSanitizedProxyLogFields([]zap.Field{
						zap.Int64("account_id", account.ID),
						zap.Int("upstream_status", failoverErr.StatusCode),
						zap.Int("switch_count", switchCount),
						zap.Int("max_switches", maxAccountSwitches),
					}, account)
					reqLog.Warn("openai_chat_completions.upstream_failover_switching", failoverSwitchFields...)
					continue
				}
				_, _, isClassifiedStreamErr := service.OpenAIUpstreamStreamReadErrorDetails(err)
				clientCanceled := c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled)
				if (!isClassifiedStreamErr && isGatewayClientCanceled(c, err)) || (isClassifiedStreamErr && clientCanceled) {
					markGatewayClientCanceledStatus(c)
					if !result.HasObservedBillableUsage() {
						return
					}
				} else {
					if !service.ShouldSkipOpenAISchedulerFailureReport(err) {
						h.gatewayService.ReportOpenAIAccountScheduleResultWithModel(account.ID, openAIScheduleReportModel(account, forwardModel, result), false, nil)
					}
					if streamCode, wroteStreamFallback, handled := h.handleOpenAIUpstreamStreamReadError(c, err, streamStarted); handled {
						reqLog.Warn("openai_chat_completions.forward_failed",
							zap.Int64("account_id", account.ID),
							zap.String("error_code", streamCode),
							zap.Bool("fallback_error_response_written", wroteStreamFallback),
							zap.Error(err),
						)
						if !result.HasObservedBillableUsage() {
							return
						}
					} else {
						upstreamErrorAlreadyCommunicated := openAIForwardErrorAlreadyCommunicated(c, writerSizeBeforeForward, err)
						wroteFallback := false
						if !upstreamErrorAlreadyCommunicated {
							wroteFallback = h.ensureForwardErrorResponse(c, streamStarted)
						}
						reqLog.Warn("openai_chat_completions.forward_failed",
							zap.Int64("account_id", account.ID),
							zap.Bool("fallback_error_response_written", wroteFallback),
							zap.Bool("upstream_error_response_already_written", upstreamErrorAlreadyCommunicated),
							zap.Error(err),
						)
						return
					}
				}
			}
		}
		if err == nil && result != nil && result.SucceededForScheduling() {
			h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(forwardModel, result), true, result.FirstTokenMs)
		}
		userAgent := c.GetHeader("User-Agent")
		clientIP := middleware2.SecurityClientIP(c)
		inboundEndpoint := GetInboundEndpoint(c)
		upstreamEndpoint := resolveRawCCUpstreamEndpoint(c, account)

		upstreamAttempts := usageUpstreamAttemptsSnapshot(c)
		// V03-R11 审计：在 gin.Context 有效时补齐只读审计字段。
		stampOpenAIUsageAudit(c, result)
		usageSessionID := service.ExtractClientSessionID(c)
		cyberBlocked := service.GetOpsCyberPolicy(c) != nil
		usageResult := result.CloneForUsageRecord(account)
		upstreamCostMultiplier := service.CloneDecimalSnapshot(account.UpstreamCostMultiplier)
		channelUsageFields := channelMapping.ToUsageFields(reqModel, usageResult.UpstreamModel)
		requestedPublicModel := compositeRequestedPublicModel(apiKey, reqModel)
		clonedAttempts := service.CloneUsageUpstreamAttempts(upstreamAttempts)
		h.submitOpenAIUsageRecordTask(c.Request.Context(), usageResult, func(ctx context.Context) {
			if err := h.gatewayService.RecordUsage(ctx, &service.OpenAIRecordUsageInput{
				Result:                 usageResult,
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
				APIKeyService:          h.apiKeyService,
				ChannelUsageFields:     channelUsageFields,
				RequestedPublicModel:   requestedPublicModel,
				UpstreamAttempts:       clonedAttempts,
				CyberBlocked:           cyberBlocked,
			}); err != nil {
				logger.L().With(
					zap.String("component", "handler.openai_gateway.chat_completions"),
					zap.Int64("user_id", subject.UserID),
					zap.Int64("api_key_id", apiKey.ID),
					zap.Any("group_id", apiKey.GroupID),
					zap.String("model", reqModel),
					zap.Int64("account_id", account.ID),
				).Error("openai_chat_completions.record_usage_failed", zap.Error(err))
			}
		})
		if err == nil {
			reqLog.Debug("openai_chat_completions.request_completed",
				zap.Int64("account_id", account.ID),
				zap.Int("switch_count", switchCount),
			)
		}
		return
	}
}

// resolveRawCCUpstreamEndpoint returns the actual upstream endpoint for
// OpenAI Chat Completions requests. For APIKey accounts whose upstream
// is forced or probed to not support the Responses API, the request is
// forwarded directly to /v1/chat/completions — not through the default
// CC→Responses conversion path.
func resolveRawCCUpstreamEndpoint(c *gin.Context, account *service.Account) string {
	if account != nil && account.Type == service.AccountTypeAPIKey &&
		!openai_compat.ShouldUseResponsesAPI(account.Extra) {
		return "/v1/chat/completions"
	}
	return GetUpstreamEndpoint(c, account.Platform)
}
