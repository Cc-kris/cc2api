package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/gemini"
	"github.com/Wei-Shaw/sub2api/internal/pkg/googleapi"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
	"github.com/google/uuid"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// geminiCLITmpDirRegex 用于从 Gemini CLI 请求体中提取 tmp 目录的哈希值
// 匹配格式: /Users/xxx/.gemini/tmp/[64位十六进制哈希]
var geminiCLITmpDirRegex = regexp.MustCompile(`/\.gemini/tmp/([A-Fa-f0-9]{64})`)

func rejectSystemOneOnlyGoogle(c *gin.Context, apiKey *service.APIKey) bool {
	return rejectSystemOneOnlyPlatform(c, apiKey, func(c *gin.Context, status int, _ string, message string) {
		googleError(c, status, message)
	})
}

// Native Gemini requests carry the public model in the URL, not the JSON
// body. Pin the decision before account selection, without changing the key.
func (h *GatewayHandler) resolveCompositeGemini(c *gin.Context, key *service.APIKey, model string) (string, bool) {
	ctx, err := h.ResolveCompositeRoute(c.Request.Context(), key, model, service.CompositeRouteEndpointGemini)
	if err != nil {
		googleCompositeRoutingError(c, err)
		return "", false
	}
	platform, _ := service.ResolvedTargetPlatformFromContext(ctx)
	upstream, _ := service.ResolvedUpstreamModelFromContext(ctx)
	if platform == service.PlatformTypeSafe {
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		googleError(c, http.StatusNotFound, systemOneOnlyPlatformMessage)
		return "", false
	}
	if !service.IsCompositeAntigravityGemini(platform, upstream) {
		googleError(c, http.StatusBadRequest, "Composite route does not support Gemini models")
		return "", false
	}
	c.Request = c.Request.WithContext(ctx)
	return upstream, true
}

// GeminiV1BetaListModels proxies:
// GET /v1beta/models
func (h *GatewayHandler) GeminiV1BetaListModels(c *gin.Context) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		googleError(c, http.StatusUnauthorized, "Invalid API key")
		return
	}
	if rejectSystemOneOnlyGoogle(c, apiKey) {
		return
	}
	// 检查平台：优先使用强制平台（/antigravity 路由），否则要求 gemini 分组
	forcePlatform, hasForcePlatform := middleware.GetForcePlatformFromContext(c)
	if !hasForcePlatform && apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite {
		if apiKey.GroupID == nil || *apiKey.GroupID <= 0 || *apiKey.GroupID != apiKey.Group.ID {
			googleError(c, http.StatusInternalServerError, "Composite group is not configured")
			return
		}
		aliases, err := h.gatewayService.CompositeGeminiModels(c.Request.Context(), *apiKey.GroupID)
		if err != nil {
			googleCompositeRoutingError(c, err)
			return
		}
		models := make([]antigravity.GeminiModel, 0, len(aliases))
		for _, alias := range aliases {
			models = append(models, antigravity.FallbackGeminiModel(alias))
		}
		c.JSON(http.StatusOK, antigravity.GeminiModelsListResponse{Models: models})
		return
	}
	if !hasForcePlatform && (apiKey.Group == nil || apiKey.Group.Platform != service.PlatformGemini) {
		googleError(c, http.StatusBadRequest, "API key group platform is not gemini")
		return
	}

	platform := service.PlatformGemini
	if hasForcePlatform && strings.TrimSpace(forcePlatform) != "" {
		platform = forcePlatform
	}
	visibility := h.geminiModelVisibility(c, apiKey, platform)
	// A custom list replaces the native catalog, but forced Antigravity keeps its own catalog.
	if forcePlatform != service.PlatformAntigravity && apiKey.Group != nil && apiKey.Group.CustomModelsListEnabled() {
		c.JSON(http.StatusOK, geminiCustomModelsList(apiKey.Group.ModelsListConfig.Models, visibility))
		return
	}
	if visibility.configured && !visibility.hasWildcard() {
		c.JSON(http.StatusOK, visibility.finiteList())
		return
	}

	// 强制 antigravity 模式也必须遵守当前分组的模型范围。
	if forcePlatform == service.PlatformAntigravity {
		writeVisibleGeminiFallback(c, visibility, antigravity.FallbackGeminiModelsList())
		return
	}

	account, err := h.geminiCompatService.SelectAccountForModelsEndpoints(c.Request.Context(), apiKey.GroupID)
	if err != nil {
		// 没有 gemini 账户，检查是否有 antigravity 账户可用
		hasAntigravity, _ := h.geminiCompatService.HasAntigravityAccounts(c.Request.Context(), apiKey.GroupID)
		if hasAntigravity {
			// antigravity 账户使用静态模型列表
			writeVisibleGeminiFallback(c, visibility, gemini.FallbackModelsList())
			return
		}
		markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
		googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts: "+err.Error())
		return
	}

	res, err := h.geminiCompatService.ForwardListModels(c.Request.Context(), account)
	if err != nil {
		googleError(c, http.StatusBadGateway, err.Error())
		return
	}
	agModelIDs, err := h.geminiCompatService.AntigravityGeminiModelIDs(c.Request.Context(), apiKey.GroupID, true)
	if err != nil {
		googleError(c, http.StatusServiceUnavailable, "Unable to list Antigravity models")
		return
	}
	if shouldFallbackGeminiModels(res) {
		fallback := gemini.FallbackModelsList()
		fallback.Models = appendGeminiFallbackMappings(fallback.Models, agModelIDs)
		writeVisibleGeminiFallback(c, visibility, fallback)
		return
	}
	if res.StatusCode == http.StatusOK && len(agModelIDs) > 0 {
		if merged, ok := appendGeminiMappedModels(res.Body, agModelIDs); ok {
			res.Body = merged
		}
	}
	writeVisibleGeminiUpstream(c, visibility, res)
}

func appendGeminiFallbackMappings(models []gemini.Model, ids []string) []gemini.Model {
	seen := make(map[string]bool, len(models))
	for _, model := range models {
		seen[model.Name] = true
	}
	for _, id := range ids {
		name := strings.TrimPrefix(id, "models/")
		if name == "" || seen["models/"+name] {
			continue
		}
		models = append(models, gemini.FallbackModel(name))
		seen["models/"+name] = true
	}
	return models
}

// appendGeminiMappedModels adds only missing mapped models and preserves the
// native envelope, including pagination tokens and existing model metadata.
func appendGeminiMappedModels(body []byte, ids []string) ([]byte, bool) {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil || envelope == nil {
		return body, false
	}
	var models []json.RawMessage
	if json.Unmarshal(envelope["models"], &models) != nil {
		return body, false
	}
	seen := make(map[string]bool, len(models))
	for _, raw := range models {
		var item struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &item) != nil {
			return body, false
		}
		seen[item.Name] = true
	}
	for _, id := range ids {
		name := strings.TrimPrefix(id, "models/")
		full := "models/" + name
		if name == "" || seen[full] {
			continue
		}
		encoded, err := json.Marshal(gemini.FallbackModel(name))
		if err != nil {
			return body, false
		}
		models = append(models, encoded)
		seen[full] = true
	}
	envelope["models"], _ = json.Marshal(models)
	merged, err := json.Marshal(envelope)
	return merged, err == nil
}

// GeminiV1BetaGetModel proxies:
// GET /v1beta/models/{model}
func (h *GatewayHandler) GeminiV1BetaGetModel(c *gin.Context) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		googleError(c, http.StatusUnauthorized, "Invalid API key")
		return
	}
	if rejectSystemOneOnlyGoogle(c, apiKey) {
		return
	}
	// 检查平台：优先使用强制平台（/antigravity 路由），否则要求 gemini 分组
	forcePlatform, hasForcePlatform := middleware.GetForcePlatformFromContext(c)
	composite := !hasForcePlatform && apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite
	if !hasForcePlatform && !composite && (apiKey.Group == nil || apiKey.Group.Platform != service.PlatformGemini) {
		googleError(c, http.StatusBadRequest, "API key group platform is not gemini")
		return
	}

	modelName := strings.TrimSpace(c.Param("model"))
	if modelName == "" {
		googleError(c, http.StatusBadRequest, "Missing model in URL")
		return
	}
	// 模型名会被拼进上游 URL 的 path，先在入口校验片段合规性，
	// 见 service/upstream_path_guard.go。
	if !service.IsSafeGeminiModelPathSegment(modelName) {
		googleError(c, http.StatusBadRequest, "Invalid model in URL")
		return
	}

	if composite {
		if upstream, ok := h.resolveCompositeGemini(c, apiKey, modelName); ok {
			c.JSON(http.StatusOK, antigravity.FallbackGeminiModel(upstream))
		}
		return
	}

	platform := service.PlatformGemini
	if hasForcePlatform && strings.TrimSpace(forcePlatform) != "" {
		platform = forcePlatform
	}
	visibility := h.geminiModelVisibility(c, apiKey, platform)
	if !visibility.allows(modelName) {
		googleError(c, http.StatusNotFound, "Model is not available in this group")
		return
	}
	// V06-R75: with a custom native list, the single model comes from that same
	// final list. Forced Antigravity keeps its own catalog.
	if forcePlatform != service.PlatformAntigravity && apiKey.Group != nil && apiKey.Group.CustomModelsListEnabled() {
		want := strings.TrimPrefix(modelName, "models/")
		for _, model := range geminiCustomModelsList(apiKey.Group.ModelsListConfig.Models, visibility).Models {
			if strings.TrimPrefix(model.Name, "models/") == want {
				c.JSON(http.StatusOK, model)
				return
			}
		}
		googleError(c, http.StatusNotFound, "Model is not available in this group")
		return
	}
	if visibility.hasExplicitModel(modelName) {
		c.JSON(http.StatusOK, gemini.FallbackModel(modelName))
		return
	}

	// 强制 antigravity 模式：返回 antigravity 模型信息
	if forcePlatform == service.PlatformAntigravity {
		c.JSON(http.StatusOK, antigravity.FallbackGeminiModel(modelName))
		return
	}

	account, err := h.geminiCompatService.SelectAccountForModelsEndpoints(c.Request.Context(), apiKey.GroupID)
	if err != nil {
		// 没有 gemini 账户，检查是否有 antigravity 账户可用
		hasAntigravity, _ := h.geminiCompatService.HasAntigravityAccounts(c.Request.Context(), apiKey.GroupID)
		if hasAntigravity {
			// antigravity 账户使用静态模型信息
			c.JSON(http.StatusOK, gemini.FallbackModel(modelName))
			return
		}
		markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
		googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts: "+err.Error())
		return
	}

	res, err := h.geminiCompatService.ForwardGetModel(c.Request.Context(), account, modelName)
	if err != nil {
		googleError(c, http.StatusBadGateway, err.Error())
		return
	}
	if shouldFallbackGeminiModel(modelName, res) {
		c.JSON(http.StatusOK, gemini.FallbackModel(modelName))
		return
	}
	writeUpstreamResponse(c, res)
}

// GeminiV1BetaModels proxies Gemini native REST endpoints like:
// POST /v1beta/models/{model}:generateContent
// POST /v1beta/models/{model}:streamGenerateContent?alt=sse
func (h *GatewayHandler) GeminiV1BetaModels(c *gin.Context) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		googleError(c, http.StatusUnauthorized, "Invalid API key")
		return
	}
	if rejectSystemOneOnlyGoogle(c, apiKey) {
		return
	}
	authSubject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		googleError(c, http.StatusInternalServerError, "User context not found")
		return
	}
	reqLog := requestLogger(
		c,
		"handler.gemini_v1beta.models",
		zap.Int64("user_id", authSubject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)

	// 检查平台：优先使用强制平台（/antigravity 路由，中间件已设置 request.Context），否则要求 gemini 分组
	hasForcePlatform := middleware.HasForcePlatform(c)
	composite := !hasForcePlatform && apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite
	if !hasForcePlatform && !composite && (apiKey.Group == nil || apiKey.Group.Platform != service.PlatformGemini) {
		googleError(c, http.StatusBadRequest, "API key group platform is not gemini")
		return
	}

	modelName, action, err := parseGeminiModelAction(strings.TrimPrefix(c.Param("modelAction"), "/"))
	if err != nil {
		googleError(c, http.StatusNotFound, err.Error())
		return
	}
	// URL 里的模型名最终会被拼进上游 /v1beta/models/{model}:{action}，
	// 先在入口校验片段合规性（在渠道模型映射之前，映射后的模型名由
	// service 层的 URL 构造函数再校验一次），见 service/upstream_path_guard.go。
	if !service.IsSafeGeminiModelPathSegment(modelName) {
		googleError(c, http.StatusBadRequest, "Invalid model in URL")
		return
	}
	urlModel := modelName
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if handleGoogleRequestBodyReadError(c, reqLog, err) {
			return
		}
		status, message := requestBodyReadFailure(reqLog, c.Request, err)
		googleErrorWithType(c, status, "invalid_request_error", "", message)
		return
	}
	if len(body) == 0 {
		googleError(c, http.StatusBadRequest, "Request body is empty")
		return
	}
	if action != "countTokens" && geminiImageGenerationRejected(c, apiKey, body, urlModel) {
		googleError(c, http.StatusBadRequest, service.ImageGenerationPermissionMessage())
		return
	}
	if composite {
		if _, ok := h.resolveCompositeGemini(c, apiKey, modelName); !ok {
			return
		}
	}

	stream := action == "streamGenerateContent"
	reqLog = reqLog.With(zap.String("model", modelName), zap.String("action", action), zap.Bool("stream", stream))

	setOpsRequestContext(c, modelName, stream)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(stream, false)))

	// 解析渠道级模型映射
	channelMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, modelName)
	reqModel := modelName // 保存映射前的原始模型名
	if action != "countTokens" && geminiImageGenerationRejected(c, apiKey, body, urlModel, reqModel, channelMapping.MappedModel) {
		googleError(c, http.StatusBadRequest, service.ImageGenerationPermissionMessage())
		return
	}

	if decision := h.checkSecurityAudit(c, reqLog, apiKey, authSubject, service.ContentModerationProtocolGemini, reqModel, body); decision != nil && !decision.AllowNextStage {
		googleSecurityAuditError(c, decision)
		return
	}

	if channelMapping.Mapped {
		modelName = channelMapping.MappedModel
	}
	diagnosticPlatform := service.PlatformGemini
	if composite {
		diagnosticPlatform, _ = service.ResolvedTargetPlatformFromContext(c.Request.Context())
		if !service.IsCompositeAntigravityGemini(diagnosticPlatform, modelName) {
			googleError(c, http.StatusBadRequest, "Composite route does not support Gemini models")
			return
		}
	}

	// 引用显式缓存的请求只能发往持有该缓存的账号，且不参与会话粘性与换号。
	cachedContentBinding, body, ok := h.resolveGeminiCachedContentBinding(c, reqLog, apiKey, modelName, body)
	if !ok {
		return
	}

	// Get subscription (may be nil)
	subscription, _ := middleware.GetSubscriptionFromContext(c)
	isCountTokens := action == "countTokens"

	// For Gemini native API, do not send Claude-style ping frames.
	geminiConcurrency := NewConcurrencyHelper(h.concurrencyHelper.concurrencyService, SSEPingFormatNone, 0)

	// 1) user concurrency slot (countTokens must not consume generation capacity)
	streamStarted := false
	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}
	if !isCountTokens {
		userReleaseFunc, err := geminiConcurrency.AcquireUserSlotWithWait(c, authSubject.UserID, authSubject.Concurrency, stream, &streamStarted)
		if err != nil {
			reqLog.Warn("gemini.user_slot_acquire_failed", zap.Error(err))
			googleConcurrencyError(c, err, "user")
			return
		}
		// 确保请求取消时也会释放槽位，避免长连接被动中断造成泄漏
		userReleaseFunc = wrapReleaseOnDone(c.Request.Context(), userReleaseFunc)
		if userReleaseFunc != nil {
			defer userReleaseFunc()
		}
	}

	// 2) billing eligibility check (after wait)
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("gemini.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		googleErrorWithType(c, status, code, "", message)
		return
	}

	// 余额模式在途预占（V03-R12），计费落库后释放；换号复用同一个预占。
	// countTokens 不计费、不占用生成并发与在途预占。
	if !isCountTokens {
		inflightDone, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription,
			withGeminiImageEstimate(tokenInflightEstimate(reqModel, body, ""), body, reqModel, modelName))
		if err != nil {
			reqLog.Info("gemini.inflight_reservation_rejected", zap.Error(err))
			status, code, message, retryAfter := billingErrorDetails(err)
			if retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(retryAfter))
			}
			googleErrorWithType(c, status, code, "", message)
			return
		}
		defer inflightDone()
	}

	// 3) select account (sticky session based on request body)
	// 优先使用 Gemini CLI 的会话标识（privileged-user-id + tmp 目录哈希）
	sessionHash := ""
	if cachedContentBinding == nil {
		sessionHash = extractGeminiCLISessionHash(c, body)
	}
	if sessionHash == "" && cachedContentBinding == nil {
		// Fallback: 使用通用的会话哈希生成逻辑（适用于其他客户端）
		parsedReq, _ := service.ParseGatewayRequest(body, domain.PlatformGemini)
		if parsedReq != nil {
			parsedReq.SessionContext = &service.SessionContext{
				ClientIP:  middleware.SecurityClientIP(c),
				UserAgent: c.GetHeader("User-Agent"),
				APIKeyID:  apiKey.ID,
			}
		}
		sessionHash = h.gatewayService.GenerateSessionHash(parsedReq)
	}
	sessionKey := sessionHash
	if sessionHash != "" {
		sessionKey = "gemini:" + sessionHash
	}

	// 查询粘性会话绑定的账号 ID（用于检测账号切换）
	var sessionBoundAccountID int64
	if sessionKey != "" {
		sessionBoundAccountID, _ = h.gatewayService.GetCachedSessionAccountID(c.Request.Context(), apiKey.GroupID, sessionKey)
		if sessionBoundAccountID > 0 {
			prefetchedGroupID := int64(0)
			if apiKey.GroupID != nil {
				prefetchedGroupID = *apiKey.GroupID
			}
			ctx := service.WithPrefetchedStickySession(c.Request.Context(), sessionBoundAccountID, prefetchedGroupID, h.metadataBridgeEnabled())
			c.Request = c.Request.WithContext(ctx)
		}
	}

	// === Gemini 内容摘要会话 Fallback 逻辑 ===
	// 当原有会话标识无效时（sessionBoundAccountID == 0），尝试基于内容摘要链匹配
	var geminiDigestChain string
	var geminiPrefixHash string
	var geminiSessionUUID string
	var matchedDigestChain string
	useDigestFallback := sessionBoundAccountID == 0 && cachedContentBinding == nil

	if useDigestFallback {
		// 解析 Gemini 请求体
		var geminiReq antigravity.GeminiRequest
		if err := json.Unmarshal(body, &geminiReq); err == nil && len(geminiReq.Contents) > 0 {
			// 生成摘要链
			geminiDigestChain = service.BuildGeminiDigestChain(&geminiReq)
			if geminiDigestChain != "" {
				// 生成前缀 hash
				userAgent := c.GetHeader("User-Agent")
				clientIP := middleware.SecurityClientIP(c)
				platform := ""
				if apiKey.Group != nil {
					platform = apiKey.Group.Platform
				}
				geminiPrefixHash = service.GenerateGeminiPrefixHash(
					authSubject.UserID,
					apiKey.ID,
					clientIP,
					userAgent,
					platform,
					modelName,
				)

				// 查找会话
				foundUUID, foundAccountID, foundMatchedChain, found := h.gatewayService.FindGeminiSession(
					c.Request.Context(),
					derefGroupID(apiKey.GroupID),
					geminiPrefixHash,
					geminiDigestChain,
				)
				if found {
					matchedDigestChain = foundMatchedChain
					sessionBoundAccountID = foundAccountID
					geminiSessionUUID = foundUUID
					reqLog.Info("gemini.digest_fallback_matched",
						zap.String("session_uuid_prefix", safeShortPrefix(foundUUID, 8)),
						zap.Int64("account_id", foundAccountID),
						zap.String("digest_chain", truncateDigestChain(geminiDigestChain)),
					)

					// 关键：如果原 sessionKey 为空，使用 prefixHash + uuid 作为 sessionKey
					// 这样 SelectAccountWithLoadAwareness 的粘性会话逻辑会优先使用匹配到的账号
					if sessionKey == "" {
						sessionKey = service.GenerateGeminiDigestSessionKey(geminiPrefixHash, foundUUID)
					}
					_ = h.gatewayService.BindStickySession(c.Request.Context(), apiKey.GroupID, sessionKey, foundAccountID)
				} else {
					// 生成新的会话 UUID
					geminiSessionUUID = uuid.New().String()
					// 为新会话也生成 sessionKey（用于后续请求的粘性会话）
					if sessionKey == "" {
						sessionKey = service.GenerateGeminiDigestSessionKey(geminiPrefixHash, geminiSessionUUID)
					}
				}
			}
		}
	}

	// 判断是否真的绑定了粘性会话：有 sessionKey 且已经绑定到某个账号
	hasBoundSession := sessionKey != "" && sessionBoundAccountID > 0
	cleanedForUnknownBinding := false

	c.Request = c.Request.WithContext(service.WithProfitVetoBudget(c.Request.Context()))
	maxAccountSwitches := h.maxAccountSwitchesGemini
	var cachedContentExclusions map[int64]struct{}
	if cachedContentBinding != nil {
		// 缓存只存在于绑定账号：排除分组内其余账号，短路 V04 sticky 与 failover，失败不换号。
		maxAccountSwitches = 0
		sessionBoundAccountID = cachedContentBinding.AccountID
		c.Request = c.Request.WithContext(service.WithGeminiCachedContentBound(c.Request.Context(), cachedContentBinding))
		cachedContentExclusions, err = h.gatewayService.GeminiExplicitCacheExclusions(c.Request.Context(), apiKey.GroupID, cachedContentBinding.AccountID)
		if err != nil {
			reqLog.Warn("gemini.cached_content.list_accounts_failed", zap.Error(err))
			googleError(c, http.StatusServiceUnavailable, geminiCachedContentUnavailableMessage)
			return
		}
	}
	fs := NewFailoverState(maxAccountSwitches, hasBoundSession)
	if cachedContentBinding == nil {
		fs = fs.WithAnyErrorFailover(c.Request.Context(), h.cfg)
	}

	// 单账号分组首次 503 就不设模型限流标记，避免设 29s 限流导致后续请求连续快速失败；
	// 是否单账号分组在 antigravity 账号遇到 503 或模型限流预检查时才判定。
	c.Request = c.Request.WithContext(h.gatewayService.WithSingleAntigravityAccountGroupProbe(c.Request.Context(), apiKey.GroupID))
	if isCountTokens {
		c.Request = c.Request.WithContext(service.WithProfitControlSuppressed(c.Request.Context()))
	}

	for {
		if clientDisconnectedBeforeCommit(c) {
			return
		}
		excludedAccountIDs := fs.FailedAccountIDs
		if cachedContentExclusions != nil {
			excludedAccountIDs = mergeAccountIDSets(cachedContentExclusions, fs.FailedAccountIDs)
		}
		var selection *service.AccountSelectionResult
		var account *service.Account
		if isCountTokens {
			account, err = h.gatewayService.SelectAccountForModelWithExclusions(c.Request.Context(), apiKey.GroupID, sessionKey, modelName, excludedAccountIDs)
			if err == nil && cachedContentBinding != nil && account.ID != cachedContentBinding.AccountID {
				err = service.ErrNoAvailableAccounts
			}
		} else {
			selection, err = h.gatewayService.SelectAccountWithLoadAwareness(c.Request.Context(), apiKey.GroupID, sessionKey, modelName, excludedAccountIDs, "", int64(0)) // Gemini 不使用会话限制
			if err == nil && cachedContentBinding != nil && selection.Account.ID != cachedContentBinding.AccountID {
				if selection.Acquired && selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
				err = service.ErrNoAvailableAccounts
			}
			if err == nil {
				account = selection.Account
			}
		}
		if err != nil {
			if failoverClientGone(c) {
				markGeminiClientCanceledStatus(c)
				reqLog.Info("gemini.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			if cachedContentBinding != nil {
				if fs.LastFailoverErr != nil {
					h.handleGeminiCachedContentFailoverExhausted(c, fs.LastFailoverErr, cachedContentBinding)
					return
				}
				reqLog.Info("gemini.cached_content.bound_account_unavailable", zap.Int64("account_id", cachedContentBinding.AccountID), zap.Error(err))
				markOpsRoutingCapacityLimited(c)
				googleError(c, http.StatusServiceUnavailable, geminiCachedContentUnavailableMessage)
				return
			}
			if len(fs.FailedAccountIDs) == 0 {
				markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				diagnosis := classifySelectionFailureError(err, classifyNoAccountErrorFromGin(c, h.gatewayService, apiKey, modelName, modelName, diagnosticPlatform))
				googleError(c, diagnosis.Status, diagnosis.Message)
				return
			}
			action := fs.HandleSelectionExhausted(c.Request.Context())
			switch action {
			case FailoverContinue:
				ctx := service.WithSingleAccountRetry(c.Request.Context(), true, h.metadataBridgeEnabled())
				c.Request = c.Request.WithContext(ctx)
				continue
			case FailoverCanceled:
				markGeminiClientCanceledStatus(c)
				return
			default: // FailoverExhausted
				h.handleGeminiFailoverExhausted(c, fs.LastFailoverErr)
				return
			}
		}
		setOpsSelectedAccount(c, account.ID, account.Platform)

		// 检测账号切换：如果粘性会话绑定的账号与当前选择的账号不同，清除 thoughtSignature
		// 注意：Gemini 原生 API 的 thoughtSignature 与具体上游账号强相关；跨账号透传会导致 400。
		if sessionBoundAccountID > 0 && sessionBoundAccountID != account.ID {
			reqLog.Info("gemini.sticky_session_account_switched",
				zap.Int64("from_account_id", sessionBoundAccountID),
				zap.Int64("to_account_id", account.ID),
				zap.Bool("clean_thought_signature", true),
			)
			body = service.CleanGeminiNativeThoughtSignatures(body)
			sessionBoundAccountID = account.ID
		} else if sessionKey != "" && sessionBoundAccountID == 0 && !cleanedForUnknownBinding && bytes.Contains(body, []byte(`"thoughtSignature"`)) {
			// 无缓存绑定但请求里已有 thoughtSignature：常见于缓存丢失/TTL 过期后，客户端继续携带旧签名。
			// 为避免第一次转发就 400，这里做一次确定性清理，让新账号重新生成签名链路。
			reqLog.Info("gemini.sticky_session_binding_missing",
				zap.Bool("clean_thought_signature", true),
			)
			body = service.CleanGeminiNativeThoughtSignatures(body)
			cleanedForUnknownBinding = true
			sessionBoundAccountID = account.ID
		} else if sessionBoundAccountID == 0 {
			// 记录本次请求中首次选择到的账号，便于同一请求内 failover 时检测切换。
			sessionBoundAccountID = account.ID
		}

		// 4) account concurrency slot (countTokens does not acquire generation slots)
		var accountReleaseFunc func()
		if !isCountTokens && selection != nil {
			accountReleaseFunc = selection.ReleaseFunc
			if !selection.Acquired {
				if selection.WaitPlan == nil {
					markOpsRoutingCapacityLimited(c)
					googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts")
					return
				}
				accountWaitCounted := false
				canWait, counted, err := geminiConcurrency.TryIncrementAccountWaitCount(c.Request.Context(), account.ID, selection.WaitPlan.MaxWaiting)
				if err != nil {
					reqLog.Warn("gemini.account_wait_counter_increment_failed", zap.Int64("account_id", account.ID), zap.Error(err))
				} else if !canWait {
					reqLog.Info("gemini.account_wait_queue_full",
						zap.Int64("account_id", account.ID),
						zap.Int("max_waiting", selection.WaitPlan.MaxWaiting),
					)
					googleErrorWithType(c, http.StatusTooManyRequests, "rate_limit_error", gatewayQueueFullCode, "Too many pending requests, please retry later")
					return
				}
				accountWaitCounted = counted
				defer func() {
					if accountWaitCounted {
						geminiConcurrency.DecrementAccountWaitCount(c.Request.Context(), account.ID)
					}
				}()

				accountReleaseFunc, err = geminiConcurrency.AcquireAccountSlotWithWaitTimeout(
					c,
					account.ID,
					selection.WaitPlan.MaxConcurrency,
					selection.WaitPlan.Timeout,
					stream,
					&streamStarted,
				)
				if err != nil {
					reqLog.Warn("gemini.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
					googleConcurrencyError(c, err, "account")
					return
				}
				if accountWaitCounted {
					geminiConcurrency.DecrementAccountWaitCount(c.Request.Context(), account.ID)
					accountWaitCounted = false
				}
				if cachedContentBinding == nil {
					if err := h.gatewayService.BindStickySession(c.Request.Context(), apiKey.GroupID, sessionKey, account.ID); err != nil {
						reqLog.Warn("gemini.bind_sticky_session_failed", zap.Int64("account_id", account.ID), zap.Error(err))
					}
				}
			}
			// 账号槽位/等待计数需要在超时或断开时安全回收
			accountReleaseFunc = wrapReleaseOnDone(c.Request.Context(), accountReleaseFunc)
		}

		// 5) forward (根据平台分流)
		var result *service.ForwardResult
		requestCtx := c.Request.Context()
		if fs.SwitchCount > 0 {
			requestCtx = service.WithAccountSwitchCount(requestCtx, fs.SwitchCount, h.metadataBridgeEnabled())
		}
		if account.Platform == service.PlatformAntigravity && account.Type != service.AccountTypeAPIKey {
			result, err = h.antigravityGatewayService.ForwardGemini(
				requestCtx, c, account, modelName, action, stream, body, hasBoundSession,
				service.WithForwardGeminiSession(derefGroupID(apiKey.GroupID), sessionKey),
			)
		} else {
			result, err = h.geminiCompatService.ForwardNative(requestCtx, c, account, modelName, action, stream, body)
		}
		if accountReleaseFunc != nil {
			accountReleaseFunc()
		}
		if err != nil {
			var failoverErr *service.UpstreamFailoverError
			if errors.As(err, &failoverErr) {
				appendBillableUsageAttemptFromFailover(c, account, modelName, failoverErr)
				failoverAction := fs.HandleFailoverError(c.Request.Context(), h.gatewayService, account.ID, account.Platform, failoverErr, account)
				switch failoverAction {
				case FailoverContinue:
					continue
				case FailoverExhausted:
					if cachedContentBinding != nil {
						h.handleGeminiCachedContentFailoverExhausted(c, fs.LastFailoverErr, cachedContentBinding)
						return
					}
					h.handleGeminiFailoverExhausted(c, fs.LastFailoverErr)
					return
				case FailoverCanceled:
					markGeminiClientCanceledStatus(c)
					return
				}
			}
			// 转发层已写出错误响应；客户端断开时转发层不写，响应未提交则标记 499。
			if failoverClientGone(c) {
				markGeminiClientCanceledStatus(c)
			}
			_ = logGeminiForwardFailed(c, account.ID, err)
			return
		}

		if isCountTokens {
			reqLog.Debug("gemini.count_tokens_completed",
				zap.Int64("account_id", account.ID),
				zap.Int("switch_count", fs.SwitchCount),
			)
			return
		}

		// 捕获请求信息（用于异步记录，避免在 goroutine 中访问 gin.Context）
		userAgent := c.GetHeader("User-Agent")
		clientIP := middleware.SecurityClientIP(c)

		// 保存 Gemini 内容摘要会话（用于 Fallback 匹配）
		if useDigestFallback && geminiDigestChain != "" && geminiPrefixHash != "" {
			if err := h.gatewayService.SaveGeminiSession(
				c.Request.Context(),
				derefGroupID(apiKey.GroupID),
				geminiPrefixHash,
				geminiDigestChain,
				geminiSessionUUID,
				account.ID,
				matchedDigestChain,
			); err != nil {
				reqLog.Warn("gemini.digest_session_save_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			}
		}

		// 使用量记录通过有界 worker 池提交，避免请求热路径创建无界 goroutine。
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
			// 长上下文阶梯由目录数据驱动（*_above_XXXk_tokens，整请求按高档价），统一在计费路径内生效，
			// 入口不再声明写死的 200K/2x 边际规则（V03-T11，上游 530fb20f2）。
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
				ForceCacheBilling:      fs.ForceCacheBilling,
				APIKeyService:          h.apiKeyService,
				ChannelUsageFields:     channelUsageFields,
				RequestedPublicModel:   requestedPublicModel,
				UpstreamAttempts:       clonedAttempts,
			}); err != nil {
				logger.L().With(
					zap.String("component", "handler.gemini_v1beta.models"),
					zap.Int64("user_id", authSubject.UserID),
					zap.Int64("api_key_id", apiKey.ID),
					zap.Any("group_id", apiKey.GroupID),
					zap.String("model", modelName),
					zap.Int64("account_id", account.ID),
				).Error("gemini.record_usage_failed", zap.Error(err))
			}
		})
		reqLog.Debug("gemini.request_completed",
			zap.Int64("account_id", account.ID),
			zap.Int("switch_count", fs.SwitchCount),
		)
		return
	}
}

func parseGeminiModelAction(rest string) (model string, action string, err error) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", "", &pathParseError{"missing path"}
	}

	// Standard: {model}:{action}
	if i := strings.Index(rest, ":"); i > 0 && i < len(rest)-1 {
		return rest[:i], rest[i+1:], nil
	}

	// Fallback: {model}/{action}
	if i := strings.Index(rest, "/"); i > 0 && i < len(rest)-1 {
		return rest[:i], rest[i+1:], nil
	}

	return "", "", &pathParseError{"invalid model action path"}
}

func logGeminiForwardFailed(c *gin.Context, accountID int64, err error) error {
	if err == nil {
		return nil
	}
	safeMessage := logredact.RedactText(err.Error())
	requestLogger(c, "handler.gemini_v1beta.models").Error("gemini.forward_failed", zap.Int64("account_id", accountID), zap.String("error", safeMessage))
	return errors.New(safeMessage)
}

func (h *GatewayHandler) handleGeminiFailoverExhausted(c *gin.Context, failoverErr *service.UpstreamFailoverError) {
	if failoverErr == nil {
		googleError(c, http.StatusBadGateway, "Upstream request failed")
		return
	}

	statusCode := failoverErr.StatusCode
	responseBody := failoverErr.ResponseBody

	// 先检查透传规则
	if h.errorPassthroughService != nil && len(responseBody) > 0 {
		if rule := h.errorPassthroughService.MatchRule(service.PlatformGemini, statusCode, responseBody); rule != nil {
			// 确定响应状态码
			respCode := statusCode
			if !rule.PassthroughCode && rule.ResponseCode != nil {
				respCode = *rule.ResponseCode
			}

			// 确定响应消息
			msg := service.ExtractUpstreamErrorMessage(responseBody)
			if !rule.PassthroughBody && rule.CustomMessage != nil {
				msg = *rule.CustomMessage
			}

			if rule.SkipMonitoring {
				c.Set(service.OpsSkipPassthroughKey, true)
			}

			// 按透传规则改写的是上游错误，不登记本地错误类型。
			googleErrorWithType(c, respCode, "", "", msg)
			return
		}
	}

	// 记录原始上游状态码，以便 ops 错误日志捕获真实的上游错误
	upstreamMsg := service.ExtractUpstreamErrorMessage(responseBody)
	service.SetOpsUpstreamError(c, statusCode, upstreamMsg, "")

	// 使用默认的错误映射
	status, message := mapGeminiUpstreamError(statusCode)
	googleError(c, status, message)
}

func mapGeminiUpstreamError(statusCode int) (int, string) {
	switch statusCode {
	case 401:
		return http.StatusBadGateway, "Upstream authentication failed, please contact administrator"
	case 403:
		return http.StatusBadGateway, "Upstream access forbidden, please contact administrator"
	case 429:
		return http.StatusTooManyRequests, "Upstream rate limit exceeded, please retry later"
	case 529:
		return http.StatusServiceUnavailable, "Upstream service overloaded, please retry later"
	case 500, 502, 503, 504:
		return http.StatusBadGateway, "Upstream service temporarily unavailable"
	default:
		return http.StatusBadGateway, "Upstream request failed"
	}
}

type pathParseError struct{ msg string }

func (e *pathParseError) Error() string { return e.msg }

// googleError 以 Google 错误格式回写网关产生的错误，并按状态码向 ops 登记错误类型：
// 4xx 为客户端请求问题，其余状态码不登记（按平台错误统计）。
func googleError(c *gin.Context, status int, message string) {
	googleErrorWithType(c, status, googleClientErrorType(status), "", message)
}

// googlePlatformError 以 Google 错误格式回写由平台侧原因（如管理员未完成配置）导致的错误，ops 按平台错误统计。
func googlePlatformError(c *gin.Context, status int, message string) {
	googleErrorWithType(c, status, "", "", message)
}

// googleErrorWithType 以 Google 错误格式回写错误，并向 ops 登记错误类型与错误码（Google 错误体没有 type 字段），
// 与 Claude / OpenAI 格式错误同口径分类；errType 为空时不登记。
func googleErrorWithType(c *gin.Context, status int, errType, code, message string) {
	service.SetOpsLocalErrorType(c, errType, code)
	writeGoogleError(c, status, message, "")
}

func googleCompositeRoutingError(c *gin.Context, err error) {
	status, message, reason := compositeGatewayError(err)
	service.SetOpsLocalErrorType(c, googleClientErrorType(status), reason)
	writeGoogleError(c, status, message, reason)
}

func writeGoogleError(c *gin.Context, status int, message, reason string) {
	googleStatus := googleapi.HTTPStatusToGoogleStatus(status)
	if status == statusClientClosedRequest && googleStatus == "UNKNOWN" {
		googleStatus = "CANCELLED"
	}
	detail := gin.H{"code": status, "message": message, "status": googleStatus}
	if reason != "" {
		// Keep Google's numeric code and carry the routing reason in ErrorInfo.
		detail["details"] = []gin.H{{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": reason}}
	}
	c.JSON(status, gin.H{"error": detail})
}

// markGeminiClientCanceledStatus 在响应尚未提交时将 HTTP 状态标记为 499（Client Closed Request），
// 防止客户端在等待上游或换号期间断开后落为默认 200 并被 ops 误记为上游错误。
func markGeminiClientCanceledStatus(c *gin.Context) {
	if c != nil && c.Writer != nil && !c.Writer.Written() && !service.IsResponseCommitted(c) {
		c.Status(statusClientClosedRequest)
		c.Writer.WriteHeaderNow()
	}
}

// googleClientErrorType 返回客户端请求类 4xx 状态码对应的 ops 错误类型；其余状态码返回空串。
func googleClientErrorType(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusRequestTimeout, http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	default:
		return ""
	}
}

// googleConcurrencyError 以 Google 错误格式回写并发槽获取失败，状态码与文案
// 沿用 concurrencyErrorResponse 的统一映射（客户端断开为 499/CANCELLED）。
func googleConcurrencyError(c *gin.Context, err error, slotType string) {
	if c != nil && c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled) {
		err = context.Canceled
	}
	status, errType, code, message := concurrencyErrorResponse(err, slotType)
	googleErrorWithType(c, status, errType, code, message)
}

func writeUpstreamResponse(c *gin.Context, res *service.UpstreamHTTPResult) {
	if res == nil {
		googleError(c, http.StatusBadGateway, "Empty upstream response")
		return
	}
	for k, vv := range res.Headers {
		// Avoid overriding content-length and hop-by-hop headers.
		if strings.EqualFold(k, "Content-Length") || strings.EqualFold(k, "Transfer-Encoding") || strings.EqualFold(k, "Connection") {
			continue
		}
		for _, v := range vv {
			c.Writer.Header().Add(k, v)
		}
	}
	contentType := res.Headers.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	c.Data(res.StatusCode, contentType, res.Body)
}

func shouldFallbackGeminiModels(res *service.UpstreamHTTPResult) bool {
	if res == nil {
		return true
	}
	if res.StatusCode != http.StatusUnauthorized && res.StatusCode != http.StatusForbidden {
		return false
	}
	if strings.Contains(strings.ToLower(res.Headers.Get("Www-Authenticate")), "insufficient_scope") {
		return true
	}
	if strings.Contains(strings.ToLower(string(res.Body)), "insufficient authentication scopes") {
		return true
	}
	if strings.Contains(strings.ToLower(string(res.Body)), "access_token_scope_insufficient") {
		return true
	}
	return false
}

func shouldFallbackGeminiModel(modelName string, res *service.UpstreamHTTPResult) bool {
	if shouldFallbackGeminiModels(res) {
		return true
	}
	if res == nil || res.StatusCode != http.StatusNotFound {
		return false
	}
	return gemini.HasFallbackModel(modelName)
}

// extractGeminiCLISessionHash 从 Gemini CLI 请求中提取会话标识。
// 组合 x-gemini-api-privileged-user-id header 和请求体中的 tmp 目录哈希。
//
// 会话标识生成策略：
//  1. 从请求体中提取 tmp 目录哈希（64位十六进制）
//  2. 从 header 中提取 privileged-user-id（UUID）
//  3. 组合两者生成 SHA256 哈希作为最终的会话标识
//
// 如果找不到 tmp 目录哈希，返回空字符串（不使用粘性会话）。
//
// extractGeminiCLISessionHash extracts session identifier from Gemini CLI requests.
// Combines x-gemini-api-privileged-user-id header with tmp directory hash from request body.
func extractGeminiCLISessionHash(c *gin.Context, body []byte) string {
	// 1. 从请求体中提取 tmp 目录哈希
	match := geminiCLITmpDirRegex.FindSubmatch(body)
	if len(match) < 2 {
		return "" // 没有找到 tmp 目录，不使用粘性会话
	}
	tmpDirHash := string(match[1])

	// 2. 提取 privileged-user-id
	privilegedUserID := strings.TrimSpace(c.GetHeader("x-gemini-api-privileged-user-id"))

	// 3. 组合生成最终的 session hash
	if privilegedUserID != "" {
		// 组合两个标识符：privileged-user-id + tmp 目录哈希
		combined := privilegedUserID + ":" + tmpDirHash
		hash := sha256.Sum256([]byte(combined))
		return hex.EncodeToString(hash[:])
	}

	// 如果没有 privileged-user-id，直接使用 tmp 目录哈希
	return tmpDirHash
}

// truncateDigestChain 截断摘要链用于日志显示
func truncateDigestChain(chain string) string {
	if len(chain) <= 50 {
		return chain
	}
	return chain[:50] + "..."
}

// safeShortPrefix 返回字符串前 n 个字符；长度不足时返回原字符串。
// 用于日志展示，避免切片越界。
func safeShortPrefix(value string, n int) string {
	if n <= 0 || len(value) <= n {
		return value
	}
	return value[:n]
}

// derefGroupID 安全解引用 *int64，nil 返回 0
func derefGroupID(groupID *int64) int64 {
	if groupID == nil {
		return 0
	}
	return *groupID
}
