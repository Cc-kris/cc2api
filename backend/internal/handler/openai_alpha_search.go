package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// AlphaSearch forwards the standalone Codex search protocol, not a Responses subpath.
func (h *OpenAIGatewayHandler) AlphaSearch(c *gin.Context) {
	streamStarted := false
	defer h.recoverResponsesPanic(c, &streamStarted)
	setOpenAIClientTransportHTTP(c)
	started := time.Now()
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil || apiKey.User == nil {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	if apiKey.GroupID == nil || apiKey.Group == nil || apiKey.Group.Platform != service.PlatformOpenAI {
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Codex alpha search is only available for OpenAI groups")
		return
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(c, "handler.openai_gateway.alpha_search", zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", apiKey.ID), zap.Any("group_id", apiKey.GroupID))
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if maxErr, limited := extractMaxBytesError(err); limited {
			h.errorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", buildBodyTooLargeMessage(maxErr.Limit))
			return
		}
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to read request body")
		return
	}
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		logRequestBodyParseFailure(reqLog, body, nil)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Expected a JSON object")
		return
	}
	modelField := gjson.GetBytes(body, "model")
	model := strings.TrimSpace(modelField.String())
	if modelField.Type != gjson.String || model == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	setOpsRequestContext(c, model, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeSync))
	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIAlphaSearch, model, body); decision != nil && !decision.AllowNextStage {
		h.openAISecurityAuditError(c, decision)
		return
	}
	mapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, model)
	selectionModel := resolveChannelMappedAccountSelectionModel(model, mapping, true)
	forwardBody := body
	if mapping.Mapped {
		forwardBody = h.gatewayService.ReplaceModelInBody(body, mapping.MappedModel)
	}
	service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(started).Milliseconds())
	userRelease, ok := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, false, &streamStarted, reqLog)
	if !ok {
		return
	}
	if userRelease != nil {
		defer userRelease()
	}
	subscription, _ := middleware.GetSubscriptionFromContext(c)
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.PlatformOpenAI); err != nil {
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}
	// Admission and usage share the same quote even when retrying another account.
	quote, err := h.gatewayService.QuoteAlphaSearch(c.Request.Context(), apiKey, subject.UserID)
	if err != nil {
		h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "Search billing is unavailable")
		return
	}
	done, err := reserveInflightFixedCharge(c, h.billingCacheService, apiKey, subscription, quote.Charge())
	if err != nil {
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}
	defer done()

	ctx := c.Request.Context()
	excluded := make(map[int64]struct{})
	var lastFailover *service.UpstreamFailoverError
	var oauth429State service.OpenAIOAuth429FailoverState
	maxSwitches := effectiveMaxAccountSwitches(ctx, h.cfg, h.maxAccountSwitches)
	routingStart := time.Now()
	for switches := 0; ; switches++ {
		if clientDisconnectedBeforeCommit(c) {
			return
		}
		selection, err := h.gatewayService.SelectAlphaSearchAccount(ctx, apiKey.GroupID, selectionModel, excluded)
		if err != nil || selection == nil || selection.Account == nil {
			if clientDisconnectedBeforeCommit(c) {
				reqLog.Info("openai_alpha_search.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			if lastFailover != nil {
				h.handleFailoverExhausted(c, lastFailover, false)
				return
			}
			markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No eligible OpenAI search accounts")
			return
		}
		account := selection.Account
		setOpsSelectedAccount(c, account.ID, account.Platform)
		accountRelease, acquired := h.acquireResponsesAccountSlot(c, apiKey.GroupID, "", selection, false, &streamStarted, reqLog)
		if !acquired {
			return
		}
		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		attemptStarted := time.Now()
		result, err := func() (*service.OpenAIForwardResult, error) {
			if accountRelease != nil {
				defer accountRelease()
			}
			return h.gatewayService.ForwardAlphaSearch(ctx, c, account, forwardBody)
		}()
		service.SetOpsLatencyMs(c, service.OpsResponseLatencyMsKey, time.Since(attemptStarted).Milliseconds())
		if err == nil && result != nil {
			if result.SucceededForScheduling() {
				h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleReportModel(account, selectionModel, result), true, nil)
			}
		} else if !service.ShouldSkipOpenAISchedulerFailureReport(err) {
			h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleReportModel(account, selectionModel, result), false, nil, err)
		}
		if err == nil && result != nil {
			upstreamEndpoint := result.UpstreamEndpoint
			if upstreamEndpoint == "" {
				upstreamEndpoint = EndpointAlphaSearch
				if account.Type == service.AccountTypeOAuth {
					upstreamEndpoint = "/backend-api/codex/alpha/search"
				}
			}
			input := &service.OpenAIRecordUsageInput{
				Result: result, APIKey: apiKey, User: apiKey.User, Account: account, Subscription: subscription,
				InboundEndpoint: GetInboundEndpoint(c), UpstreamEndpoint: upstreamEndpoint,
				UserAgent: c.GetHeader("User-Agent"), IPAddress: middleware.SecurityClientIP(c),
				SessionID: service.ExtractClientSessionID(c), RequestPayloadHash: service.HashUsageRequestPayload(body),
				APIKeyService: h.apiKeyService, ChannelUsageFields: mapping.ToUsageFields(model, result.UpstreamModel),
				RequestedPublicModel: compositeRequestedPublicModel(apiKey, model),
				AlphaSearchQuote:     quote,
			}
			h.submitMandatoryUsageRecordTask(ctx, func(billingCtx context.Context) {
				if err := h.gatewayService.RecordUsage(billingCtx, input); err != nil {
					reqLog.Error("openai_alpha_search.record_usage_failed", zap.Int64("account_id", account.ID), zap.Error(err))
				}
			})
			return
		}
		if service.IsResponseCommitted(c) {
			return
		}
		if clientDisconnectedBeforeCommit(c) {
			reqLog.Info("openai_alpha_search.forward_aborted_client_disconnected", zap.Int64("account_id", account.ID), zap.Error(err))
			return
		}
		var failure *service.UpstreamFailoverError
		if !errors.As(err, &failure) {
			h.errorResponse(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
			return
		}
		if switches >= maxSwitches || h.gatewayService.ShouldStopOpenAIOAuth429Failover(account, failure.StatusCode, switches+1, &oauth429State) {
			h.handleFailoverExhausted(c, failure, false)
			return
		}
		h.gatewayService.RecordOpenAIAccountSwitch()
		excluded[account.ID] = struct{}{}
		lastFailover = failure
	}
}
