package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// GrokImages handles xAI image generation/editing through Grok groups.
func (h *OpenAIGatewayHandler) GrokImages(c *gin.Context) {
	endpoint := service.GrokMediaEndpointImagesGenerations
	if strings.Contains(c.Request.URL.Path, "/images/edits") {
		endpoint = service.GrokMediaEndpointImagesEdits
	}
	h.handleGrokMedia(c, endpoint, "")
}

// GrokVideoGeneration handles xAI video generation through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoGeneration(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosGenerations, "")
}

// GrokVideoEdit handles asynchronous xAI video edits through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoEdit(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosEdits, "")
}

// GrokVideoExtension handles asynchronous xAI video extensions through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoExtension(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosExtensions, "")
}

// GrokVideoStatus handles xAI video status retrieval through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoStatus(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideoStatus, c.Param("request_id"))
}

// GrokVideoContent proxies downloadable video content through the task's upstream account.
func (h *OpenAIGatewayHandler) GrokVideoContent(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideoContent, c.Param("request_id"))
}

func (h *OpenAIGatewayHandler) handleGrokMedia(c *gin.Context, endpoint service.GrokMediaEndpoint, requestID string) {
	c.Request = c.Request.WithContext(service.WithProfitControlSuppressed(c.Request.Context()))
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
		"handler.openai_gateway.grok_media",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
		zap.String("endpoint", string(endpoint)),
	)
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}

	var body []byte
	var err error
	if endpoint.RequiresRequestBody() {
		body, err = pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			if handleRequestBodyReadError(c, reqLog, err) {
				return
			}
			status, message := requestBodyReadFailure(reqLog, c.Request, err)
			h.errorResponse(c, status, "invalid_request_error", message)
			return
		}
		if len(body) == 0 {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
			return
		}
	}

	contentType := c.GetHeader("Content-Type")
	requestInfo := service.ParseGrokMediaRequest(contentType, body)
	var parseErr error
	if endpoint.RequiresRequestBody() {
		requestInfo, parseErr = service.ParseGrokMediaRequestStrict(contentType, body)
	}
	if parseErr != nil {
		status := http.StatusBadRequest
		message := "Invalid media request body"
		if errors.Is(parseErr, service.ErrGrokMediaUploadPartTooLarge) {
			status = http.StatusRequestEntityTooLarge
			message = "Uploaded media exceeds the maximum allowed size"
		}
		reqLog.Warn("grok_media.request_parse_failed", zap.Error(parseErr))
		h.errorResponse(c, status, "invalid_request_error", message)
		return
	}
	if err := service.ValidateGrokMediaSourceImageLimit(endpoint, requestInfo); err != nil {
		reqLog.Info("grok_media.source_image_limit_exceeded", zap.Error(err))
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Image edits accept at most 3 source images")
		return
	}
	requestModel := requestInfo.Model
	routingModel := service.NormalizeGrokMediaModelForEndpoint(endpoint, requestModel, requestInfo.HasInputImage())
	if endpoint.IsGenerationRequest() && strings.TrimSpace(requestModel) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	if endpoint.IsVideoLookupRequest() && strings.TrimSpace(requestID) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "request_id is required")
		return
	}

	reqLog = reqLog.With(zap.String("model", requestModel))
	setOpsRequestContext(c, requestModel, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeSync))

	if endpoint.IsGenerationRequest() {
		if !service.GroupAllowsImageGeneration(apiKey.Group) {
			h.errorResponse(c, http.StatusForbidden, "permission_error", service.ImageGenerationPermissionMessage())
			return
		}
		if moderationBody := requestInfo.ModerationBody(); len(moderationBody) > 0 {
			decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIImages, requestModel, moderationBody)
			if decision != nil && !decision.AllowNextStage {
				h.openAISecurityAuditError(c, decision)
				return
			}
		}
		imageReleaseFunc, acquired := h.acquireImageGenerationSlot(c, streamStarted)
		if !acquired {
			return
		}
		if imageReleaseFunc != nil {
			defer imageReleaseFunc()
		}
	}

	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}

	var videoBinding *service.GrokVideoTaskBinding
	if endpoint.IsVideoLookupRequest() {
		videoBinding, err = h.gatewayService.ResolveGrokMediaVideoTask(
			c.Request.Context(), apiKey.GroupID, requestID, subject.UserID, apiKey.ID,
		)
		if err != nil {
			reqLog.Info("grok_media.video_lookup_owner_binding_missing", zap.Error(err))
			h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
			return
		}
	}

	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())

	userReleaseFunc, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, false, &streamStarted, reqLog)
	if !acquired {
		return
	}
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("grok_media.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}

	// 余额模式在途预占（V03-R12）：生成请求按张 / 按视频估算；状态与内容查询不预占。
	inflightDone, inflightErr := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription,
		grokMediaInflightEstimate(endpoint, requestModel, requestInfo, body))
	if inflightErr != nil {
		reqLog.Info("grok_media.inflight_reservation_rejected", zap.Error(inflightErr))
		status, code, message, retryAfter := billingErrorDetails(inflightErr)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}
	defer inflightDone()

	// Lookups already have a scoped cache key. Never bind a caller's generic
	// sticky session to a video task's upstream account.
	var sessionHash string
	if videoBinding == nil {
		sessionHash = h.gatewayService.GenerateGrokMediaSessionHash(c, body, requestModel)
	}
	requestCtx := c.Request.Context()
	// Keep the public model for billing and task binding, but select and forward the same upstream model.
	if upstream, ok := service.ResolvedUpstreamModelFromContext(requestCtx); ok && endpoint.IsVideoCreationRequest() && upstream != requestModel {
		routingModel = service.NormalizeGrokMediaModelForEndpoint(endpoint, upstream, requestInfo.HasInputImage())
		body = h.gatewayService.ReplaceModelInBody(body, upstream)
	}
	failedAccountIDs := make(map[int64]struct{})
	sameAccountRetryCount := make(map[int64]int)
	var pressureRetryAccountID int64
	var pressureRetryErr *service.UpstreamFailoverError
	var lastFailoverErr *service.UpstreamFailoverError
	var oauth429FailoverState service.OpenAIOAuth429FailoverState
	mediaEligibilityRejected := false
	switchCount := 0
	maxAccountSwitches := effectiveMaxAccountSwitches(c.Request.Context(), h.cfg, h.maxAccountSwitches)
	if maxAccountSwitches <= 0 {
		maxAccountSwitches = 3
	}
	routingStart := time.Now()
	requiredCapability := grokMediaRequiredCapability(endpoint)

	for {
		if failoverClientGone(c) {
			return
		}
		var selection *service.AccountSelectionResult
		var scheduleDecision service.OpenAIAccountScheduleDecision
		if pressureRetryAccountID != 0 {
			selection, scheduleDecision, err = h.gatewayService.SelectGrokMediaVideoTaskAccount(requestCtx, apiKey.GroupID, pressureRetryAccountID)
			if err != nil || selection == nil || selection.Account == nil {
				writeGrokMediaPressure(c, h, pressureRetryErr)
				return
			}
		} else if videoBinding != nil {
			selection, scheduleDecision, err = h.gatewayService.SelectGrokMediaVideoTaskAccount(requestCtx, apiKey.GroupID, videoBinding.AccountID)
			if err != nil {
				reqLog.Warn("grok_media.video_lookup_bound_account_unavailable", zap.Error(err))
				h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
				return
			}
		} else {
			selection, scheduleDecision, err = h.gatewayService.SelectAccountWithSchedulerForCapability(
				requestCtx, apiKey.GroupID, "", sessionHash, routingModel, failedAccountIDs,
				service.OpenAIUpstreamTransportHTTPSSE, requiredCapability, false, false, false, service.PlatformGrok,
			)
		}
		if err != nil {
			if failoverClientGone(c) {
				reqLog.Info("grok_media.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			reqLog.Warn("grok_media.account_select_failed",
				zap.Error(err),
				zap.Int("excluded_account_count", len(failedAccountIDs)),
			)
			if endpoint.IsGenerationRequest() && errors.Is(err, service.ErrNoAvailableAccounts) &&
				(len(failedAccountIDs) == 0 || (mediaEligibilityRejected && lastFailoverErr == nil)) {
				markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				h.errorResponse(c, http.StatusServiceUnavailable, "grok_media_no_eligible_account", "No eligible Grok media accounts")
				return
			}
			if len(failedAccountIDs) == 0 {
				markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No available compatible Grok accounts")
				return
			}
			if lastFailoverErr != nil {
				h.finishGrokMediaFailover(c, lastFailoverErr, false)
			} else {
				h.errorResponse(c, http.StatusBadGateway, "api_error", "Upstream request failed")
			}
			return
		}
		if selection == nil || selection.Account == nil {
			if lastFailoverErr.IsCredentialFailure() {
				h.finishGrokMediaFailover(c, lastFailoverErr, false)
				return
			}
			if endpoint.IsGenerationRequest() {
				markOpsRoutingCapacityLimited(c)
				h.errorResponse(c, http.StatusServiceUnavailable, "grok_media_no_eligible_account", "No eligible Grok media accounts")
				return
			}
			markOpsRoutingCapacityLimited(c)
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No available compatible Grok accounts")
			return
		}

		reqLog.Debug("grok_media.account_schedule_decision",
			zap.String("layer", scheduleDecision.Layer),
			zap.Bool("sticky_session_hit", scheduleDecision.StickySessionHit),
			zap.Int("candidate_count", scheduleDecision.CandidateCount),
			zap.Int("top_k", scheduleDecision.TopK),
			zap.Int64("latency_ms", scheduleDecision.LatencyMs),
			zap.Float64("load_skew", scheduleDecision.LoadSkew),
		)

		account := selection.Account
		releaseSelectedSlot := func() {
			if selection != nil && selection.Acquired && selection.ReleaseFunc != nil {
				release := selection.ReleaseFunc
				selection.ReleaseFunc = nil
				release()
			}
		}
		if endpoint.IsGenerationRequest() {
			eligible, eligibilityReason, eligibilityErr := func() (bool, string, error) {
				keepSlot := false
				defer func() {
					if !keepSlot {
						releaseSelectedSlot()
					}
				}()
				eligible, reason, err := h.ensureGrokMediaAccountEligibility(requestCtx, account)
				keepSlot = eligible
				return eligible, reason, err
			}()
			if !eligible {
				if pressureRetryErr != nil {
					writeGrokMediaPressure(c, h, pressureRetryErr)
					return
				}
				mediaEligibilityRejected = true
				failedAccountIDs[account.ID] = struct{}{}
				reqLog.Warn("grok_media.account_eligibility_rejected",
					zap.Int64("account_id", account.ID),
					zap.String("reason", eligibilityReason),
					zap.Bool("probe_failed", eligibilityErr != nil),
				)
				if switchCount >= maxAccountSwitches {
					if lastFailoverErr.IsCredentialFailure() {
						h.finishGrokMediaFailover(c, lastFailoverErr, false)
						return
					}
					markOpsRoutingCapacityLimited(c)
					h.errorResponse(c, http.StatusServiceUnavailable, "grok_media_no_eligible_account", "No eligible Grok media accounts")
					return
				}
				switchCount++
				continue
			}
		}
		if videoBinding == nil {
			sessionHash = ensureOpenAIPoolModeSessionHash(sessionHash, account)
		}
		setOpsSelectedAccount(c, account.ID, account.Platform)

		accountReleaseFunc, accountAcquired := h.acquireResponsesAccountSlot(c, apiKey.GroupID, sessionHash, selection, false, &streamStarted, reqLog)
		if !accountAcquired {
			return
		}

		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		forwardStart := time.Now()
		writerSizeBeforeForward := c.Writer.Size()
		result, err := func() (*service.OpenAIForwardResult, error) {
			defer func() {
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
			}()
			return h.gatewayService.ForwardGrokMedia(requestCtx, c, account, endpoint, requestID, body, contentType)
		}()

		forwardDurationMs := time.Since(forwardStart).Milliseconds()
		upstreamLatencyMs, _ := getContextInt64(c, service.OpsUpstreamLatencyMsKey)
		responseLatencyMs := forwardDurationMs
		if upstreamLatencyMs > 0 && forwardDurationMs > upstreamLatencyMs {
			responseLatencyMs = forwardDurationMs - upstreamLatencyMs
		}
		service.SetOpsLatencyMs(c, service.OpsResponseLatencyMsKey, responseLatencyMs)

		if err != nil {
			var failoverErr *service.UpstreamFailoverError
			if errors.As(err, &failoverErr) {
				appendBillableUsageAttemptFromFailover(c, account, requestModel, failoverErr)
				if failoverClientGone(c) {
					reqLog.Info("grok_media.failover_aborted_client_disconnected",
						zap.Int64("account_id", account.ID),
						zap.Int("upstream_status", failoverErr.StatusCode),
					)
					return
				}
				if failoverErr.Reason == service.GatewayFailureReasonGrokMediaPressure {
					if c.Writer.Size() == writerSizeBeforeForward && sameAccountRetryCount[account.ID] < sameAccountRetryLimit(requestCtx, h.cfg, account, failoverErr) {
						sameAccountRetryCount[account.ID]++
						pressureRetryAccountID, pressureRetryErr = account.ID, failoverErr
						select {
						case <-requestCtx.Done():
							return
						case <-time.After(sameAccountRetryDelay):
						}
						continue
					}
					writeGrokMediaPressure(c, h, failoverErr)
					return
				}
				if failoverErr.IsCredentialFailure() && (grokCredentialStopsFailover(failoverErr) ||
					endpoint.IsVideoLookupRequest() || pressureRetryErr != nil || c.Writer.Written()) {
					h.finishGrokMediaFailover(c, failoverErr, c.Writer.Written())
					return
				}
				if failoverErr.ShouldReportAccountScheduleFailure() && !service.ShouldSkipOpenAISchedulerFailureReport(failoverErr) {
					h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(routingModel, nil), false, nil, failoverErr)
				}
				if c.Writer.Size() != writerSizeBeforeForward {
					h.finishGrokMediaFailover(c, failoverErr, true)
					return
				}
				if !failoverErr.ShouldRetryNextAccount() {
					h.finishGrokMediaFailover(c, failoverErr, false)
					return
				}
				if endpoint.IsVideoLookupRequest() {
					h.finishGrokMediaFailover(c, failoverErr, false)
					return
				}
				if retryLimit := sameAccountRetryLimit(c.Request.Context(), h.cfg, account, failoverErr); retryLimit > 0 {
					if sameAccountRetryCount[account.ID] < retryLimit {
						sameAccountRetryCount[account.ID]++
						reqLog.Warn("grok_media.pool_mode_same_account_retry",
							zap.Int64("account_id", account.ID),
							zap.Int("upstream_status", failoverErr.StatusCode),
							zap.Int("retry_limit", retryLimit),
							zap.Int("retry_count", sameAccountRetryCount[account.ID]),
						)
						select {
						case <-requestCtx.Done():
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
					h.finishGrokMediaFailover(c, failoverErr, false)
					return
				}
				switchCount++
				if shouldRespectOAuth429StormStop(c.Request.Context(), h.cfg) && h.gatewayService.ShouldStopOpenAIOAuth429Failover(account, failoverErr.StatusCode, switchCount, &oauth429FailoverState) {
					h.finishGrokMediaFailover(c, failoverErr, false)
					return
				}
				reqLog.Warn("grok_media.upstream_failover_switching",
					zap.Int64("account_id", account.ID),
					zap.Int("upstream_status", failoverErr.StatusCode),
					zap.Int("switch_count", switchCount),
					zap.Int("max_switches", maxAccountSwitches),
				)
				continue
			}
			if !service.ShouldSkipOpenAISchedulerFailureReport(err) {
				h.gatewayService.ReportOpenAIAccountScheduleResultWithModel(account.ID, grokMediaScheduleModel(account, routingModel, result), false, nil)
			}
			if !service.IsResponseCommitted(c) && c.Writer.Size() == writerSizeBeforeForward {
				h.errorResponse(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
			}
			reqLog.Warn("grok_media.forward_failed",
				zap.Int64("account_id", account.ID),
				zap.Error(err),
			)
			return
		}

		if result != nil && result.SucceededForScheduling() {
			h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(routingModel, result), true, nil)
		}
		if endpoint.IsVideoCreationRequest() {
			if err := h.gatewayService.BindGrokMediaVideoTask(
				requestCtx, apiKey, subject.UserID, account.ID, result, requestModel,
			); err != nil {
				reqLog.Error("grok_media.bind_video_request_account_failed",
					zap.Int64("account_id", account.ID),
					zap.String("request_id", result.ResponseID),
					zap.Error(err),
				)
				h.errorResponse(c, http.StatusBadGateway, "upstream_error", "Video request could not be stored safely")
				return
			}
		}
		if err := h.gatewayService.CommitBufferedGrokMediaResponse(c, result); err != nil {
			reqLog.Error("grok_media.commit_buffered_response_failed", zap.Error(err))
			h.errorResponse(c, http.StatusBadGateway, "upstream_error", "Upstream response could not be delivered")
			return
		}
		if videoBinding.NeedsSettlement(result) {
			if err := h.gatewayService.ObserveGrokVideoCompletion(requestCtx, apiKey, subject.UserID, requestID, videoBinding, result); err != nil {
				reqLog.Error("grok_media.observe_video_completion_failed", zap.Error(err))
				return
			}
		}
		if videoBinding.NeedsSettlement(result) || shouldRecordGrokMediaUsage(endpoint, requestModel) {
			recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, result, requestModel, body, requestID, videoBinding)
		}
		reqLog.Debug("grok_media.request_completed",
			zap.Int64("account_id", account.ID),
			zap.Int("switch_count", switchCount),
		)
		return
	}
}

func (h *OpenAIGatewayHandler) finishGrokMediaFailover(c *gin.Context, failure *service.UpstreamFailoverError, committed bool) {
	if failure.IsCredentialFailure() {
		writeGrokCredentialFailure(c, committed, func(c *gin.Context, status int, errType, message string, committed bool) {
			// Media responses are not SSE; never append JSON to a committed body.
			if !committed {
				h.errorResponse(c, status, errType, message)
			}
		})
		return
	}
	h.handleFailoverExhausted(c, failure, committed)
}

func writeGrokMediaPressure(c *gin.Context, h *OpenAIGatewayHandler, failure *service.UpstreamFailoverError) {
	if c.Writer.Written() || failoverClientGone(c) {
		return
	}
	copyFailoverRetryAfter(c, failure.ResponseHeaders)
	h.errorResponse(c, http.StatusTooManyRequests, "rate_limit_error", "Upstream is temporarily busy; please retry")
}

func (h *OpenAIGatewayHandler) ensureGrokMediaAccountEligibility(ctx context.Context, account *service.Account) (bool, string, error) {
	if account == nil {
		return false, "missing_account", errors.New("grok media account is required")
	}
	eligible, reason := account.GrokMediaGenerationEligibility()
	if eligible || !account.CanProbeGrokMediaEligibility() {
		return eligible, reason, nil
	}
	if h == nil || h.grokMediaEligibilityProber == nil {
		return false, "billing_probe_unavailable", errors.New("grok media eligibility probe is not configured")
	}
	return h.grokMediaEligibilityProber.ProbeMediaEligibility(ctx, account.ID)
}

func grokMediaRequiredCapability(endpoint service.GrokMediaEndpoint) service.OpenAIEndpointCapability {
	if endpoint.IsGenerationRequest() {
		return service.OpenAIEndpointCapabilityGrokMediaGeneration
	}
	return ""
}

func grokMediaScheduleModel(account *service.Account, routingModel string, result *service.OpenAIForwardResult) string {
	if result != nil && strings.TrimSpace(result.UpstreamModel) != "" {
		return result.UpstreamModel
	}
	if account == nil {
		return strings.TrimSpace(routingModel)
	}
	return account.GetMappedModel(routingModel)
}

func shouldRecordGrokMediaUsage(endpoint service.GrokMediaEndpoint, requestModel string) bool {
	return endpoint.IsGenerationRequest() && !endpoint.IsVideoCreationRequest() && strings.TrimSpace(requestModel) != ""
}

func recordGrokMediaUsage(
	c *gin.Context,
	h *OpenAIGatewayHandler,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	subscription *service.UserSubscription,
	account *service.Account,
	result *service.OpenAIForwardResult,
	requestModel string,
	body []byte,
	requestID string,
	videoBinding *service.GrokVideoTaskBinding,
) {
	userAgent := c.GetHeader("User-Agent")
	clientIP := middleware2.SecurityClientIP(c)
	payloadForHash := body
	if len(payloadForHash) == 0 && strings.TrimSpace(requestID) != "" {
		payloadForHash = []byte(requestID)
	}
	inboundEndpoint := GetInboundEndpoint(c)
	upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)
	// OriginalModel 记录客户端请求的模型：composite 分组下 body 已被改写为具体模型，
	// 公开别名需从 context 取回，与其他端点的用量归因口径一致（计费不受影响：
	// BillingModelSource 为空不会触发来源覆盖）。
	channelUsageFields := service.ChannelUsageFields{
		OriginalModel:      requestModel,
		ChannelMappedModel: requestModel,
	}
	upstreamAttempts := usageUpstreamAttemptsSnapshot(c)
	// V03-R11 审计：在 gin.Context 有效时补齐只读审计字段。
	stampOpenAIUsageAudit(c, result)
	usageSessionID := service.ExtractClientSessionID(c)
	usageResult := result.CloneForUsageRecord(account)
	requestPayloadHash := service.HashUsageRequestPayload(payloadForHash)
	upstreamCostMultiplier := service.CloneDecimalSnapshot(account.UpstreamCostMultiplier)
	requestedPublicModel := compositeRequestedPublicModel(apiKey, requestModel)
	clonedAttempts := service.CloneUsageUpstreamAttempts(upstreamAttempts)
	recordTask := func(ctx context.Context) {
		input := service.OpenAIRecordUsageInput{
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
			RequestPayloadHash:     requestPayloadHash,
			APIKeyService:          h.apiKeyService,
			ChannelUsageFields:     channelUsageFields,
			RequestedPublicModel:   requestedPublicModel,
			UpstreamAttempts:       clonedAttempts,
		}
		var err error
		if videoBinding != nil {
			err = h.gatewayService.RecordGrokVideoCompletionUsage(ctx, input, videoBinding, requestID)
		} else {
			err = h.gatewayService.RecordUsage(ctx, &input)
		}
		if err != nil {
			logger.L().With(
				zap.String("component", "handler.openai_gateway.grok_media"),
				zap.Int64("user_id", subject.UserID),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Any("group_id", apiKey.GroupID),
				zap.String("model", requestModel),
				zap.Int64("account_id", account.ID),
			).Error("grok_media.record_usage_failed", zap.Error(err))
			reqLog.Debug("grok_media.record_usage_failed", zap.Error(err))
		}
	}
	if videoBinding != nil {
		h.submitMandatoryUsageRecordTask(c.Request.Context(), recordTask)
		return
	}
	h.submitOpenAIUsageRecordTask(c.Request.Context(), usageResult, recordTask)
}
