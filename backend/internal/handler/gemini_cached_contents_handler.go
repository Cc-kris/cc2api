package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// geminiCachedContentCreateMaxAttempts 限制创建缓存时实际发往上游的账号数。
const geminiCachedContentCreateMaxAttempts = 3

// geminiCachedContentPersistTimeout 是上游操作完成后落库的超时；落库与客户端连接脱钩。
const geminiCachedContentPersistTimeout = 15 * time.Second

const geminiCachedContentUnavailableMessage = "The account holding this cached content is temporarily unavailable"

// geminiCachedContentsPreamble 校验显式缓存管理接口的公共前置条件：gemini 分组、非 composite 分组、功能已装配。
func (h *GatewayHandler) geminiCachedContentsPreamble(c *gin.Context, component string) (*service.APIKey, middleware.AuthSubject, *zap.Logger, bool) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		googleError(c, http.StatusUnauthorized, "Invalid API key")
		return nil, middleware.AuthSubject{}, nil, false
	}
	authSubject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		googleError(c, http.StatusInternalServerError, "User context not found")
		return nil, middleware.AuthSubject{}, nil, false
	}
	if h.geminiCachedContentService == nil {
		googlePlatformError(c, http.StatusNotFound, "Explicit context caching is not enabled")
		return nil, middleware.AuthSubject{}, nil, false
	}
	if apiKey.Group == nil || apiKey.GroupID == nil || apiKey.Group.Platform == service.PlatformComposite {
		googleError(c, http.StatusBadRequest, "Explicit context caching is not supported for this API key group")
		return nil, middleware.AuthSubject{}, nil, false
	}
	if service.QuotaPlatform(c.Request.Context(), apiKey) != service.PlatformGemini {
		googleError(c, http.StatusBadRequest, "API key group platform is not gemini")
		return nil, middleware.AuthSubject{}, nil, false
	}
	reqLog := requestLogger(
		c,
		component,
		zap.Int64("user_id", authSubject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)
	return apiKey, authSubject, reqLog, true
}

func readGeminiCachedContentBody(c *gin.Context) ([]byte, bool) {
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if maxErr, ok := extractMaxBytesError(err); ok {
			googleError(c, http.StatusRequestEntityTooLarge, buildBodyTooLargeMessage(maxErr.Limit))
			return nil, false
		}
		googleError(c, http.StatusBadRequest, requestBodyReadClientMessage(err))
		return nil, false
	}
	if len(body) == 0 {
		googleError(c, http.StatusBadRequest, "Request body is empty")
		return nil, false
	}
	return body, true
}

func (h *GatewayHandler) checkGeminiCachedContentBilling(c *gin.Context, reqLog *zap.Logger, apiKey *service.APIKey, subscription *service.UserSubscription) bool {
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("gemini.cached_content.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		googleErrorWithType(c, status, code, "", message)
		return false
	}
	return true
}

// GeminiCachedContentsCreate POST /v1beta/cachedContents
// 创建请求内一次性收取缓存 token 的输入费与整个有效期的存储费。
func (h *GatewayHandler) GeminiCachedContentsCreate(c *gin.Context) {
	apiKey, authSubject, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.create")
	if !ok {
		return
	}
	svc := h.geminiCachedContentService

	body, ok := readGeminiCachedContentBody(c)
	if !ok {
		return
	}
	req, err := service.ParseGeminiCachedContentCreateRequest(body, svc.Now(), svc.MaxTTL())
	if err != nil {
		googleError(c, http.StatusBadRequest, err.Error())
		return
	}
	modelName := req.Model
	reqLog = reqLog.With(zap.String("model", modelName))

	setOpsRequestContext(c, modelName, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(false, false)))
	pricingAt := svc.Now()

	if decision := h.checkSecurityAudit(c, reqLog, apiKey, authSubject, service.ContentModerationProtocolGemini, modelName, body); decision != nil && !decision.AllowNextStage {
		googleSecurityAuditError(c, decision)
		return
	}

	channelMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, modelName)
	reqModel := modelName
	if channelMapping.Mapped {
		modelName = channelMapping.MappedModel
	}

	subscription, _ := middleware.GetSubscriptionFromContext(c)
	geminiConcurrency := NewConcurrencyHelper(h.concurrencyHelper.concurrencyService, SSEPingFormatNone, 0)
	streamStarted := false
	userReleaseFunc, err := geminiConcurrency.AcquireUserSlotWithWait(c, authSubject.UserID, authSubject.Concurrency, false, &streamStarted)
	if err != nil {
		reqLog.Warn("gemini.cached_content.user_slot_acquire_failed", zap.Error(err))
		googleConcurrencyError(c, err, "user")
		return
	}
	userReleaseFunc = wrapReleaseOnDone(c.Request.Context(), userReleaseFunc)
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	if !h.checkGeminiCachedContentBilling(c, reqLog, apiKey, subscription) {
		return
	}

	excluded, err := h.gatewayService.GeminiExplicitCacheExclusions(c.Request.Context(), apiKey.GroupID, 0)
	if err != nil {
		reqLog.Warn("gemini.cached_content.list_accounts_failed", zap.Error(err))
		googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts support explicit context caching")
		return
	}

	c.Request = c.Request.WithContext(service.WithProfitVetoBudget(c.Request.Context()))

	// 前置估算与分段预留：所有已登记的预留均持续持有至计费落库，严禁“先释放估算预留再申请固定预留”的无覆盖空窗。
	estimatedTokens := service.EstimateGeminiCachedContentInputTokens(body)
	var reservedAmount float64
	var reservationDones []func()
	defer func() {
		for i := len(reservationDones) - 1; i >= 0; i-- {
			reservationDones[i]()
		}
	}()
	reserveUpTo := func(targetAmount float64) error {
		if targetAmount <= reservedAmount {
			return nil
		}
		chargeAmount := targetAmount - reservedAmount
		// 关闭在途预占时 Redis 不累计已预占额，直接按全额校验余额 / API Key / 订阅覆盖。
		if h.billingCacheService == nil || !h.billingCacheService.InflightReservationEnabled() {
			chargeAmount = targetAmount
		}
		done, reserveErr := h.reserveGeminiCachedContentCharge(c, apiKey, subscription, chargeAmount)
		if reserveErr != nil {
			return reserveErr
		}
		reservationDones = append(reservationDones, done)
		reservedAmount = targetAmount
		return nil
	}

	var lastUpstreamErr *service.GeminiCachedContentUpstreamError
	var ttlRejectedLimit time.Duration
	for attempts := 0; attempts < geminiCachedContentCreateMaxAttempts; {
		selection, err := h.gatewayService.SelectAccountWithLoadAwareness(c.Request.Context(), apiKey.GroupID, "", modelName, excluded, "", int64(0))
		if err != nil {
			if failoverClientGone(c) {
				return
			}
			reqLog.Info("gemini.cached_content.account_select_exhausted", zap.Error(err))
			break
		}
		account := selection.Account
		if !service.IsGeminiExplicitCacheAccount(account) {
			if selection.Acquired && selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			excluded[account.ID] = struct{}{}
			continue
		}
		ttl, ttlAllowed := req.TTLForAccount(account)
		if !ttlAllowed {
			if selection.Acquired && selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			excluded[account.ID] = struct{}{}
			ttlRejectedLimit = max(ttlRejectedLimit, account.GeminiExplicitCacheUpstreamMaxTTL())
			continue
		}
		accountReleaseFunc, ok := h.acquireGeminiCachedContentAccountSlot(c, reqLog, geminiConcurrency, selection)
		if !ok {
			return
		}
		attempts++
		setOpsSelectedAccount(c, account.ID, account.Platform)

		mappedModel := account.GetMappedModel(modelName)
		usageFields := channelMapping.ToUsageFields(reqModel, mappedModel)
		// 创建前同时校验输入 token 价与存储价均已完整定价，任一缺失直接拒绝且 0 次上游调用。
		if !h.gatewayService.CacheCreatePriced(c.Request.Context(), &service.RecordUsageInput{
			Result:             &service.ForwardResult{Model: modelName, UpstreamModel: mappedModel, CacheStorageTokenHours: 1},
			APIKey:             apiKey,
			PricingAt:          pricingAt,
			ChannelUsageFields: usageFields,
		}) {
			accountReleaseFunc()
			googlePlatformError(c, http.StatusBadRequest, fmt.Sprintf("Explicit context caching is not available for model %s: pricing is not configured", modelName))
			return
		}
		// 调用上游前先按估算输入 token + 目标 TTL 的完整预计费用（输入费 + 存储费）做三维度原子预占；
		// 任一适用维度不足直接拒绝，0 次上游调用。
		estimatedStorageTokenHours := service.GeminiCachedContentStorageTokenHours(estimatedTokens, ttl)
		estimatedAmount := h.gatewayService.QuoteUsageCost(c.Request.Context(), &service.RecordUsageInput{
			Result: &service.ForwardResult{
				Model: modelName, UpstreamModel: mappedModel,
				Usage: service.ClaudeUsage{InputTokens: int(estimatedTokens)}, CacheStorageTokenHours: estimatedStorageTokenHours,
			},
			APIKey: apiKey, User: apiKey.User, Subscription: subscription, PricingAt: pricingAt, ChannelUsageFields: usageFields,
		})
		if err := reserveUpTo(estimatedAmount); err != nil {
			accountReleaseFunc()
			reqLog.Info("gemini.cached_content.upfront_charge_rejected", zap.Float64("estimated_amount", estimatedAmount), zap.Error(err))
			writeGeminiCachedContentBillingError(c, err)
			return
		}

		upstreamModel, err := service.GeminiCachedContentUpstreamModelResource(account, mappedModel)
		if err != nil {
			accountReleaseFunc()
			reqLog.Warn("gemini.cached_content.upstream_model_invalid", zap.Int64("account_id", account.ID), zap.Error(err))
			excluded[account.ID] = struct{}{}
			continue
		}
		publicID, err := service.NewGeminiCachedContentPublicID()
		if err != nil {
			accountReleaseFunc()
			googleError(c, http.StatusInternalServerError, "Failed to allocate cached content id")
			return
		}

		upstream, err := svc.CreateUpstream(c.Request.Context(), account, req, mappedModel, publicID, ttl)
		accountReleaseFunc()
		if err != nil {
			var upErr *service.GeminiCachedContentUpstreamError
			if errors.As(err, &upErr) {
				reqLog.Info("gemini.cached_content.upstream_create_failed", zap.Int64("account_id", account.ID), zap.Int("status", upErr.StatusCode))
				if upErr.RetryableOnOtherAccount() {
					lastUpstreamErr = upErr
					excluded[account.ID] = struct{}{}
					continue
				}
				h.writeGeminiCachedContentUpstreamError(c, upErr, nil)
				return
			}
			// 上游已返回成功但响应不可用：不换号重建，能识别出资源名时删除上游缓存。
			var malformed *service.GeminiCachedContentMalformedResponseError
			if errors.As(err, &malformed) {
				reqLog.Error("gemini.cached_content.upstream_create_malformed", zap.Int64("account_id", account.ID), zap.Error(err))
				if malformed.Name != "" {
					_ = h.cleanupGeminiCachedContentUpstream(reqLog, account, malformed.Name)
				}
				googleError(c, http.StatusBadGateway, "Upstream returned an invalid cached content response")
				return
			}
			if failoverClientGone(c) {
				return
			}
			reqLog.Warn("gemini.cached_content.upstream_create_error", zap.Int64("account_id", account.ID), zap.Error(err))
			excluded[account.ID] = struct{}{}
			continue
		}

		// 上游返回真实 token 数后按同一 pricingAt 核算真实全额：若高于前置预占则原地补差（不释放已持有预留），
		// 补差失败则删除上游缓存并仅按已发生的输入 token 落账。
		tokens := upstream.TotalTokenCount
		storageTokenHours := service.GeminiCachedContentStorageTokenHours(tokens, ttl)
		amount := h.gatewayService.QuoteUsageCost(c.Request.Context(), &service.RecordUsageInput{
			Result: &service.ForwardResult{
				Model: modelName, UpstreamModel: mappedModel,
				Usage: service.ClaudeUsage{InputTokens: int(tokens)}, CacheStorageTokenHours: storageTokenHours,
			},
			APIKey: apiKey, User: apiKey.User, Subscription: subscription, PricingAt: pricingAt, ChannelUsageFields: usageFields,
		})
		if err := reserveUpTo(amount); err != nil {
			reqLog.Info("gemini.cached_content.storage_charge_rejected", zap.Float64("amount", amount), zap.Error(err))
			cleanupErr := h.cleanupGeminiCachedContentUpstream(reqLog, account, upstream.Name)
			requestID := service.GeminiCachedContentCreateUsageRequestID(publicID)
			if billErr := h.submitGeminiCachedContentUsage(c, apiKey, account, subscription, pricingAt,
				requestID, modelName, mappedModel, int(tokens), 0, usageFields, body); billErr != nil {
				compMode := h.enqueueGeminiCachedContentUsageCompensation(c, apiKey, account, subscription, pricingAt,
					requestID, modelName, mappedModel, int(tokens), 0, usageFields, body)
				reqLog.Error("gemini.cached_content.input_only_billing_failed",
					zap.Int64("api_key_id", apiKey.ID),
					zap.Int64("account_id", account.ID),
					zap.String("public_id", publicID),
					zap.String("upstream_name", upstream.Name),
					zap.String("request_id", requestID),
					zap.Int64("input_tokens", tokens),
					zap.NamedError("reserve_error", err),
					zap.Error(billErr),
					zap.NamedError("upstream_cleanup_error", cleanupErr),
					zap.String("compensation_submit_mode", compMode),
				)
				googleError(c, http.StatusServiceUnavailable, "Failed to settle input token billing for aborted cached content")
				return
			}
			writeGeminiCachedContentBillingError(c, err)
			return
		}

		expireTime := service.ClampGeminiCachedContentExpire(upstream.ExpireTime, pricingAt.Add(ttl))
		record := &service.GeminiCachedContent{
			PublicID:        publicID,
			UserID:          authSubject.UserID,
			APIKeyID:        apiKey.ID,
			GroupID:         *apiKey.GroupID,
			AccountID:       account.ID,
			UpstreamName:    upstream.Name,
			Model:           modelName,
			UpstreamModel:   upstreamModel,
			DisplayName:     req.DisplayName,
			TotalTokenCount: tokens,
			ExpireTime:      expireTime,
			ChannelUsage:    usageFields,
		}
		persistCtx, cancelPersist := geminiCachedContentPersistContext(c)
		err = svc.Save(persistCtx, record)
		cancelPersist()
		if err != nil {
			reqLog.Error("gemini.cached_content.save_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			_ = h.cleanupGeminiCachedContentUpstream(reqLog, account, record.UpstreamName)
			googleError(c, http.StatusInternalServerError, "Failed to persist cached content")
			return
		}

		requestID := service.GeminiCachedContentCreateUsageRequestID(publicID)
		if billErr := h.submitGeminiCachedContentUsage(c, apiKey, account, subscription, pricingAt,
			requestID, modelName, mappedModel, int(tokens), storageTokenHours, usageFields, body); billErr != nil {
			// 计费（含立即同步重试）仍失败时绝不返回 200 或暴露缓存名称：
			// 先删除上游缓存（立即止损并使任何残留记录不可用），再撤销本地绑定（含重试），最后返回 503。
			cleanupErr := h.cleanupGeminiCachedContentUpstream(reqLog, account, record.UpstreamName)
			forgetErr := h.forgetGeminiCachedContentWithRetry(c, reqLog, svc, record)
			reqLog.Error("gemini.cached_content.create_billing_failed",
				zap.Int64("api_key_id", apiKey.ID),
				zap.Int64("account_id", account.ID),
				zap.String("public_id", record.PublicID),
				zap.String("upstream_name", record.UpstreamName),
				zap.String("request_id", requestID),
				zap.Int64("input_tokens", tokens),
				zap.Float64("storage_token_hours", storageTokenHours),
				zap.Error(billErr),
				zap.NamedError("upstream_cleanup_error", cleanupErr),
				zap.NamedError("local_forget_error", forgetErr),
			)
			googleError(c, http.StatusServiceUnavailable, "Failed to settle billing for cached content")
			return
		}
		c.JSON(http.StatusOK, service.GeminiCachedContentView(record))
		return
	}

	if lastUpstreamErr != nil {
		h.writeGeminiCachedContentUpstreamError(c, lastUpstreamErr, nil)
		return
	}
	if ttlRejectedLimit > 0 {
		googleError(c, http.StatusBadRequest, fmt.Sprintf("ttl exceeds the maximum allowed %ds by the upstream accounts", int64(ttlRejectedLimit.Seconds())))
		return
	}
	markOpsRoutingCapacityLimited(c)
	googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts support explicit context caching")
}

// GeminiCachedContentsList GET /v1beta/cachedContents
// 只返回当前 API Key 在当前分组下仍有效的缓存，不透传上游 list（同一账号上其他租户的缓存不可见）。
func (h *GatewayHandler) GeminiCachedContentsList(c *gin.Context) {
	apiKey, _, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.list")
	if !ok {
		return
	}
	pageSize := service.GeminiCachedContentListDefaultPageSize
	if raw := strings.TrimSpace(c.Query("pageSize")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			googleError(c, http.StatusBadRequest, "pageSize must be a non-negative integer")
			return
		}
		if n > 0 {
			pageSize = min(n, service.GeminiCachedContentListMaxPageSize)
		}
	}
	beforeID := int64(0)
	if raw := strings.TrimSpace(c.Query("pageToken")); raw != "" {
		id, ok := decodeGeminiCachedContentPageToken(raw)
		if !ok {
			googleError(c, http.StatusBadRequest, "Invalid pageToken")
			return
		}
		beforeID = id
	}
	records, err := h.geminiCachedContentService.List(c.Request.Context(), apiKey.ID, *apiKey.GroupID, beforeID, pageSize+1)
	if err != nil {
		reqLog.Error("gemini.cached_content.list_failed", zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to list cached contents")
		return
	}
	resp := gin.H{}
	if len(records) > pageSize {
		records = records[:pageSize]
		resp["nextPageToken"] = encodeGeminiCachedContentPageToken(records[len(records)-1].ID)
	}
	if len(records) > 0 {
		views := make([]map[string]any, 0, len(records))
		for _, record := range records {
			views = append(views, service.GeminiCachedContentView(record))
		}
		resp["cachedContents"] = views
	}
	c.JSON(http.StatusOK, resp)
}

// GeminiCachedContentsGet GET /v1beta/cachedContents/:cacheID
func (h *GatewayHandler) GeminiCachedContentsGet(c *gin.Context) {
	apiKey, _, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.get")
	if !ok {
		return
	}
	record, ok := h.resolveGeminiCachedContentOrWrite(c, reqLog, apiKey, c.Param("cacheID"))
	if !ok {
		return
	}
	c.JSON(http.StatusOK, service.GeminiCachedContentView(record))
}

// GeminiCachedContentsPatch PATCH /v1beta/cachedContents/:cacheID
// 只允许修改有效期；延长部分在本次请求内按增量时长收取存储费，缩短不退费。
// 同一缓存的修改串行执行：上游修改、本地写回与计费都在修改意图的租约内完成，并发的修改返回 409。
// 上游结果未知或本地写回失败的修改不计费，租约过期后由恢复流程把上游有效期回滚到修改前的到期时间。
func (h *GatewayHandler) GeminiCachedContentsPatch(c *gin.Context) {
	apiKey, _, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.patch")
	if !ok {
		return
	}
	svc := h.geminiCachedContentService
	body, ok := readGeminiCachedContentBody(c)
	if !ok {
		return
	}
	record, ok := h.resolveGeminiCachedContentOrWrite(c, reqLog, apiKey, c.Param("cacheID"))
	if !ok {
		return
	}
	account, err := svc.BoundAccount(c.Request.Context(), record)
	if err != nil {
		reqLog.Error("gemini.cached_content.load_account_failed", zap.Int64("account_id", record.AccountID), zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to load cached content account")
		return
	}
	if account == nil {
		googleError(c, http.StatusServiceUnavailable, geminiCachedContentUnavailableMessage)
		return
	}
	// 统一采样一次 now 作为请求解析、预留估算、到期上限与计费定价基准，避免时间漂移导致收费高于预留。
	now := svc.Now()
	ttl, err := service.ParseGeminiCachedContentPatchRequest(body, c.Query("updateMask"), now, svc.MaxTTLForAccount(account))
	if err != nil {
		googleError(c, http.StatusBadRequest, err.Error())
		return
	}
	setOpsRequestContext(c, record.Model, false)
	pricingAt := now
	requestedExpire := now.Add(ttl)

	subscription, _ := middleware.GetSubscriptionFromContext(c)
	setOpsSelectedAccount(c, account.ID, account.Platform)

	// 先获取修改租约再做资金预留：确保同一缓存的并发第二请求稳定返回 409，不争抢资金预留槽位。
	mutation, err := svc.BeginMutation(c.Request.Context(), record)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrGeminiCachedContentNotFound):
			googleError(c, http.StatusNotFound, service.GeminiCachedContentLocalNotFoundMessage)
		case errors.Is(err, service.ErrGeminiCachedContentMutationConflict):
			reqLog.Info("gemini.cached_content.mutation_conflict", zap.Int64("account_id", account.ID), zap.Error(err))
			writeGeminiCachedContentMutationConflict(c)
		default:
			reqLog.Error("gemini.cached_content.begin_mutation_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			googleError(c, http.StatusInternalServerError, "Failed to update cached content")
		}
		return
	}
	releaseMutation := func() {
		persistCtx, cancelPersist := geminiCachedContentPersistContext(c)
		if releaseErr := svc.ReleaseMutation(persistCtx, mutation); releaseErr != nil {
			reqLog.Warn("gemini.cached_content.release_mutation_failed", zap.Error(releaseErr))
		}
		cancelPersist()
	}

	if extension := requestedExpire.Sub(mutation.Baseline()); extension > 0 {
		usage := &service.RecordUsageInput{
			Result: &service.ForwardResult{
				Model: record.Model, UpstreamModel: record.UpstreamModelID(),
				CacheStorageTokenHours: service.GeminiCachedContentStorageTokenHours(record.TotalTokenCount, extension),
			},
			APIKey: apiKey, User: apiKey.User, Subscription: subscription, PricingAt: pricingAt,
			ChannelUsageFields: record.ChannelUsage,
		}
		if !h.gatewayService.CacheStoragePriced(c.Request.Context(), usage) {
			releaseMutation()
			googlePlatformError(c, http.StatusBadRequest, fmt.Sprintf("Explicit context caching is not available for model %s: storage pricing is not configured", record.Model))
			return
		}
		if !h.checkGeminiCachedContentBilling(c, reqLog, apiKey, subscription) {
			releaseMutation()
			return
		}
		chargeDone, err := h.reserveGeminiCachedContentCharge(c, apiKey, subscription, h.gatewayService.QuoteUsageCost(c.Request.Context(), usage))
		if err != nil {
			releaseMutation()
			reqLog.Info("gemini.cached_content.storage_charge_rejected", zap.Error(err))
			writeGeminiCachedContentBillingError(c, err)
			return
		}
		defer chargeDone()
	}

	upstream, err := svc.PatchUpstream(c.Request.Context(), account, record, ttl)
	if err != nil {
		var upErr *service.GeminiCachedContentUpstreamError
		isUpstreamErr := errors.As(err, &upErr)
		// 严格区分三类结果：
		// ① 请求未发送或明确业务拒绝（400/401/403/404/422）→ 释放（或 404/NotFound 时带 token 软删）；
		// ③ 未知结果（超时、网络中断、5xx、429、2xx 但缺失/畸形 expireTime）→ 保留 mutation_token 恢复意图、不推进本地 expiry、不收费。
		if errors.Is(err, service.ErrGeminiCachedContentRequestNotSent) {
			releaseMutation()
			reqLog.Warn("gemini.cached_content.upstream_patch_not_sent", zap.Int64("account_id", account.ID), zap.Error(err))
			googleError(c, http.StatusBadGateway, "Upstream request failed")
			return
		}
		if isUpstreamErr {
			if upErr.NotFound() {
				persistCtx, cancelPersist := geminiCachedContentPersistContext(c)
				if forgetErr := svc.ForgetWithMutation(persistCtx, mutation); forgetErr != nil {
					reqLog.Warn("gemini.cached_content.forget_failed", zap.Error(forgetErr))
				}
				cancelPersist()
			} else if upErr.DefiniteClientRejection() {
				releaseMutation()
			}
			h.writeGeminiCachedContentUpstreamError(c, upErr, record)
			return
		}
		var malformed *service.GeminiCachedContentMalformedResponseError
		if errors.As(err, &malformed) {
			reqLog.Warn("gemini.cached_content.upstream_patch_malformed", zap.Int64("account_id", account.ID), zap.Error(err))
			googleError(c, http.StatusBadGateway, "Upstream returned an invalid cached content response")
			return
		}
		reqLog.Warn("gemini.cached_content.upstream_patch_error", zap.Int64("account_id", account.ID), zap.Error(err))
		googleError(c, http.StatusBadGateway, "Upstream request failed")
		return
	}
	expireTime := service.ClampGeminiCachedContentExpire(upstream.ExpireTime, requestedExpire)
	// P0-03: 上游 PATCH 确认成功后，先以确定性 request_id（绑定 mutation_token）同步完成计费落账，
	// 计费失败直接报错并保留 mutation_token 租约以便后台恢复回滚，消除“先清空 lease 后崩溃漏扣”窗口；
	// 落账成功后再 CommitMutation，即使此后崩溃重启，usage_billing_dedup 也按同一 request_id 保证幂等不重复扣费。
	if extended := expireTime.Sub(mutation.Baseline()); extended > 0 {
		if billErr := h.submitGeminiCachedContentUsage(c, apiKey, account, subscription, pricingAt,
			service.GeminiCachedContentPatchUsageRequestID(record.PublicID, mutation.Token()), record.Model, record.UpstreamModelID(), 0,
			service.GeminiCachedContentStorageTokenHours(record.TotalTokenCount, extended), record.ChannelUsage, body); billErr != nil {
			reqLog.Error("gemini.cached_content.patch_billing_failed", zap.Int64("account_id", account.ID), zap.Error(billErr))
			googleError(c, http.StatusInternalServerError, "Failed to bill cached content extension")
			return
		}
	}
	persistCtx, cancelPersist := geminiCachedContentPersistContext(c)
	err = svc.CommitMutation(persistCtx, mutation, expireTime)
	cancelPersist()
	if err != nil {
		reqLog.Error("gemini.cached_content.commit_mutation_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		if errors.Is(err, service.ErrGeminiCachedContentMutationConflict) {
			writeGeminiCachedContentMutationConflict(c)
			return
		}
		googleError(c, http.StatusInternalServerError, "Failed to persist cached content expiration")
		return
	}
	c.JSON(http.StatusOK, service.GeminiCachedContentView(record))
}

// GeminiCachedContentsDelete DELETE /v1beta/cachedContents/:cacheID
// 删除不退还已收取的存储费；通过 mutation lease 与并发 PATCH 串行化，软删携带 mutation_token 条件。
func (h *GatewayHandler) GeminiCachedContentsDelete(c *gin.Context) {
	apiKey, _, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.delete")
	if !ok {
		return
	}
	svc := h.geminiCachedContentService
	record, ok := h.resolveGeminiCachedContentOrWrite(c, reqLog, apiKey, c.Param("cacheID"))
	if !ok {
		return
	}
	mutation, err := svc.BeginMutation(c.Request.Context(), record)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrGeminiCachedContentNotFound):
			googleError(c, http.StatusNotFound, service.GeminiCachedContentLocalNotFoundMessage)
		case errors.Is(err, service.ErrGeminiCachedContentMutationConflict):
			reqLog.Info("gemini.cached_content.delete_mutation_conflict", zap.Int64("account_id", record.AccountID), zap.Error(err))
			writeGeminiCachedContentMutationConflict(c)
		default:
			reqLog.Error("gemini.cached_content.begin_delete_mutation_failed", zap.Int64("account_id", record.AccountID), zap.Error(err))
			googleError(c, http.StatusInternalServerError, "Failed to delete cached content")
		}
		return
	}
	releaseMutation := func() {
		persistCtx, cancelPersist := geminiCachedContentPersistContext(c)
		if releaseErr := svc.ReleaseMutation(persistCtx, mutation); releaseErr != nil {
			reqLog.Warn("gemini.cached_content.release_mutation_failed", zap.Error(releaseErr))
		}
		cancelPersist()
	}

	account, unsupported, err := svc.BoundAccountWithStatus(c.Request.Context(), record)
	if err != nil {
		releaseMutation()
		reqLog.Error("gemini.cached_content.load_account_failed", zap.Int64("account_id", record.AccountID), zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to load cached content account")
		return
	}
	if unsupported && !svc.MutationUpstreamMustHaveExpired(record) {
		releaseMutation()
		googleError(c, http.StatusServiceUnavailable, geminiCachedContentUnavailableMessage)
		return
	}
	if account != nil {
		setOpsSelectedAccount(c, account.ID, account.Platform)
		if err := svc.DeleteUpstream(c.Request.Context(), account, record); err != nil {
			var upErr *service.GeminiCachedContentUpstreamError
			if !errors.As(err, &upErr) {
				releaseMutation()
				reqLog.Warn("gemini.cached_content.upstream_delete_error", zap.Int64("account_id", account.ID), zap.Error(err))
				googleError(c, http.StatusBadGateway, "Upstream request failed")
				return
			}
			if !upErr.NotFound() {
				releaseMutation()
				h.writeGeminiCachedContentUpstreamError(c, upErr, record)
				return
			}
		}
	}
	persistCtx, cancelPersist := geminiCachedContentPersistContext(c)
	err = svc.ForgetWithMutation(persistCtx, mutation)
	cancelPersist()
	if err != nil {
		if errors.Is(err, service.ErrGeminiCachedContentMutationConflict) {
			writeGeminiCachedContentMutationConflict(c)
			return
		}
		reqLog.Error("gemini.cached_content.forget_failed", zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to delete cached content")
		return
	}
	c.JSON(http.StatusOK, gin.H{})
}

func (h *GatewayHandler) resolveGeminiCachedContentOrWrite(c *gin.Context, reqLog *zap.Logger, apiKey *service.APIKey, cacheID string) (*service.GeminiCachedContent, bool) {
	record, err := h.geminiCachedContentService.Resolve(c.Request.Context(), apiKey.ID, apiKey.GroupID, cacheID)
	if err != nil {
		if errors.Is(err, service.ErrGeminiCachedContentNotFound) {
			googleError(c, http.StatusNotFound, service.GeminiCachedContentLocalNotFoundMessage)
			return nil, false
		}
		reqLog.Error("gemini.cached_content.lookup_failed", zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to load cached content")
		return nil, false
	}
	return record, true
}

// resolveGeminiCachedContentBinding 处理 generateContent / countTokens 请求对显式缓存的引用：
// 校验归属与模型后把引用改写为上游资源名，返回绑定记录；请求未引用缓存时返回 nil。
// 返回 false 表示已写出错误响应。
func (h *GatewayHandler) resolveGeminiCachedContentBinding(c *gin.Context, reqLog *zap.Logger, apiKey *service.APIKey, modelName string, body []byte) (*service.GeminiCachedContent, []byte, bool) {
	ref, err := service.FindGeminiCachedContentReference(body)
	if err != nil {
		googleError(c, http.StatusBadRequest, err.Error())
		return nil, nil, false
	}
	if ref == nil {
		return nil, body, true
	}
	if middleware.HasForcePlatform(c) || h.geminiCachedContentService == nil ||
		apiKey.Group == nil || apiKey.Group.Platform == service.PlatformComposite {
		googleError(c, http.StatusBadRequest, "cachedContent is not supported on this route")
		return nil, nil, false
	}
	record, err := h.geminiCachedContentService.Resolve(c.Request.Context(), apiKey.ID, apiKey.GroupID, ref.Name)
	if err != nil {
		if errors.Is(err, service.ErrGeminiCachedContentNotFound) {
			googleError(c, http.StatusNotFound, service.GeminiCachedContentLocalNotFoundMessage)
			return nil, nil, false
		}
		reqLog.Error("gemini.cached_content.lookup_failed", zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to load cached content")
		return nil, nil, false
	}
	if record.Model != modelName {
		googleError(c, http.StatusBadRequest, fmt.Sprintf(
			"Model used by GenerateContent request (models/%s) and CachedContent (models/%s) has to be the same.", modelName, record.Model))
		return nil, nil, false
	}
	rewritten, err := service.RewriteGeminiCachedContentReference(body, ref, record.UpstreamName)
	if err != nil {
		googleError(c, http.StatusBadRequest, "Invalid cachedContent reference")
		return nil, nil, false
	}
	return record, rewritten, true
}

// acquireGeminiCachedContentAccountSlot 获取选中账号的并发槽（含等待计划）；返回 false 表示已写出错误响应。
func (h *GatewayHandler) acquireGeminiCachedContentAccountSlot(c *gin.Context, reqLog *zap.Logger, helper *ConcurrencyHelper, selection *service.AccountSelectionResult) (func(), bool) {
	if selection.Acquired {
		release := selection.ReleaseFunc
		if release == nil {
			release = func() {}
		}
		return wrapReleaseOnDone(c.Request.Context(), release), true
	}
	account := selection.Account
	if selection.WaitPlan == nil {
		markOpsRoutingCapacityLimited(c)
		googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts")
		return nil, false
	}
	canWait, err := helper.IncrementAccountWaitCount(c.Request.Context(), account.ID, selection.WaitPlan.MaxWaiting)
	if err != nil {
		reqLog.Warn("gemini.cached_content.account_wait_counter_increment_failed", zap.Int64("account_id", account.ID), zap.Error(err))
	} else if !canWait {
		googleError(c, http.StatusTooManyRequests, "Too many pending requests, please retry later")
		return nil, false
	}
	streamStarted := false
	release, acquireErr := helper.AcquireAccountSlotWithWaitTimeout(c, account.ID, selection.WaitPlan.MaxConcurrency, selection.WaitPlan.Timeout, false, &streamStarted)
	if err == nil {
		helper.DecrementAccountWaitCount(c.Request.Context(), account.ID)
	}
	if acquireErr != nil {
		reqLog.Warn("gemini.cached_content.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(acquireErr))
		googleConcurrencyError(c, acquireErr, "account")
		return nil, false
	}
	if release == nil {
		release = func() {}
	}
	return wrapReleaseOnDone(c.Request.Context(), release), true
}

// buildGeminiCachedContentUsageInput 在请求 goroutine 内构造与 gin.Context 脱钩的计费输入。
func (h *GatewayHandler) buildGeminiCachedContentUsageInput(
	c *gin.Context,
	apiKey *service.APIKey,
	account *service.Account,
	subscription *service.UserSubscription,
	pricingAt time.Time,
	requestID string,
	model string,
	upstreamModel string,
	inputTokens int,
	storageTokenHours float64,
	usageFields service.ChannelUsageFields,
	payload []byte,
) *service.RecordUsageInput {
	if upstreamModel == model {
		upstreamModel = ""
	}
	return &service.RecordUsageInput{
		Result: &service.ForwardResult{
			RequestID:              requestID,
			Model:                  model,
			UpstreamModel:          upstreamModel,
			Usage:                  service.ClaudeUsage{InputTokens: inputTokens},
			CacheStorageTokenHours: storageTokenHours,
		},
		APIKey:                 apiKey,
		User:                   apiKey.User,
		Account:                account,
		UpstreamCostMultiplier: service.CloneDecimalSnapshot(account.UpstreamCostMultiplier),
		Subscription:           subscription,
		PricingAt:              pricingAt,
		InboundEndpoint:        GetInboundEndpoint(c),
		UpstreamEndpoint:       GetUpstreamEndpoint(c, account.Platform),
		UserAgent:              c.GetHeader("User-Agent"),
		IPAddress:              middleware.SecurityClientIP(c),
		RequestPayloadHash:     service.HashUsageRequestPayload(payload),
		APIKeyService:          h.apiKeyService,
		QuotaPlatform:          service.QuotaPlatform(c.Request.Context(), apiKey),
		ChannelUsageFields:     usageFields,
	}
}

// submitGeminiCachedContentUsage 同步记录缓存创建 / 延长的计费：inputTokens 按输入价计，
// storageTokenHours 按计费模型的存储单价计；requestID 是带固定前缀的费用行标识（见 GeminiCachedContentUsageRequestIDPrefix）。
// 首次落账失败立即同步重试一次；重试仍失败时返回错误供调用方中止提交或执行回滚补偿。
func (h *GatewayHandler) submitGeminiCachedContentUsage(
	c *gin.Context,
	apiKey *service.APIKey,
	account *service.Account,
	subscription *service.UserSubscription,
	pricingAt time.Time,
	requestID string,
	model string,
	upstreamModel string,
	inputTokens int,
	storageTokenHours float64,
	usageFields service.ChannelUsageFields,
	payload []byte,
) (finalErr error) {
	if inputTokens <= 0 && storageTokenHours <= 0 {
		return nil
	}
	input := h.buildGeminiCachedContentUsageInput(c, apiKey, account, subscription, pricingAt,
		requestID, model, upstreamModel, inputTokens, storageTokenHours, usageFields, payload)
	// 显式缓存创建/续期是确定性付费控制面操作：同步落账并接管全部在途预留引用；
	// 首次落账失败时立即同步重试一次并保留结构化错误日志可观测性，绝不因异步队列满或进程退出静默丢账。
	task, abandon := wrapUsageRecordTaskInflight(c.Request.Context(), func(ctx context.Context) {
		if err := h.gatewayService.RecordUsage(ctx, input); err != nil {
			logger.L().With(
				zap.String("component", "handler.gemini_v1beta.cached_contents"),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Int64("account_id", account.ID),
				zap.String("request_id", input.Result.RequestID),
				zap.Error(err),
			).Warn("gemini.cached_content.record_usage_retry_sync")
			retryCtx, retryCancel := context.WithTimeout(context.Background(), geminiCachedContentPersistTimeout)
			retryErr := h.gatewayService.RecordUsage(retryCtx, input)
			retryCancel()
			if retryErr != nil {
				finalErr = retryErr
				logger.L().With(
					zap.String("component", "handler.gemini_v1beta.cached_contents"),
					zap.Int64("api_key_id", apiKey.ID),
					zap.Int64("account_id", account.ID),
					zap.String("request_id", input.Result.RequestID),
				).Error("gemini.cached_content.record_usage_failed", zap.Error(retryErr))
			}
		}
	})
	billingCtx, billingCancel := geminiCachedContentPersistContext(c)
	defer billingCancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			abandon()
			finalErr = fmt.Errorf("record usage panic: %v", recovered)
			logger.L().With(
				zap.String("component", "handler.gemini_v1beta.cached_contents"),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Int64("account_id", account.ID),
				zap.String("request_id", input.Result.RequestID),
				zap.Any("panic", recovered),
			).Error("gemini.cached_content.record_usage_panic_recovered")
		}
	}()
	task(billingCtx)
	return finalErr
}

// enqueueGeminiCachedContentUsageCompensation 在补差中止且输入费同步落账失败后，
// 向使用量工作池投递同确定性 request_id 的幂等异步补偿任务（延续在途预留引用直至补偿完成）。
func (h *GatewayHandler) enqueueGeminiCachedContentUsageCompensation(
	c *gin.Context,
	apiKey *service.APIKey,
	account *service.Account,
	subscription *service.UserSubscription,
	pricingAt time.Time,
	requestID string,
	model string,
	upstreamModel string,
	inputTokens int,
	storageTokenHours float64,
	usageFields service.ChannelUsageFields,
	payload []byte,
) string {
	if (inputTokens <= 0 && storageTokenHours <= 0) || h.usageRecordWorkerPool == nil {
		return "unavailable"
	}
	input := h.buildGeminiCachedContentUsageInput(c, apiKey, account, subscription, pricingAt,
		requestID, model, upstreamModel, inputTokens, storageTokenHours, usageFields, payload)
	task, abandon := wrapUsageRecordTaskInflight(c.Request.Context(), func(ctx context.Context) {
		if err := h.gatewayService.RecordUsage(ctx, input); err != nil {
			logger.L().With(
				zap.String("component", "handler.gemini_v1beta.cached_contents"),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Int64("account_id", account.ID),
				zap.String("request_id", requestID),
				zap.Error(err),
			).Error("gemini.cached_content.record_usage_compensation_failed")
		}
	})
	mode := h.usageRecordWorkerPool.Submit(task)
	if mode.Dropped() {
		abandon()
	}
	return string(mode)
}

// forgetGeminiCachedContentWithRetry 撤销本地缓存绑定（软删），首次失败立即同步重试一次；
// 若仍失败且存在工作池则投递幂等软删补偿任务，避免残留未计费绑定。
func (h *GatewayHandler) forgetGeminiCachedContentWithRetry(
	c *gin.Context,
	reqLog *zap.Logger,
	svc *service.GeminiCachedContentService,
	record *service.GeminiCachedContent,
) error {
	ctx, cancel := geminiCachedContentPersistContext(c)
	err := svc.Forget(ctx, record)
	cancel()
	if err == nil {
		return nil
	}
	retryCtx, retryCancel := context.WithTimeout(context.Background(), geminiCachedContentPersistTimeout)
	retryErr := svc.Forget(retryCtx, record)
	retryCancel()
	if retryErr == nil {
		return nil
	}
	if h.usageRecordWorkerPool != nil {
		recCopy := *record
		mode := h.usageRecordWorkerPool.Submit(func(bgCtx context.Context) {
			if bgErr := svc.Forget(bgCtx, &recCopy); bgErr != nil {
				logger.L().With(
					zap.String("component", "handler.gemini_v1beta.cached_contents"),
					zap.Int64("record_id", recCopy.ID),
					zap.String("public_id", recCopy.PublicID),
					zap.Error(bgErr),
				).Error("gemini.cached_content.async_forget_failed")
			}
		})
		reqLog.Warn("gemini.cached_content.forget_compensation_submitted",
			zap.Int64("record_id", record.ID),
			zap.String("public_id", record.PublicID),
			zap.String("submit_mode", string(mode)),
		)
	}
	return retryErr
}

// geminiCachedContentPersistContext 返回与客户端连接脱钩的落库 context：上游操作已生效时，客户端断开不应让本地记录缺失。
func geminiCachedContentPersistContext(c *gin.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(c.Request.Context()), geminiCachedContentPersistTimeout)
}

// cleanupGeminiCachedContentUpstream 尽力删除已在上游创建、但网关不会登记或需要回滚的缓存，避免其持续产生存储费。
func (h *GatewayHandler) cleanupGeminiCachedContentUpstream(reqLog *zap.Logger, account *service.Account, upstreamName string) error {
	ctx, cancel := context.WithTimeout(context.Background(), geminiCachedContentPersistTimeout)
	defer cancel()
	if err := h.geminiCachedContentService.DeleteUpstream(ctx, account, &service.GeminiCachedContent{UpstreamName: upstreamName}); err != nil {
		reqLog.Error("gemini.cached_content.orphan_cleanup_failed", zap.Int64("account_id", account.ID), zap.String("upstream_name", upstreamName), zap.Error(err))
		return err
	}
	return nil
}

// reserveGeminiCachedContentCharge 校验余额 / 订阅额度 / API Key 额度足以支付确定金额 amount（倍率后），
// 并按该金额在用户、订阅、API Key 维度登记在途预留（不受预留上限封顶，见 ReserveFixedCharge）。
// 返回的 done 须在 handler 结束时调用；预留随计费任务交接，落库后释放。
func (h *GatewayHandler) reserveGeminiCachedContentCharge(c *gin.Context, apiKey *service.APIKey, subscription *service.UserSubscription, amount float64) (func(), error) {
	ctx := c.Request.Context()
	res, err := h.billingCacheService.ReserveFixedCharge(ctx, apiKey.User, apiKey, apiKey.Group, subscription, amount)
	if err != nil {
		return inflightNoop, err
	}
	if res == nil {
		return inflightNoop, nil
	}
	c.Request = c.Request.WithContext(service.WithInflightReservation(ctx, res))
	return res.HandlerDone, nil
}

// writeGeminiCachedContentMutationConflict 回写同一缓存的修改冲突（Google 并发冲突语义 ABORTED），客户端可稍后重试。
func writeGeminiCachedContentMutationConflict(c *gin.Context) {
	c.JSON(http.StatusConflict, gin.H{
		"error": gin.H{
			"code":    http.StatusConflict,
			"message": "Another update to this cached content is in progress, please retry later",
			"status":  "ABORTED",
		},
	})
}

func writeGeminiCachedContentBillingError(c *gin.Context, err error) {
	status, code, message, retryAfter := billingErrorDetails(err)
	if retryAfter > 0 {
		c.Header("Retry-After", strconv.Itoa(retryAfter))
	}
	googleErrorWithType(c, status, code, "", message)
}

// writeGeminiCachedContentUpstreamError 回写上游错误：
//   - 缓存不存在统一返回标准 403（各上游形态不同且可能含上游资源 ID）；
//   - 账号凭据或权限类错误（401/403）优先统一映射 502（不被通用错误透传规则覆盖）；
//   - 官方账号 429/5xx 统一脱敏映射（不泄露上游原始正文）；
//   - 自定义上游网关（UpstreamGateway）429/5xx 原样透传（支持非 JSON 正文），透传前过滤/脱敏 upstream_name。
func (h *GatewayHandler) writeGeminiCachedContentUpstreamError(c *gin.Context, upErr *service.GeminiCachedContentUpstreamError, record *service.GeminiCachedContent) {
	status := upErr.StatusCode
	body := upErr.Body
	if record != nil && record.UpstreamName != "" {
		body = service.SanitizeGeminiCachedContentErrorBody(body, record.UpstreamName, record.PublicName())
	}
	message := strings.TrimSpace(extractGoogleErrorMessage(body))
	service.SetOpsUpstreamError(c, status, message, "")
	if upErr.NotFound() {
		service.MarkOpsRequestScopedError(c, "permission_error")
		c.Data(http.StatusForbidden, "application/json", []byte(service.GeminiCachedContentNotFoundResponse))
		return
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		googleError(c, http.StatusBadGateway, "Upstream account rejected the cached content request")
		return
	}
	if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		if !upErr.UpstreamGateway {
			mappedStatus, mappedMessage := mapGeminiUpstreamError(status)
			googleError(c, mappedStatus, mappedMessage)
			return
		}
		writeRawBoundUpstreamError(c, status, upErr.ContentType, body, message)
		return
	}
	if len(body) == 0 || !json.Valid(body) {
		if message == "" {
			message = http.StatusText(status)
		}
		googleError(c, status, message)
		return
	}
	c.Data(status, "application/json", body)
}

func writeRawBoundUpstreamError(c *gin.Context, status int, contentType string, body []byte, fallbackMsg string) {
	if len(body) == 0 {
		if fallbackMsg == "" {
			fallbackMsg = http.StatusText(status)
		}
		googleError(c, status, fallbackMsg)
		return
	}
	ct := strings.TrimSpace(contentType)
	if ct == "" {
		if json.Valid(body) {
			ct = "application/json"
		} else {
			ct = "text/plain; charset=utf-8"
		}
	}
	c.Data(status, ct, body)
}

func extractGoogleErrorMessage(body []byte) string {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return ""
	}
	return envelope.Error.Message
}

func encodeGeminiCachedContentPageToken(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

func decodeGeminiCachedContentPageToken(raw string) (int64, bool) {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, false
	}
	id, err := strconv.ParseInt(string(decoded), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// mergeAccountIDSets 返回两个账号 ID 集合的并集（不修改入参）。
func mergeAccountIDSets(a, b map[int64]struct{}) map[int64]struct{} {
	out := make(map[int64]struct{}, len(a)+len(b))
	for id := range a {
		out[id] = struct{}{}
	}
	for id := range b {
		out[id] = struct{}{}
	}
	return out
}

// handleGeminiCachedContentFailoverExhausted 处理绑定缓存的请求在持有账号上重试耗尽：没有其他账号可换。
//   - 自定义上游网关账号（BoundUpstreamPassthrough）：429/5xx 原样回写（支持非 JSON），回写前脱敏 upstream_name；
//   - 官方账号 401/403 凭据错误：优先直接映射 502（不被通用透传规则覆盖）；
//   - 官方账号 429/5xx：统一脱敏映射（不泄露原始上游错误正文）。
func (h *GatewayHandler) handleGeminiCachedContentFailoverExhausted(c *gin.Context, failoverErr *service.UpstreamFailoverError, binding *service.GeminiCachedContent) {
	if failoverErr == nil {
		googleError(c, http.StatusBadGateway, "Upstream request failed")
		return
	}
	statusCode := failoverErr.StatusCode
	body := failoverErr.ResponseBody
	if binding != nil && binding.UpstreamName != "" {
		body = service.SanitizeGeminiCachedContentErrorBody(body, binding.UpstreamName, binding.PublicName())
	}
	upstreamMsg := service.ExtractUpstreamErrorMessage(body)
	service.SetOpsUpstreamError(c, statusCode, upstreamMsg, "")
	if failoverErr.BoundUpstreamPassthrough {
		contentType := ""
		if failoverErr.ResponseHeaders != nil {
			contentType = failoverErr.ResponseHeaders.Get("Content-Type")
		}
		writeRawBoundUpstreamError(c, statusCode, contentType, body, upstreamMsg)
		return
	}
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		mappedStatus, mappedMessage := mapGeminiUpstreamError(statusCode)
		googleError(c, mappedStatus, mappedMessage)
		return
	}
	if statusCode == http.StatusTooManyRequests || statusCode >= http.StatusInternalServerError {
		mappedStatus, mappedMessage := mapGeminiUpstreamError(statusCode)
		googleError(c, mappedStatus, mappedMessage)
		return
	}
	sanitizedErr := *failoverErr
	sanitizedErr.ResponseBody = body
	h.handleGeminiFailoverExhausted(c, &sanitizedErr)
}
