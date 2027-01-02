package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

type openAIHTTPFallbackRecorder struct {
	code int
	head http.Header
	body bytes.Buffer
}

func newOpenAIHTTPFallbackRecorder() *openAIHTTPFallbackRecorder {
	return &openAIHTTPFallbackRecorder{
		head: make(http.Header),
	}
}

func (r *openAIHTTPFallbackRecorder) Header() http.Header {
	if r.head == nil {
		r.head = make(http.Header)
	}
	return r.head
}

func (r *openAIHTTPFallbackRecorder) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}

func (r *openAIHTTPFallbackRecorder) Write(p []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.body.Write(p)
}

func (r *openAIHTTPFallbackRecorder) Code() int {
	if r == nil || r.code == 0 {
		return http.StatusOK
	}
	return r.code
}

func (r *openAIHTTPFallbackRecorder) BodyBytes() []byte {
	if r == nil {
		return nil
	}
	return r.body.Bytes()
}

func (r *openAIHTTPFallbackRecorder) Flush() {}

// OpenAIGatewayHandler handles OpenAI API gateway requests
type OpenAIGatewayHandler struct {
	gatewayService               *service.OpenAIGatewayService
	billingCacheService          *service.BillingCacheService
	apiKeyService                *service.APIKeyService
	usageRecordWorkerPool        *service.UsageRecordWorkerPool
	errorPassthroughService      *service.ErrorPassthroughService
	contentModerationService     *service.ContentModerationService
	securityAuditCoordinator     *securityaudit.Coordinator
	grokMediaEligibilityProber   grokMediaEligibilityProber
	concurrencyHelper            *ConcurrencyHelper
	imageLimiter                 *imageConcurrencyLimiter
	maxAccountSwitches           int
	grokVoiceBodyReadIdleTimeout time.Duration
	cfg                          *config.Config
}

type grokMediaEligibilityProber interface {
	ProbeMediaEligibility(ctx context.Context, accountID int64) (bool, string, error)
}

func openAICompatibleRequestPlatform(apiKey *service.APIKey, contexts ...context.Context) string {
	if len(contexts) != 0 {
		if platform, ok := service.ResolvedTargetPlatformFromContext(contexts[0]); ok && domain.UsesOpenAIGateway(platform) {
			return platform
		}
	}
	if apiKey != nil && apiKey.Group != nil {
		// grok 与国产兼容供应商（kimi/zhipu/deepseek）保留原平台做精确调度，
		// 其余经 [OI] 网关的平台归一为 openai（平台清单派生）。
		platform := apiKey.Group.Platform
		if platform != service.PlatformOpenAI && domain.UsesOpenAIGateway(platform) {
			return platform
		}
	}
	return service.PlatformOpenAI
}

func (h *OpenAIGatewayHandler) SetGrokMediaEligibilityProber(prober grokMediaEligibilityProber) {
	if h != nil {
		h.grokMediaEligibilityProber = prober
	}
}

func resolveOpenAIMessagesDispatchMappedModel(c *gin.Context, apiKey *service.APIKey, requestedModel string) string {
	if apiKey == nil || apiKey.Group == nil {
		return ""
	}
	// composite 解析到 grok/CN/OpenCode 目标时调度级映射不适用（Group 级映射的
	// gpt-5.x 默认值是 openai 专属，发给这些上游必错），模型改写交给账号级 model_mapping。
	if apiKey.Group.Platform == service.PlatformComposite && c != nil && c.Request != nil {
		if platform, ok := service.ResolvedTargetPlatformFromContext(c.Request.Context()); ok &&
			(platform == service.PlatformGrok || service.IsMultiProtocolAPIKeyProvider(platform)) {
			return ""
		}
	}
	return strings.TrimSpace(apiKey.Group.ResolveMessagesDispatchModel(requestedModel))
}

// openAIChannelForwardModel returns the model used for upstream capability
// routing. The client-requested model remains separate for logs, billing, and
// responses.
func openAIChannelForwardModel(mapping service.ChannelMappingResult, requestedModel string) string {
	if mapping.Mapped {
		if mappedModel := strings.TrimSpace(mapping.MappedModel); mappedModel != "" {
			return mappedModel
		}
	}
	return requestedModel
}

func resolveChannelMappedAccountSelectionModel(fallbackModel string, channelMapping service.ChannelMappingResult, applyChannelMapping bool) string {
	if !applyChannelMapping {
		return fallbackModel
	}
	return openAIChannelForwardModel(channelMapping, fallbackModel)
}

// NewOpenAIGatewayHandler creates a new OpenAIGatewayHandler
func NewOpenAIGatewayHandler(
	gatewayService *service.OpenAIGatewayService,
	concurrencyService *service.ConcurrencyService,
	billingCacheService *service.BillingCacheService,
	apiKeyService *service.APIKeyService,
	usageRecordWorkerPool *service.UsageRecordWorkerPool,
	errorPassthroughService *service.ErrorPassthroughService,
	contentModerationService *service.ContentModerationService,
	cfg *config.Config,
) *OpenAIGatewayHandler {
	pingInterval := time.Duration(0)
	maxAccountSwitches := 3
	if cfg != nil {
		pingInterval = time.Duration(cfg.Concurrency.PingInterval) * time.Second
		if cfg.Gateway.MaxAccountSwitches > 0 {
			maxAccountSwitches = cfg.Gateway.MaxAccountSwitches
		}
	}
	return &OpenAIGatewayHandler{
		gatewayService:           gatewayService,
		billingCacheService:      billingCacheService,
		apiKeyService:            apiKeyService,
		usageRecordWorkerPool:    usageRecordWorkerPool,
		errorPassthroughService:  errorPassthroughService,
		contentModerationService: contentModerationService,
		concurrencyHelper:        NewConcurrencyHelper(concurrencyService, SSEPingFormatComment, pingInterval),
		imageLimiter:             &imageConcurrencyLimiter{},
		maxAccountSwitches:       maxAccountSwitches,
		cfg:                      cfg,
	}
}

// normalizeOpenAIResponsesPromptAlias handles only the legacy string alias.
// Native templates and unknown prompt shapes belong to upstream validation.
func normalizeOpenAIResponsesPromptAlias(body []byte) ([]byte, error) {
	if !gjson.GetBytes(body, "prompt").Exists() {
		return body, nil
	}
	// Keep unrelated JSON values lossless and use the same effective field
	// values as the ordinary request decoder (including repeated keys).
	var request map[string]json.RawMessage
	if err := json.Unmarshal(body, &request); err != nil {
		return body, err
	}
	prompt := bytes.TrimSpace(request["prompt"])
	if len(prompt) == 0 || prompt[0] != '"' {
		return body, nil
	}
	if input := bytes.TrimSpace(request["input"]); len(input) == 0 || bytes.Equal(input, []byte("null")) {
		request["input"] = prompt
	}
	delete(request, "prompt")
	return json.Marshal(request)
}

// Responses handles OpenAI Responses API endpoint
// POST /openai/v1/responses
func (h *OpenAIGatewayHandler) Responses(c *gin.Context) {
	// 局部兜底：确保该 handler 内部任何 panic 都不会击穿到进程级。
	streamStarted := false
	defer h.recoverResponsesPanic(c, &streamStarted)
	compactStartedAt := time.Now()
	defer h.logOpenAIRemoteCompactOutcome(c, compactStartedAt)
	setOpenAIClientTransportHTTP(c)

	requestStart := time.Now()

	// Get apiKey and user from context (set by ApiKeyAuth middleware)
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
		"handler.openai_gateway.responses",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}

	// Read request body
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

	// Reject invalid UTF-8 before JSON transformation so malformed bytes do not
	// become retryable upstream errors.
	if !utf8.Valid(body) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body must be valid UTF-8 JSON. Send UTF-8 encoded bytes.")
		return
	}

	if !gjson.ValidBytes(body) {
		logRequestBodyParseFailure(requestLogger(c, "handler.openai_gateway"), body, nil)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	reqStream, ok := parseOpenAICompatibleStream(body)
	if !ok {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", invalidStreamFieldTypeMessage)
		return
	}

	setOpsRequestContext(c, "", false)
	sessionHashBody := body
	service.CaptureOpenAIWSExecutionScope(c, body)
	if service.IsOpenAIResponsesCompactPathForTest(c) {
		if reqStream {
			service.MarkOpenAICompactClientStream(c)
		}
		// Compact always forwards a unary request; the client may still get an SSE bridge.
		reqStream = false
		if compactSeed := strings.TrimSpace(gjson.GetBytes(body, "prompt_cache_key").String()); compactSeed != "" {
			c.Set(service.OpenAICompactSessionSeedKeyForTest(), compactSeed)
		}
		normalizedCompactBody, normalizedCompact, compactErr := service.NormalizeOpenAICompactRequestBodyForTest(body)
		if compactErr != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to normalize compact request body")
			return
		}
		if normalizedCompact {
			body = normalizedCompactBody
		}
	}

	if normalizedBody, changed := normalizeCodexPageContext(body); changed {
		body = normalizedBody
		// Page snapshots are request payload, not conversation identity: keep
		// the sticky session seed derived from the raw body so their presence
		// cannot move an existing binding.
		reqLog.Info("openai.codex_page_context_normalized",
			zap.String("normalization", "call_output_to_user_message"),
		)
	}
	if normalizedBody, changed := normalizeCodexAutomationBootstrap(body); changed {
		body = normalizedBody
		sessionHashBody = body
	}
	if normalizedBody, changed := normalizeCodexDelegationBootstrap(body); changed {
		body = normalizedBody
		sessionHashBody = body
	}
	if cappedBody, changed, policyErr := applyOpenAIReasoningEffortPolicyForRequest(c, apiKey, body); policyErr != nil {
		respondOpenAIReasoningEffortPolicyError(c, policyErr, h.errorResponse)
		return
	} else if changed {
		body = cappedBody
		sessionHashBody = body
	}

	// Capture the protocol signal once and reuse it across account selection and
	// forwarding. Native Remote Compaction V2 stays on /responses; legacy
	// clients continue to use the explicit /responses/compact route.
	compactionContext := service.ParseOpenAICompactionContext(body, c.Request.Header, c.Request.URL.Path)
	c.Set("openai_compaction_context", compactionContext)
	if compactionContext.NativeResponses && !h.gatewayService.IsOpenAIRemoteCompactionV2Enabled(c.Request.Context()) {
		h.errorResponse(c, http.StatusServiceUnavailable, "remote_compaction_v2_disabled", "OpenAI Remote Compaction V2 is temporarily disabled")
		return
	}
	keepaliveInterval := 15 * time.Second
	if h.cfg != nil {
		keepaliveInterval = time.Duration(h.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}
	defer service.StartOpenAICompactSSEKeepalive(c, keepaliveInterval)()
	if compactionContext.NativeResponses {
		service.MarkOpenAINativeCompactionV2(c)
		reqCtx := service.WithOpenAICompactionContext(c.Request.Context(), compactionContext)
		c.Request = c.Request.WithContext(reqCtx)
	}

	// 使用 gjson 只读提取字段做校验，避免完整 Unmarshal
	modelResult := gjson.GetBytes(body, "model")
	reqModel, validModelField := extractOpenAIRequestModel(body)
	if !validModelField {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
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
			reqLog.Info("openai.model_default_fallback_applied",
				zap.String("requested_model", modelResult.String()),
				zap.String("fallback_model", fallbackReqModel),
			)
			body = updatedBody
			sessionHashBody = body
			reqModel = fallbackReqModel
		}
	}

	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))
	previousResponseID := strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String())
	previousResponseIDKind := ""
	if previousResponseID != "" {
		previousResponseIDKind = service.ClassifyOpenAIPreviousResponseIDKind(previousResponseID)
		reqLog = reqLog.With(
			zap.Bool("has_previous_response_id", true),
			zap.String("previous_response_id_kind", previousResponseIDKind),
			zap.Int("previous_response_id_len", len(previousResponseID)),
		)
	}

	setOpsRequestContext(c, reqModel, reqStream)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(reqStream, false)))

	if requestPlatform == service.PlatformOpenAI && strings.HasSuffix(strings.TrimRight(c.Request.URL.Path, "/"), "/responses") {
		if compactionContext.CompactionTrigger != "" {
			// Keep the original session identity and compaction routing. Only
			// normalize the wire body that moderation and forwarding will see.
			normalizedBody, triggerErr := service.NormalizeOpenAICompactionTriggerOrder(body)
			if triggerErr != nil {
				reqLog.Warn("codex.remote_compact.trigger_order_normalization_failed")
			} else {
				body = normalizedBody
			}
		} else if !compactionContext.Compact {
			// A legacy string should receive the same moderation as native input.
			normalizedBody, promptErr := normalizeOpenAIResponsesPromptAlias(body)
			if promptErr != nil {
				h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to normalize Responses prompt")
				return
			}
			body = normalizedBody
		}
	}

	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, reqModel, body); decision != nil && !decision.AllowNextStage {
		h.openAISecurityAuditError(c, decision)
		return
	}

	imagePermissionIntent := service.IsImageGenerationPermissionIntentForPlatform("/v1/responses", reqModel, body, requestPlatform)

	// Resolve the channel policy once, then classify the stable Codex request
	// role separately from the client image capability and transport.
	codexRoute := h.gatewayService.ResolveCodexImageGenerationRoute(c.Request.Context(), apiKey.GroupID, reqModel)
	if codexRoute.ConfigurationError != "" {
		h.errorResponse(c, http.StatusServiceUnavailable, "api_error", codexRoute.ConfigurationError)
		return
	}
	channelMapping := codexRoute.Mapping
	codexDecision := service.CodexImageRequestDecision{Execution: service.CodexImageExecutionOrdinary}
	if codexRoute.Enabled {
		codexDecision = service.ClassifyCodexImageRequest(reqModel, codexRoute.Mapping.MappedModel, body)
		reqLog.Info("openai.codex_image_route_classified",
			zap.String("request_role", string(codexDecision.Role)),
			zap.String("execution", string(codexDecision.Execution)),
			zap.Bool("has_metadata", codexDecision.HasMetadata),
			zap.Bool("has_extension", codexDecision.HasExtension),
			zap.Bool("has_hosted_image", codexDecision.HasHostedImage),
			zap.Bool("legacy_fallback", codexDecision.LegacyFallback),
			zap.String("requested_model", reqModel),
			zap.String("mapped_model", codexRoute.Mapping.MappedModel),
		)
	}
	codexImageExtensionCandidate := codexDecision.Execution == service.CodexImageExecutionExtension
	codexHostedImageTurn := codexDecision.Execution == service.CodexImageExecutionHostedImage
	codexTextBypassTurn := codexDecision.Execution == service.CodexImageExecutionTextBypass
	codexSystemBackgroundTurn := codexTextBypassTurn && service.IsCodexSystemBackgroundTurn(body)
	if codexImageExtensionCandidate && service.IsSuccessfulCodexImageGenerationExtensionContinuation(body) {
		reqLog.Info("openai.codex_image_success_continuation_completed_locally",
			zap.Int("body_bytes", len(body)),
			zap.String("requested_model", reqModel),
		)
		writeCodexImageContinuationCompleted(c, reqStream)
		return
	}
	if previousResponseID != "" {
		if previousResponseIDKind == service.OpenAIPreviousResponseIDKindMessageID {
			reqLog.Warn("openai.request_validation_failed",
				zap.String("reason", "previous_response_id_looks_like_message_id"),
			)
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id must be a response.id (resp_*), not a message id")
			return
		}
		groupID := int64(0)
		if apiKey.GroupID != nil {
			groupID = *apiKey.GroupID
		}
		owned, ownershipErr := h.gatewayService.ValidateOpenAIHTTPResponseOwner(
			c.Request.Context(), groupID, previousResponseID, subject.UserID, apiKey.ID,
		)
		if ownershipErr != nil {
			reqLog.Warn("openai.previous_response_owner_lookup_failed", zap.Error(ownershipErr))
		}
		if !owned {
			reqLog.Warn("openai.request_validation_failed", zap.String("reason", "previous_response_owner_mismatch"))
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id is not available for this user")
			return
		}
	}
	service.SetOpenAIHTTPResponseOwner(c, subject.UserID, apiKey.ID)

	if (imagePermissionIntent || codexDecision.IsImageExecution()) && !service.GroupAllowsImageGeneration(apiKey.Group) {
		h.errorResponse(c, http.StatusForbidden, "permission_error", service.ImageGenerationPermissionMessage())
		return
	}
	imageIntent := service.IsImageGenerationIntentForPlatform("/v1/responses", reqModel, body, requestPlatform) || codexHostedImageTurn
	if imageIntent && !imagePermissionIntent && !codexHostedImageTurn && !service.GroupAllowsImageGeneration(apiKey.Group) {
		imageIntent = false
	}
	var imageReleaseFunc func()
	if imageIntent {
		var imageAcquired bool
		imageReleaseFunc, imageAcquired = h.acquireImageGenerationSlot(c, streamStarted)
		if !imageAcquired {
			return
		}
		if imageReleaseFunc != nil {
			defer imageReleaseFunc()
		}
	}

	selectionGroupID := apiKey.GroupID
	if codexDecision.UsesOrchestratorGroup() {
		selectionGroupID = codexRoute.OrchestratorGroupID
	}
	forwardModel := reqModel
	if !codexDecision.UsesOrchestratorGroup() {
		forwardModel = openAIChannelForwardModel(channelMapping, reqModel)
	}
	selectionModel := forwardModel
	c.Request = c.Request.WithContext(service.WithOpenAIForwardModel(c.Request.Context(), forwardModel, isOpenAIRemoteCompactPath(c)))
	imageSizeRouted := imageIntent && requestPlatform == service.PlatformOpenAI
	imageSize := ""
	if imageSizeRouted {
		imageSize = service.OpenAIResponsesImageRequestSize(body)
		c.Request = c.Request.WithContext(service.WithOpenAIImageSizeRouting(c.Request.Context(), imageSize))
	}
	c.Set(service.OpenAICodexSystemBackgroundContextKey, codexSystemBackgroundTurn)
	usageChannelMapping := channelMapping
	if codexTextBypassTurn {
		usageChannelMapping.ChannelID = 0
		usageChannelMapping.Mapped = false
		usageChannelMapping.MappedModel = reqModel
		usageChannelMapping.BillingModelSource = service.BillingModelSourceRequested
	}

	// 提前校验 function_call_output 是否具备可关联上下文，避免上游 400。
	if !h.validateFunctionCallOutputRequest(c, body, reqLog) {
		return
	}

	// 绑定错误透传服务，允许 service 层在非 failover 错误场景复用规则。
	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}

	// Get subscription info (may be nil)
	subscription, _ := middleware2.GetSubscriptionFromContext(c)

	service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())
	routingStart := time.Now()

	userReleaseFunc, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, reqStream, &streamStarted, reqLog)
	if !acquired {
		return
	}
	// 确保请求取消时也会释放槽位，避免长连接被动中断造成泄漏
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	// 2. Re-check billing eligibility after wait
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("openai.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.handleStreamingAwareError(c, status, code, message, streamStarted)
		return
	}

	// 余额模式在途预占（V03-R12），计费落库后释放；续写换号复用同一个预占。
	// 独立搜索按请求快照的实际扣费预占（含用户倍率）。
	var inflightDone func()
	var inflightErr error
	var standaloneSearchQuote *service.GrokSearchQuote
	if isStandaloneGrokSearch(c) {
		standaloneSearchQuote, inflightErr = h.gatewayService.QuoteGrokStandaloneSearch(c.Request.Context(), apiKey, subject.UserID)
		if inflightErr != nil {
			reqLog.Error("grok_search.invalid_quote", zap.Error(inflightErr))
			h.handleStreamingAwareError(c, http.StatusInternalServerError, "api_error", "Unable to calculate search price", streamStarted)
			return
		}
		inflightDone, inflightErr = reserveInflightFixedCharge(c, h.billingCacheService, apiKey, subscription, standaloneSearchQuote.Charge())
	} else {
		inflightEstimate := tokenInflightEstimate(reqModel, body, service.InflightOpenAIServiceTier(body))
		inflightEstimate.MayGenerateImage = imageIntent
		inflightDone, inflightErr = reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, inflightEstimate)
	}
	if inflightErr != nil {
		reqLog.Info("openai.inflight_reservation_rejected", zap.Error(inflightErr))
		status, code, message, retryAfter := billingErrorDetails(inflightErr)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.handleStreamingAwareError(c, status, code, message, streamStarted)
		return
	}
	defer inflightDone()

	// HTTP Responses requests without an explicit client session use a stable
	// prompt-prefix affinity key. This keeps later turns on the account whose
	// upstream prompt cache was populated by the first turn.
	sessionHash := h.gatewayService.GenerateHTTPStableSessionHash(c, sessionHashBody)
	if h.rejectIfCyberSessionBlocked(c, apiKey, sessionHashBody, reqModel, cyberBlockFormatResponses) {
		return
	}
	c.Request = c.Request.WithContext(service.WithOpenAIGuardianParentAffinity(
		c.Request.Context(), c, sessionHashBody, reqModel,
	))
	requireCompact := isOpenAIRemoteCompactPath(c)

	maxAccountSwitches := effectiveMaxAccountSwitches(c.Request.Context(), h.cfg, h.maxAccountSwitches)
	switchCount := 0
	teamWorkspaceSwitchCount := 0
	failedAccountIDs := make(map[int64]struct{})
	sameAccountRetryCount := make(map[int64]int)
	var lastFailoverErr *service.UpstreamFailoverError
	var oauth429FailoverState service.OpenAIOAuth429FailoverState
	var passthroughFailoverState openAIPassthroughFailoverState
	prevAttemptBodySanitized := false

	// 提交 Responses 用量记录。成功路径与「续写耗尽按最后一个有用量的尝试收费」共用；
	// 每个客户端请求最多调用一次。
	submitResponsesUsage := func(account *service.Account, result *service.OpenAIForwardResult, usageChannelMapping service.ChannelMappingResult) {
		// 捕获请求信息（用于异步记录，避免在 goroutine 中访问 gin.Context）
		userAgent := c.GetHeader("User-Agent")
		clientIP := middleware2.SecurityClientIP(c)
		requestPayloadHash := service.HashUsageRequestPayload(body)
		inboundEndpoint := GetInboundEndpoint(c)
		upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)

		// 使用量记录通过有界 worker 池提交，避免请求热路径创建无界 goroutine。
		upstreamAttempts := usageUpstreamAttemptsSnapshot(c)
		// V03-R11 审计：在 gin.Context 有效时补齐只读审计字段。
		stampOpenAIUsageAudit(c, result)
		usageSessionID := service.ExtractClientSessionID(c)
		cyberBlocked := service.GetOpsCyberPolicy(c) != nil
		nativeCompactionV2 := service.IsOpenAINativeCompactionV2(c)
		usageResult := result.CloneForUsageRecord(account)
		upstreamCostMultiplier := service.CloneDecimalSnapshot(account.UpstreamCostMultiplier)
		channelUsageFields := usageChannelMapping.ToUsageFields(reqModel, usageResult.UpstreamModel)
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
				RequestPayloadHash:     requestPayloadHash,
				APIKeyService:          h.apiKeyService,
				ChannelUsageFields:     channelUsageFields,
				RequestedPublicModel:   requestedPublicModel,
				UpstreamAttempts:       clonedAttempts,
				StandaloneSearchQuote:  standaloneSearchQuote,
				CyberBlocked:           cyberBlocked,
				NativeCompactionV2:     nativeCompactionV2,
			}); err != nil {
				logger.L().With(
					zap.String("component", "handler.openai_gateway.responses"),
					zap.Int64("user_id", subject.UserID),
					zap.Int64("api_key_id", apiKey.ID),
					zap.Any("group_id", apiKey.GroupID),
					zap.String("model", reqModel),
					zap.Int64("account_id", account.ID),
				).Error("openai.record_usage_failed", zap.Error(err))
			}
		}, standaloneSearchQuote != nil)
	}
	// 续写中断尝试的已观测用量（只用于续写耗尽且已输出内容时收费一次）。
	var lastObservedResult *service.OpenAIForwardResult
	var lastObservedAccount *service.Account
	billLastObservedResponsesAttempt := func() {
		if !streamStarted || lastObservedResult == nil || lastObservedAccount == nil {
			return
		}
		reqLog.Warn("openai.stream_continuation_exhausted_bill_last_observed",
			zap.Int64("account_id", lastObservedAccount.ID),
			zap.Int("input_tokens", lastObservedResult.Usage.InputTokens),
			zap.Int("output_tokens", lastObservedResult.Usage.OutputTokens),
		)
		submitResponsesUsage(lastObservedAccount, lastObservedResult, usageChannelMapping)
	}

	for {
		if clientDisconnectedBeforeCommit(c) {
			billLastObservedResponsesAttempt()
			return
		}
		// Select account supporting the requested model
		reqLog.Debug("openai.account_selecting", zap.Int("excluded_account_count", len(failedAccountIDs)))
		selection, scheduleDecision, err := h.gatewayService.SelectAccountWithSchedulerForCapability(
			c.Request.Context(),
			selectionGroupID,
			previousResponseID,
			sessionHash,
			selectionModel,
			failedAccountIDs,
			service.OpenAIUpstreamTransportAny,
			service.OpenAIEndpointCapabilityResponses,
			requireCompact,
			false,
			!imageIntent,
			requestPlatform,
		)
		if err != nil {
			if clientDisconnectedBeforeCommit(c) {
				reqLog.Info("openai.account_select_aborted_client_disconnected", zap.Error(err))
				billLastObservedResponsesAttempt()
				return
			}
			reqLog.Warn("openai.account_select_failed",
				zap.Error(err),
				zap.Int("excluded_account_count", len(failedAccountIDs)),
			)
			if len(failedAccountIDs) == 0 {
				if errors.Is(err, service.ErrNoAvailableCompactAccounts) {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
					h.handleStreamingAwareError(c, http.StatusServiceUnavailable, "compact_not_supported", "No available OpenAI accounts support /responses/compact", streamStarted)
					return
				}
				if imageSizeRouted {
					if tier, unsupported := h.gatewayService.OpenAIImageSizeTierUnsupported(c.Request.Context(), selectionGroupID, selectionModel, imageSize, service.OpenAIEndpointCapabilityResponses, ""); unsupported {
						service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalModelConfiguration)
						h.handleStreamingAwareError(c, http.StatusBadRequest, "invalid_request_error", service.OpenAIImageSizeTierUnsupportedMessage(imageSize, tier), streamStarted)
						return
					}
				}
				// 没有账号支持该模型 → 404 model_not_found；其他原因仍 503（V02-T28）。
				// 永久配置诊断（404）优先于瞬时冷却提示；都未命中时保留 V02 的容量占用标记（V04 AC16）。
				cls := classifyOpenAINoAccountError(c, h.gatewayService, selectionGroupID, selectionModel, reqModel, requestPlatform)
				diagnosis := classifySelectionFailureError(err, cls)
				if !diagnosis.ModelNotFound {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				}
				h.handleStreamingAwareError(c, diagnosis.Status, diagnosis.ErrType, diagnosis.Message, streamStarted)
				return
			}
			billLastObservedResponsesAttempt()
			if lastFailoverErr != nil {
				h.handleFailoverExhausted(c, lastFailoverErr, streamStarted)
			} else {
				h.handleFailoverExhaustedSimple(c, 502, streamStarted)
			}
			return
		}
		if selection == nil || selection.Account == nil {
			if lastFailoverErr.IsCredentialFailure() {
				billLastObservedResponsesAttempt()
				h.handleFailoverExhausted(c, lastFailoverErr, streamStarted)
				return
			}
			cls := classifyOpenAINoAccountError(c, h.gatewayService, selectionGroupID, selectionModel, reqModel, requestPlatform)
			if !cls.ModelNotFound {
				markOpsRoutingCapacityLimited(c)
			}
			h.handleStreamingAwareError(c, cls.Status, cls.ErrType, cls.Message, streamStarted)
			return
		}
		if previousResponseID != "" && selection != nil && selection.Account != nil {
			reqLog.Debug("openai.account_selected_with_previous_response_id", zap.Int64("account_id", selection.Account.ID))
		}
		reqLog.Debug("openai.account_schedule_decision",
			zap.String("layer", scheduleDecision.Layer),
			zap.Bool("sticky_previous_hit", scheduleDecision.StickyPreviousHit),
			zap.Bool("sticky_session_hit", scheduleDecision.StickySessionHit),
			zap.Int("candidate_count", scheduleDecision.CandidateCount),
			zap.Int("top_k", scheduleDecision.TopK),
			zap.Int64("latency_ms", scheduleDecision.LatencyMs),
			zap.Float64("load_skew", scheduleDecision.LoadSkew),
		)
		account := selection.Account
		sessionHash = ensureOpenAIPoolModeSessionHash(sessionHash, account)
		reqLog.Debug("openai.account_selected", zap.Int64("account_id", account.ID), zap.String("account_name", account.Name))
		setOpsSelectedAccount(c, account.ID, account.Platform)
		c.Set(openAITeamWorkspacePlatformContextKey, account.Platform)

		accountReleaseFunc, acquired := h.acquireResponsesAccountSlot(c, selectionGroupID, sessionHash, selection, reqStream, &streamStarted, reqLog)
		if !acquired {
			return
		}

		// Forward request
		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		forwardStart := time.Now()
		writerSizeBeforeForward := service.OpenAICompactKeepaliveAdjustedWrittenSize(c)
		// Current Codex clients display generated images only after executing the
		// local image_gen extension. Keep the channel mapping as the image-capable
		// routing signal, but let the text orchestrator decide whether the user's
		// actual intent requires that tool.
		forwardBody := body
		useCodexImageExtension := codexImageExtensionCandidate
		c.Set(service.OpenAICodexImageGenerationExtensionContextKey, useCodexImageExtension)
		c.Set(service.OpenAICodexImageGenerationToolCalledContextKey, false)
		if codexDecision.Execution != service.CodexImageExecutionOrdinary {
			preparedBody, prepareErr := service.PrepareCodexImageRouteRequest(body, reqModel, channelMapping.MappedModel, codexDecision)
			if prepareErr != nil {
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				h.handleStreamingAwareError(c, http.StatusBadRequest, "invalid_request_error", "Invalid Codex image routing request", streamStarted)
				return
			}
			forwardBody = preparedBody
		} else if channelMapping.Mapped {
			forwardBody = h.gatewayService.ReplaceModelInBody(body, channelMapping.MappedModel)
		}
		if !bytes.Equal(forwardBody, body) {
			// function_call_output 预校验会缓存映射前的请求体。渠道映射或图片路由
			// 修改 body 后必须让 service 重新解析，否则会上报错误的上游模型，
			// 完整重编码分支还可能把旧模型重新写回实际请求。
			c.Set(service.OpenAIParsedRequestBodyKey, nil)
		}
		if codexTextBypassTurn {
			reqLog.Info("openai.codex_non_user_mapping_bypassed",
				zap.String("request_role", string(codexDecision.Role)),
				zap.String("requested_model", reqModel),
				zap.String("image_model", channelMapping.MappedModel),
			)
		}
		// 流式 + 任意错误换号：开启续写状态（仅内存、仅本次请求）
		streamCont := service.StreamContinuationFromContext(c)
		if streamCont == nil && reqStream && anyErrorFailoverEnabled(c.Request.Context(), h.cfg) {
			streamCont = service.AttachStreamContinuation(c)
		}
		// 跨 passthrough 边界的 failover：从 Kiro 等透传账号切到 Bedrock 等非透传账号前，
		// 从不可变的 canonical forwardBody 派生本次尝试 body 并整块剔除上游私有的加密
		// reasoning item（含耦合的 id/summary），避免非透传上游 400 拒绝 Kiro reasoning 形态。
		attemptBody := h.deriveOpenAIForwardAttemptBody(reqLog, forwardBody, account, &passthroughFailoverState)
		if attemptSanitized := !bytes.Equal(attemptBody, forwardBody); attemptSanitized || prevAttemptBodySanitized {
			// 本次 body 与已缓存的解析结果不一致（被净化，或从净化态切回 canonical），
			// 必须让 service 重新解析，否则 Forward 会读到另一账号语义下的旧 map。
			c.Set(service.OpenAIParsedRequestBodyKey, nil)
			prevAttemptBodySanitized = attemptSanitized
		}
		result, err := func() (*service.OpenAIForwardResult, error) {
			defer func() {
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
			}()
			return h.gatewayService.Forward(c.Request.Context(), c, account, attemptBody)
		}()
		if h.finalizeResponsesForwardAttempt(
			c,
			apiKey,
			account,
			subscription,
			reqModel,
			sessionHashBody,
			body,
			channelMapping.ToUsageFields(reqModel, ""),
			forwardStart,
			result,
			err,
			streamStarted,
		) {
			return
		}
		if err != nil {
			if account.IsGrokOAuth() && c.Request.Context().Err() != nil {
				markGatewayClientCanceledStatus(c)
				billLastObservedResponsesAttempt()
				return
			}
			if result != nil && result.ImageCount > 0 {
				reqLog.Warn("openai.forward_partial_error_with_image_result",
					zap.Int64("account_id", account.ID),
					zap.Int("image_count", result.ImageCount),
					zap.Error(err),
				)
			} else {
				var failoverErr *service.UpstreamFailoverError
				if errors.As(err, &failoverErr) {
					// 续写中断尝试的已观测用量只进财务成本证据（上游尝试记录），这里绝不 RecordUsage。
					appendBillableUsageAttemptFromFailover(c, account, reqModel, failoverErr)
					if observed := failoverErr.ObservedOpenAIForwardResult(); observed != nil {
						lastObservedResult = observed
						lastObservedAccount = account
					}
					if clientDisconnectedBeforeCommit(c) {
						billLastObservedResponsesAttempt()
						return
					}
					// 已写出内容时，只有可续写的中断（SafeToFailoverAfterWrite）才能换号接着写
					wroteDuringForward := service.OpenAICompactKeepaliveAdjustedWrittenSize(c) != writerSizeBeforeForward
					if wroteDuringForward && !failoverErr.SafeToFailoverAfterWrite {
						streamStarted = true
						billLastObservedResponsesAttempt()
						h.handleFailoverExhausted(c, failoverErr, true)
						return
					}
					if wroteDuringForward || streamCont.Active() {
						streamStarted = true
					}
					if failoverErr.ShouldReportAccountScheduleFailure() && !service.ShouldSkipOpenAISchedulerFailureReport(failoverErr) {
						h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(selectionModel, nil), false, nil, failoverErr)
					}
					if grokCredentialStopsFailover(failoverErr) {
						billLastObservedResponsesAttempt()
						h.handleFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					// 池模式：同账号重试
					if retryLimit := sameAccountRetryLimit(c.Request.Context(), h.cfg, account, failoverErr); retryLimit > 0 &&
						!isGrokOAuth429BudgetFailure(account, failoverErr.StatusCode, &oauth429FailoverState) {
						if sameAccountRetryCount[account.ID] < retryLimit {
							sameAccountRetryCount[account.ID]++
							reqLog.Warn("openai.pool_mode_same_account_retry",
								zap.Int64("account_id", account.ID),
								zap.Int("upstream_status", failoverErr.StatusCode),
								zap.Int("retry_limit", retryLimit),
								zap.Int("retry_count", sameAccountRetryCount[account.ID]),
							)
							select {
							case <-c.Request.Context().Done():
								markGatewayClientCanceledStatus(c)
								billLastObservedResponsesAttempt()
								return
							case <-time.After(sameAccountRetryDelay):
							}
							continue
						}
					}
					h.gatewayService.RecordOpenAIAccountSwitch()
					failedAccountIDs[account.ID] = struct{}{}
					lastFailoverErr = failoverErr
					teamWorkspaceFailure := service.IsOpenAITeamWorkspaceDeactivated(failoverErr.StatusCode, failoverErr.ResponseBody) && strings.TrimSpace(account.GetChatGPTAccountID()) != ""
					if teamWorkspaceFailure && !h.gatewayService.IsOpenAITeamLinkedResolverEnabled(c.Request.Context()) {
						// Rollback mode preserves the legacy single-account 402 contract;
						// never perform the Team-wide cross-account switch.
						billLastObservedResponsesAttempt()
						h.handleFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					if teamWorkspaceSwitchCount >= 1 {
						billLastObservedResponsesAttempt()
						h.handleFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					if teamWorkspaceFailure {
						teamWorkspaceSwitchCount++
					}
					if switchCount >= maxAccountSwitches && !teamWorkspaceFailure {
						billLastObservedResponsesAttempt()
						h.handleFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					switchCount++
					if (isGrokOAuth429BudgetFailure(account, failoverErr.StatusCode, &oauth429FailoverState) || shouldRespectOAuth429StormStop(c.Request.Context(), h.cfg)) &&
						h.gatewayService.ShouldStopOpenAIOAuth429Failover(account, failoverErr.StatusCode, switchCount, &oauth429FailoverState) {
						billLastObservedResponsesAttempt()
						h.handleFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					failoverSwitchFields := appendSanitizedProxyLogFields([]zap.Field{
						zap.Int64("account_id", account.ID),
						zap.Int("upstream_status", failoverErr.StatusCode),
						zap.Int("switch_count", switchCount),
						zap.Int("max_switches", maxAccountSwitches),
					}, account)
					reqLog.Warn("openai.upstream_failover_switching", failoverSwitchFields...)
					continue
				}
				if isGatewayClientCanceled(c, err) {
					markGatewayClientCanceledStatus(c)
					billLastObservedResponsesAttempt()
					return
				}
				if !service.ShouldSkipOpenAISchedulerFailureReport(err) {
					h.gatewayService.ReportOpenAIAccountScheduleResultWithModel(account.ID, openAIScheduleReportModel(account, selectionModel, result), false, nil)
				}
				// 续写尝试以普通错误结束：按最后一个有用量的续写中断尝试收费。
				billLastObservedResponsesAttempt()
				if streamCode, wroteStreamFallback, handled := h.handleOpenAIUpstreamStreamReadError(c, err, streamStarted); handled {
					reqLog.Warn("openai.forward_failed",
						zap.Int64("account_id", account.ID),
						zap.String("error_code", streamCode),
						zap.Bool("fallback_error_response_written", wroteStreamFallback),
						zap.Error(err),
					)
					return
				}
				upstreamErrorAlreadyCommunicated := openAIForwardErrorAlreadyCommunicated(c, writerSizeBeforeForward, err)
				wroteFallback := false
				if !upstreamErrorAlreadyCommunicated {
					wroteFallback = h.ensureForwardErrorResponse(c, streamStarted)
				}
				fields := []zap.Field{
					zap.Int64("account_id", account.ID),
					zap.Bool("fallback_error_response_written", wroteFallback),
					zap.Bool("upstream_error_response_already_written", upstreamErrorAlreadyCommunicated),
					zap.Error(err),
				}
				if shouldLogOpenAIForwardFailureAsWarn(c, wroteFallback) {
					reqLog.Warn("openai.forward_failed", fields...)
					return
				}
				reqLog.Error("openai.forward_failed", fields...)
				return
			}
		}
		if result != nil {
			if account.Type == service.AccountTypeOAuth {
				h.gatewayService.UpdateCodexUsageSnapshotFromHeaders(c.Request.Context(), account.ID, result.ResponseHeaders)
			}
			// Only genuine completions (err == nil && SucceededForScheduling)
			// report scheduler success; billable partial failures (err != nil
			// with ImageCount > 0) and nil results remain neutral while billing
			// runs independently below.
			if err == nil && result.SucceededForScheduling() {
				h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(selectionModel, result), true, result.FirstTokenMs)
			}
		}
		if result != nil && result.DuplicateSuppressed {
			reqLog.Info("openai.image_bridge_duplicate_suppressed",
				zap.Int64("account_id", account.ID),
				zap.Int("switch_count", switchCount),
			)
			return
		}
		if codexSystemBackgroundTurn {
			reqLog.Info("openai.codex_system_background_completed", zap.Int64("account_id", account.ID))
			return
		}
		if useCodexImageExtension && service.CodexImageGenerationToolCalled(c) {
			reqLog.Info("openai.codex_image_generation_extension_dispatched",
				zap.Int64("account_id", account.ID),
				zap.String("requested_model", reqModel),
				zap.String("image_model", channelMapping.MappedModel),
			)
			return
		}
		if useCodexImageExtension {
			reqLog.Info("openai.codex_image_orchestrator_text_completed",
				zap.Int64("account_id", account.ID),
				zap.String("requested_model", reqModel),
			)
			// The channel's text-to-image mapping describes the optional tool, not
			// the billing model for a turn where the orchestrator returned text.
			usageChannelMapping.ChannelID = 0
			usageChannelMapping.Mapped = false
			usageChannelMapping.MappedModel = reqModel
			usageChannelMapping.BillingModelSource = service.BillingModelSourceRequested
		}
		submitResponsesUsage(account, result, usageChannelMapping)
		reqLog.Debug("openai.request_completed",
			zap.Int64("account_id", account.ID),
			zap.Int("switch_count", switchCount),
		)
		return
	}
}

func isOpenAIRemoteCompactPath(c *gin.Context) bool {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return false
	}
	normalizedPath := strings.TrimRight(strings.TrimSpace(c.Request.URL.Path), "/")
	return strings.HasSuffix(normalizedPath, "/responses/compact")
}

func (h *OpenAIGatewayHandler) logOpenAIRemoteCompactOutcome(c *gin.Context, startedAt time.Time) {
	if !isOpenAIRemoteCompactPath(c) {
		return
	}

	var (
		ctx    = context.Background()
		path   string
		status int
	)
	if c != nil {
		if c.Request != nil {
			ctx = c.Request.Context()
			if c.Request.URL != nil {
				path = strings.TrimSpace(c.Request.URL.Path)
			}
		}
		if c.Writer != nil {
			status = c.Writer.Status()
		}
	}

	outcome := "failed"
	if status >= 200 && status < 300 {
		outcome = "succeeded"
	}
	latencyMs := time.Since(startedAt).Milliseconds()
	if latencyMs < 0 {
		latencyMs = 0
	}

	fields := []zap.Field{
		zap.String("component", "handler.openai_gateway.responses"),
		zap.Bool("remote_compact", true),
		zap.String("compact_outcome", outcome),
		zap.Int("status_code", status),
		zap.Int64("latency_ms", latencyMs),
		zap.String("path", path),
		zap.Bool("force_codex_cli", h != nil && h.cfg != nil && h.cfg.Gateway.ForceCodexCLI),
	}

	if c != nil {
		if userAgent := strings.TrimSpace(c.GetHeader("User-Agent")); userAgent != "" {
			fields = append(fields, zap.String("request_user_agent", userAgent))
		}
		if v, ok := c.Get(opsModelKey); ok {
			if model, ok := v.(string); ok && strings.TrimSpace(model) != "" {
				fields = append(fields, zap.String("request_model", strings.TrimSpace(model)))
			}
		}
		if v, ok := c.Get(opsAccountIDKey); ok {
			if accountID, ok := v.(int64); ok && accountID > 0 {
				fields = append(fields, zap.Int64("account_id", accountID))
			}
		}
		if c.Writer != nil {
			if upstreamRequestID := strings.TrimSpace(c.Writer.Header().Get("x-request-id")); upstreamRequestID != "" {
				fields = append(fields, zap.String("upstream_request_id", upstreamRequestID))
			} else if upstreamRequestID := strings.TrimSpace(c.Writer.Header().Get("X-Request-Id")); upstreamRequestID != "" {
				fields = append(fields, zap.String("upstream_request_id", upstreamRequestID))
			}
		}
	}

	log := logger.FromContext(ctx).With(fields...)
	if outcome == "succeeded" {
		log.Info("codex.remote_compact.succeeded")
		return
	}
	log.Warn("codex.remote_compact.failed")
}

// Messages handles Anthropic Messages API requests routed to OpenAI platform.
// POST /v1/messages (when group platform is OpenAI)
func (h *OpenAIGatewayHandler) Messages(c *gin.Context) {
	streamStarted := false
	defer h.recoverAnthropicMessagesPanic(c, &streamStarted)

	requestStart := time.Now()

	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.anthropicErrorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}

	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.anthropicErrorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(
		c,
		"handler.openai_gateway.messages",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)

	// 检查分组是否允许 /v1/messages 调度（Grok/国产分组豁免，见 helper 注释）
	if !allowOpenAICompatibleMessagesDispatch(c, apiKey) {
		h.anthropicErrorResponse(c, http.StatusForbidden, "permission_error",
			"This group does not allow /v1/messages dispatch")
		return
	}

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
		h.anthropicErrorResponse(c, status, "invalid_request_error", message)
		return
	}
	if len(body) == 0 {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	if !gjson.ValidBytes(body) {
		logRequestBodyParseFailure(requestLogger(c, "handler.openai_gateway.count_tokens"), body, nil)
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}

	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || modelResult.String() == "" {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := modelResult.String()
	requestPlatform := openAICompatibleRequestPlatform(apiKey, c.Request.Context())
	routingModel := service.NormalizeOpenAICompatRequestedModel(reqModel)
	preferredMappedModel := resolveOpenAIMessagesDispatchMappedModel(c, apiKey, reqModel)
	reqStream := gjson.GetBytes(body, "stream").Bool()

	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))

	setOpsRequestContext(c, reqModel, reqStream)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(reqStream, false)))

	if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolAnthropicMessages, reqModel, body); decision != nil && !decision.AllowNextStage {
		h.anthropicSecurityAuditError(c, decision)
		return
	}

	// 解析渠道级模型映射
	channelMappingMsg, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, reqModel)

	// 绑定错误透传服务，允许 service 层在非 failover 错误场景复用规则。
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
		reqLog.Info("openai_messages.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.anthropicStreamingAwareError(c, status, code, message, streamStarted)
		return
	}

	// 余额模式在途预占（V03-R12），计费落库后释放；续写换号复用同一个预占。
	inflightDone, inflightErr := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription,
		tokenInflightEstimate(reqModel, body, service.InflightOpenAIMessagesServiceTier(c.GetHeader("anthropic-beta"), body)))
	if inflightErr != nil {
		reqLog.Info("openai_messages.inflight_reservation_rejected", zap.Error(inflightErr))
		status, code, message, retryAfter := billingErrorDetails(inflightErr)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.anthropicStreamingAwareError(c, status, code, message, streamStarted)
		return
	}
	defer inflightDone()

	sessionHash := h.gatewayService.GenerateSessionHash(c, body)
	promptCacheKey := h.gatewayService.ExtractSessionID(c, body)
	sessionHash, promptCacheKey = resolveOpenAIMessagesMetadataSession(sessionHash, promptCacheKey, reqModel, body)
	if h.rejectIfCyberSessionBlocked(c, apiKey, body, reqModel, cyberBlockFormatAnthropic) {
		return
	}

	maxAccountSwitches := effectiveMaxAccountSwitches(c.Request.Context(), h.cfg, h.maxAccountSwitches)
	switchCount := 0
	teamWorkspaceSwitchCount := 0
	failedAccountIDs := make(map[int64]struct{})
	sameAccountRetryCount := make(map[int64]int)
	var lastFailoverErr *service.UpstreamFailoverError
	var oauth429FailoverState service.OpenAIOAuth429FailoverState
	effectiveMappedModel := preferredMappedModel

	for {
		if clientDisconnectedBeforeCommit(c) {
			return
		}
		currentRoutingModel := routingModel
		if effectiveMappedModel != "" {
			currentRoutingModel = effectiveMappedModel
		}
		currentRoutingModel = resolveChannelMappedAccountSelectionModel(currentRoutingModel, channelMappingMsg, true)
		reqLog.Debug("openai_messages.account_selecting", zap.Int("excluded_account_count", len(failedAccountIDs)))
		selection, scheduleDecision, err := h.gatewayService.SelectAccountWithSchedulerForCapability(
			c.Request.Context(),
			apiKey.GroupID,
			"", // no previous_response_id
			sessionHash,
			currentRoutingModel,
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
				reqLog.Info("openai_messages.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			reqLog.Warn("openai_messages.account_select_failed",
				zap.Error(err),
				zap.Int("excluded_account_count", len(failedAccountIDs)),
			)
			if len(failedAccountIDs) == 0 {
				if err != nil {
					// 永久配置诊断（404）优先于瞬时冷却提示；都未命中时保留 V02 的容量占用标记（V04 AC16）。
					cls := classifyOpenAINoAccountError(c, h.gatewayService, apiKey.GroupID, currentRoutingModel, reqModel, requestPlatform)
					diagnosis := classifySelectionFailureError(err, cls)
					if !diagnosis.ModelNotFound {
						markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
					}
					h.anthropicStreamingAwareError(c, diagnosis.Status, diagnosis.ErrType, diagnosis.Message, streamStarted)
					return
				}
			} else {
				if lastFailoverErr != nil {
					h.handleAnthropicFailoverExhausted(c, lastFailoverErr, streamStarted)
				} else {
					h.anthropicStreamingAwareError(c, http.StatusBadGateway, "api_error", "Upstream request failed", streamStarted)
				}
				return
			}
		}
		if selection == nil || selection.Account == nil {
			if lastFailoverErr.IsCredentialFailure() {
				h.handleAnthropicFailoverExhausted(c, lastFailoverErr, streamStarted)
				return
			}
			cls := classifyOpenAINoAccountError(c, h.gatewayService, apiKey.GroupID, currentRoutingModel, reqModel, requestPlatform)
			if !cls.ModelNotFound {
				markOpsRoutingCapacityLimited(c)
			}
			h.anthropicStreamingAwareError(c, cls.Status, cls.ErrType, cls.Message, streamStarted)
			return
		}
		account := selection.Account
		c.Set(openAITeamWorkspacePlatformContextKey, account.Platform)
		sessionHash = ensureOpenAIPoolModeSessionHash(sessionHash, account)
		reqLog.Debug("openai_messages.account_selected", zap.Int64("account_id", account.ID), zap.String("account_name", account.Name))
		_ = scheduleDecision
		setOpsSelectedAccount(c, account.ID, account.Platform)

		accountReleaseFunc, acquired := h.acquireResponsesAccountSlot(c, apiKey.GroupID, sessionHash, selection, reqStream, &streamStarted, reqLog)
		if !acquired {
			return
		}

		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		forwardStart := time.Now()
		writerSizeBeforeForward := c.Writer.Size()

		defaultMappedModel := strings.TrimSpace(effectiveMappedModel)
		// 应用渠道模型映射到请求体
		forwardBody := body
		if channelMappingMsg.Mapped {
			forwardBody = h.gatewayService.ReplaceModelInBody(body, channelMappingMsg.MappedModel)
		}
		result, err := func() (*service.OpenAIForwardResult, error) {
			defer func() {
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
			}()
			forwardCtx := withOpenAIReasoningEffortPolicyForRequest(c.Request.Context(), apiKey)
			return h.gatewayService.ForwardAsAnthropic(forwardCtx, c, account, forwardBody, promptCacheKey, defaultMappedModel)
		}()
		var cyberBlockBodyMsg []byte
		if service.GetOpsCyberPolicy(c) != nil {
			cyberBlockBodyMsg = body
		}
		h.recordCyberPolicyIfMarked(c, apiKey, account, subscription, reqModel, err != nil, cyberBlockBodyMsg, channelMappingMsg.ToUsageFields(reqModel, ""), service.HashUsageRequestPayload(body))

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
		if h.handleForwardRequestBodyMemoryOverload(c, err, streamStarted) {
			return
		}
		var chatStreamFailure *service.MessagesChatStreamIncompleteError
		if err != nil {
			if account.IsGrokOAuth() && c.Request.Context().Err() != nil {
				markGatewayClientCanceledStatus(c)
				return
			}
			if errors.As(err, &chatStreamFailure) {
				// Never replay a truncated Chat fallback. Account health and Ops
				// reflect the failure even when its observed use is billable.
				if !service.ShouldSkipOpenAISchedulerFailureReport(err) {
					h.gatewayService.ReportOpenAIAccountScheduleResultWithModel(account.ID, openAIScheduleReportModel(account, currentRoutingModel, result), false, nil)
				}
				service.MarkOpsStreamFailure(c, "api_error", "stream_usage_incomplete", "Upstream request failed", http.StatusBadGateway)
				wroteFallback := false
				if !chatStreamFailure.ClientDisconnected && c.Request.Context().Err() == nil {
					wroteFallback = h.ensureAnthropicErrorResponse(c, streamStarted)
				}
				reqLog.Warn("openai_messages.forward_failed",
					zap.Int64("account_id", account.ID),
					zap.Bool("fallback_error_response_written", wroteFallback),
					zap.Error(err),
				)
				if result == nil || !chatStreamFailure.ObservedUsage {
					return
				}
			} else if result != nil && result.ImageCount > 0 {
				reqLog.Warn("openai_messages.forward_partial_error_with_image_result",
					zap.Int64("account_id", account.ID),
					zap.Int("image_count", result.ImageCount),
					zap.Error(err),
				)
			} else {
				var failoverErr *service.UpstreamFailoverError
				if errors.As(err, &failoverErr) {
					appendBillableUsageAttemptFromFailover(c, account, reqModel, failoverErr)
					if isGatewayClientCanceled(c, err) {
						markGatewayClientCanceledStatus(c)
						return
					}
					if c.Writer.Size() != writerSizeBeforeForward {
						h.handleAnthropicFailoverExhausted(c, failoverErr, true)
						return
					}
					if failoverErr.ShouldReportAccountScheduleFailure() && !service.ShouldSkipOpenAISchedulerFailureReport(failoverErr) {
						h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(currentRoutingModel, nil), false, nil, failoverErr)
					}
					if grokCredentialStopsFailover(failoverErr) {
						h.handleAnthropicFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					// 池模式：同账号重试
					if retryLimit := sameAccountRetryLimit(c.Request.Context(), h.cfg, account, failoverErr); retryLimit > 0 &&
						!isGrokOAuth429BudgetFailure(account, failoverErr.StatusCode, &oauth429FailoverState) {
						if sameAccountRetryCount[account.ID] < retryLimit {
							sameAccountRetryCount[account.ID]++
							reqLog.Warn("openai_messages.pool_mode_same_account_retry",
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
					teamWorkspaceFailure := service.IsOpenAITeamWorkspaceDeactivated(failoverErr.StatusCode, failoverErr.ResponseBody) && strings.TrimSpace(account.GetChatGPTAccountID()) != ""
					if teamWorkspaceFailure && !h.gatewayService.IsOpenAITeamLinkedResolverEnabled(c.Request.Context()) {
						h.handleAnthropicFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					if teamWorkspaceSwitchCount >= 1 {
						h.handleAnthropicFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					if teamWorkspaceFailure {
						teamWorkspaceSwitchCount++
					}
					if switchCount >= maxAccountSwitches && !teamWorkspaceFailure {
						h.handleAnthropicFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					switchCount++
					if (isGrokOAuth429BudgetFailure(account, failoverErr.StatusCode, &oauth429FailoverState) || shouldRespectOAuth429StormStop(c.Request.Context(), h.cfg)) &&
						h.gatewayService.ShouldStopOpenAIOAuth429Failover(account, failoverErr.StatusCode, switchCount, &oauth429FailoverState) {
						h.handleAnthropicFailoverExhausted(c, failoverErr, streamStarted)
						return
					}
					failoverSwitchFields := appendSanitizedProxyLogFields([]zap.Field{
						zap.Int64("account_id", account.ID),
						zap.Int("upstream_status", failoverErr.StatusCode),
						zap.Int("switch_count", switchCount),
						zap.Int("max_switches", maxAccountSwitches),
					}, account)
					reqLog.Warn("openai_messages.upstream_failover_switching", failoverSwitchFields...)
					continue
				}
				if isGatewayClientCanceled(c, err) {
					markGatewayClientCanceledStatus(c)
					return
				}
				if !service.ShouldSkipOpenAISchedulerFailureReport(err) {
					h.gatewayService.ReportOpenAIAccountScheduleResultWithModel(account.ID, openAIScheduleReportModel(account, currentRoutingModel, result), false, nil)
				}
				wroteFallback := h.ensureAnthropicErrorResponse(c, streamStarted)
				reqLog.Warn("openai_messages.forward_failed",
					zap.Int64("account_id", account.ID),
					zap.Bool("fallback_error_response_written", wroteFallback),
					zap.Error(err),
				)
				return
			}
		}
		if err == nil && chatStreamFailure == nil && result != nil && result.SucceededForScheduling() {
			h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(currentRoutingModel, result), true, result.FirstTokenMs)
		}
		userAgent := c.GetHeader("User-Agent")
		clientIP := middleware2.SecurityClientIP(c)
		requestPayloadHash := service.HashUsageRequestPayload(body)
		inboundEndpoint := GetInboundEndpoint(c)
		// Use the endpoint from this attempt; another account may use a
		// different protocol after failover on the same Messages request.
		upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)
		if result != nil && result.UpstreamEndpoint != "" {
			upstreamEndpoint = result.UpstreamEndpoint
		}

		upstreamAttempts := usageUpstreamAttemptsSnapshot(c)
		// V03-R11 审计：在 gin.Context 有效时补齐只读审计字段。
		stampOpenAIUsageAudit(c, result)
		usageSessionID := service.ExtractClientSessionID(c)
		cyberBlocked := service.GetOpsCyberPolicy(c) != nil
		usageResult := result.CloneForUsageRecord(account)
		upstreamCostMultiplier := service.CloneDecimalSnapshot(account.UpstreamCostMultiplier)
		channelUsageFields := channelMappingMsg.ToUsageFields(reqModel, usageResult.UpstreamModel)
		requestedPublicModel := compositeRequestedPublicModel(apiKey, reqModel)
		clonedAttempts := service.CloneUsageUpstreamAttempts(upstreamAttempts)
		recordUsage := func(ctx context.Context) {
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
				RequestPayloadHash:     requestPayloadHash,
				APIKeyService:          h.apiKeyService,
				ChannelUsageFields:     channelUsageFields,
				RequestedPublicModel:   requestedPublicModel,
				UpstreamAttempts:       clonedAttempts,
				CyberBlocked:           cyberBlocked,
			}); err != nil {
				logger.L().With(
					zap.String("component", "handler.openai_gateway.messages"),
					zap.Int64("user_id", subject.UserID),
					zap.Int64("api_key_id", apiKey.ID),
					zap.Any("group_id", apiKey.GroupID),
					zap.String("model", reqModel),
					zap.Int64("account_id", account.ID),
				).Error("openai_messages.record_usage_failed", zap.Error(err))
			}
		}
		if chatStreamFailure != nil {
			h.submitMandatoryUsageRecordTask(c.Request.Context(), recordUsage)
			return
		}
		h.submitOpenAIUsageRecordTask(c.Request.Context(), usageResult, recordUsage)
		reqLog.Debug("openai_messages.request_completed",
			zap.Int64("account_id", account.ID),
			zap.Int("switch_count", switchCount),
		)
		return
	}
}

func resolveOpenAIMessagesMetadataSession(sessionHash, promptCacheKey, reqModel string, body []byte) (string, string) {
	// Anthropic metadata.user_id 只作为账号粘性信号。上游 GPT/Codex 缓存键
	// 交给 ForwardAsAnthropic 从 cache_control 或完整消息 digest 派生，避免
	// 固定 metadata key 压住后续 turn 的缓存滚动。
	if sessionHash != "" {
		return sessionHash, promptCacheKey
	}
	if userID := strings.TrimSpace(gjson.GetBytes(body, "metadata.user_id").String()); userID != "" {
		seed := reqModel + "-" + userID
		sessionHash = service.DeriveSessionHashFromSeed(seed)
	}
	return sessionHash, promptCacheKey
}

// anthropicErrorResponse writes an error in Anthropic Messages API format.
func (h *OpenAIGatewayHandler) anthropicErrorResponse(c *gin.Context, status int, errType, message string) {
	c.JSON(status, gin.H{
		"type": "error",
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}

// anthropicStreamingAwareError handles errors that may occur during streaming,
// using Anthropic SSE error format.
func (h *OpenAIGatewayHandler) anthropicStreamingAwareError(c *gin.Context, status int, errType, message string, streamStarted bool) {
	if streamStarted {
		flusher, ok := c.Writer.(http.Flusher)
		if ok {
			errPayload, _ := json.Marshal(gin.H{
				"type": "error",
				"error": gin.H{
					"type":    errType,
					"message": message,
				},
			})
			fmt.Fprintf(c.Writer, "event: error\ndata: %s\n\n", errPayload) //nolint:errcheck
			flusher.Flush()
		}
		return
	}
	h.anthropicErrorResponse(c, status, errType, message)
}

// handleAnthropicFailoverExhausted maps upstream failover errors to Anthropic format.
func (h *OpenAIGatewayHandler) handleAnthropicFailoverExhausted(c *gin.Context, failoverErr *service.UpstreamFailoverError, streamStarted bool) {
	if failoverErr.IsCredentialFailure() {
		writeGrokCredentialFailure(c, streamStarted, h.anthropicStreamingAwareError)
		return
	}
	if isOpenAITeamWorkspaceFailoverForContext(c, failoverErr, h.gatewayService.IsOpenAITeamLinkedResolverEnabled(c.Request.Context())) {
		h.anthropicStreamingAwareError(c, http.StatusServiceUnavailable, "team_workspace_deactivated", "OpenAI Team workspace is temporarily unavailable", streamStarted)
		return
	}
	status, errType, errMsg := h.mapUpstreamError(failoverErr.StatusCode)
	h.anthropicStreamingAwareError(c, status, errType, errMsg, streamStarted)
}

// ensureAnthropicErrorResponse writes a fallback Anthropic error if no response was written.
func (h *OpenAIGatewayHandler) ensureAnthropicErrorResponse(c *gin.Context, streamStarted bool) bool {
	if c == nil || c.Writer == nil {
		return false
	}
	if c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled) {
		markGatewayClientCanceledStatus(c)
		return false
	}
	if service.IsResponseCommitted(c) {
		return false
	}
	// Once a transformed upstream event has been emitted, HTTP status cannot be
	// changed.  End the Anthropic SSE stream with its protocol error event rather
	// than silently returning a partial 200 response.
	if c.Writer.Written() {
		streamStarted = true
	}
	h.anthropicStreamingAwareError(c, http.StatusBadGateway, "api_error", "Upstream request failed", streamStarted)
	return true
}

func (h *OpenAIGatewayHandler) validateFunctionCallOutputRequest(c *gin.Context, body []byte, reqLog *zap.Logger) bool {
	if !gjson.GetBytes(body, `input.#(type=="function_call_output")`).Exists() {
		return true
	}

	validation := service.ValidateFunctionCallOutputContextBytes(body)
	if !validation.HasFunctionCallOutput {
		return true
	}

	previousResponseID := gjson.GetBytes(body, "previous_response_id").String()
	if strings.TrimSpace(previousResponseID) != "" || validation.HasToolCallContext {
		return true
	}

	if validation.HasFunctionCallOutputMissingCallID {
		// v0.3.16: 只观测不拦截。上游是第三方中继（apikey 账号）时，其容忍度
		// 与我们这份预校验并不一致，拦截会把本可成功的请求变成 400，且发生在
		// 选号之前，既不重试也不计费（见 v0.3.15 事故：WS 被上游 1013 拒绝后
		// 客户端回退 HTTP，被此处拦下）。判定权交回上游。
		reqLog.Warn("openai.request_validation_observed",
			zap.String("reason", "function_call_output_missing_call_id"),
			zap.String("action", "pass_through"),
		)
		return true
	}
	if !validation.HasItemReferenceForAllCallIDs {
		reqLog.Warn("openai.request_validation_observed",
			zap.String("reason", "function_call_output_missing_item_reference"),
			zap.String("action", "pass_through"),
		)
	}
	return true
}

func normalizeCodexAutomationBootstrap(body []byte) ([]byte, bool) {
	if !mayContainCodexCallOutputCandidate(body, "automation_update") {
		return body, false
	}
	return normalizeCodexCallOutputBootstrap(body, isCodexAutomationCandidate, false)
}

func isCodexAutomationCandidate(item map[string]any) bool {
	if stringField(item, "type") != "function_call_output" ||
		stringField(item, "namespace") != "codex_app" ||
		stringField(item, "name") != "automation_update" {
		return false
	}
	output, ok := item["output"].(string)
	return ok && (validCodexAutomationBootstrap(output) || validCodexAutomationHeartbeat(output))
}

func validCodexAutomationBootstrap(value string) bool {
	normalized := strings.ReplaceAll(value, "\r\n", "\n")
	if strings.ContainsRune(normalized, '\r') {
		return false
	}
	lines := strings.Split(normalized, "\n")
	if len(lines) < 6 {
		return false
	}
	if _, ok := codexAutomationHeaderValue(lines[0], "Automation: "); !ok {
		return false
	}
	automationID, ok := codexAutomationHeaderValue(lines[1], "Automation ID: ")
	if !ok || !validCodexAutomationID(automationID) {
		return false
	}
	expectedMemory := "Automation memory: $CODEX_HOME/automations/" + automationID + "/memory.md"
	if lines[2] != expectedMemory {
		return false
	}
	lastRun, ok := codexAutomationHeaderValue(lines[3], "Last run: ")
	if !ok || !validCodexAutomationLastRun(lastRun) || lines[4] != "" {
		return false
	}
	return strings.TrimSpace(strings.Join(lines[5:], "\n")) != ""
}

func codexAutomationHeaderValue(line, prefix string) (string, bool) {
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	value := strings.TrimPrefix(line, prefix)
	return value, value != "" && strings.TrimSpace(value) == value
}

func validCodexAutomationID(value string) bool {
	if len(value) == 0 || len(value) > 128 || value == "." || value == ".." {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

func validCodexAutomationLastRun(value string) bool {
	if value == "never" {
		return true
	}
	separator := strings.LastIndex(value, " (")
	if separator <= 0 || !strings.HasSuffix(value, ")") {
		return false
	}
	runAt, err := time.Parse(time.RFC3339Nano, value[:separator])
	if err != nil {
		return false
	}
	epochMillis, err := strconv.ParseInt(value[separator+2:len(value)-1], 10, 64)
	return err == nil && runAt.UnixMilli() == epochMillis
}

// validCodexAutomationHeartbeat accepts only a complete automation heartbeat
// envelope: a single <heartbeat> root with exactly automation_id, a valid
// RFC3339Nano current_time_iso and non-empty instructions. Duplicate, nested,
// attributed or unknown children are rejected; the caller still has to prove
// the item has no continuation or call anchors.
func validCodexAutomationHeartbeat(value string) bool {
	decoder := xml.NewDecoder(strings.NewReader(value))
	var rootSeen, automationIDSeen bool
	var childName string
	var childText bytes.Buffer
	fields := make(map[string]string)
	depth := 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			id := fields["automation_id"]
			timestamp, hasTime := fields["current_time_iso"]
			instructions, hasInstructions := fields["instructions"]
			// The PRD requires the full envelope, unlike upstream's legacy
			// automation_id-only heartbeat.
			if !hasTime || !hasInstructions {
				return false
			}
			if _, err := time.Parse(time.RFC3339Nano, timestamp); err != nil || strings.TrimSpace(instructions) == "" {
				return false
			}
			return rootSeen && automationIDSeen && depth == 0 &&
				strings.TrimSpace(id) == id && validCodexAutomationID(id)
		}
		if err != nil {
			return false
		}
		switch current := token.(type) {
		case xml.StartElement:
			depth++
			if current.Name.Space != "" || len(current.Attr) != 0 || depth > 2 {
				return false
			}
			if depth == 1 {
				if rootSeen || current.Name.Local != "heartbeat" {
					return false
				}
				rootSeen = true
			} else {
				childName = current.Name.Local
				switch childName {
				case "automation_id", "current_time_iso", "instructions":
				default:
					return false
				}
				if _, duplicate := fields[childName]; duplicate {
					return false
				}
				childText.Reset()
			}
		case xml.EndElement:
			if current.Name.Space != "" {
				return false
			}
			if depth == 2 {
				fields[childName] = childText.String()
				automationIDSeen = automationIDSeen || childName == "automation_id"
			}
			depth--
			if depth < 0 {
				return false
			}
		case xml.CharData:
			if depth == 2 {
				_, _ = childText.Write(current)
			} else if len(bytes.TrimSpace(current)) != 0 {
				return false
			}
		case xml.Comment, xml.ProcInst, xml.Directive:
			return false
		}
	}
}

func normalizeCodexDelegationBootstrap(body []byte) ([]byte, bool) {
	if !mayContainCodexCallOutputCandidate(body, "create_thread", "send_message_to_thread") {
		return body, false
	}
	// 已有任务通过 send_message_to_thread 唤醒时会携带 previous_response_id；
	// 完整历史回放还会带有已配对的调用项。delegation 仍是客户端注入的用户输入，
	// 不属于这些历史调用的结果，因此允许它与可明确配对的唯一历史上下文共存。
	return normalizeCodexCallOutputBootstrap(body, isCodexDelegationCandidate, true)
}

// mayContainCodexCallOutputCandidate is a necessary condition for a bootstrap
// candidate, checked before the full uniqueness scan and decode. The type and
// tool name are JSON strings that appear literally unless a \u escape spells
// their letters. Without either, normalization cannot change the body.
func mayContainCodexCallOutputCandidate(body []byte, toolNames ...string) bool {
	if bytes.Contains(body, []byte(`\u`)) {
		return true
	}
	if !bytes.Contains(body, []byte("function_call_output")) {
		return false
	}
	for _, name := range toolNames {
		if bytes.Contains(body, []byte(name)) {
			return true
		}
	}
	return false
}

func normalizeCodexCallOutputBootstrap(body []byte, isCandidate func(map[string]any) bool, allowHistoricalContext bool) ([]byte, bool) {
	if !hasUniqueJSONMembers(body) {
		return body, false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var request map[string]any
	if err := decoder.Decode(&request); err != nil {
		return body, false
	}
	if previousResponseID, exists := request["previous_response_id"]; exists {
		value, ok := previousResponseID.(string)
		if !ok || (!allowHistoricalContext && strings.TrimSpace(value) != "") {
			return body, false
		}
	}
	input, ok := request["input"].([]any)
	if !ok {
		return body, false
	}

	// Candidate outputs carry client-injected user text, not historical call
	// results. Delegation may coexist with historical anchors, but only when
	// every call/reference anchor is paired by a non-empty ID and exactly one
	// candidate is present: an unpaired anchor or a second candidate would make
	// the conversion ambiguous. Automation keeps the bootstrap-only boundary.
	// Responses built-ins follow the *_call / *_call_output naming convention,
	// so classify by the wire type shape instead of maintaining an incomplete
	// allowlist.
	candidateCount := 0
	for _, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ := stringField(item, "type")
		if isCandidate(item) {
			candidateCount++
			callIDValue, exists := item["call_id"]
			callID, isString := callIDValue.(string)
			if exists && (!isString || strings.TrimSpace(callID) != "") {
				return body, false
			}
			continue
		}
		if typ == "item_reference" {
			if allowHistoricalContext && strings.TrimSpace(stringField(item, "id")) != "" {
				continue
			}
			return body, false
		}
		if strings.HasSuffix(typ, "_call") || isResponsesCallOutputType(typ) {
			if allowHistoricalContext && strings.TrimSpace(stringField(item, "call_id")) != "" {
				continue
			}
			return body, false
		}
	}
	if allowHistoricalContext && candidateCount != 1 {
		return body, false
	}

	changed := false
	for i, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok || !isCandidate(item) {
			continue
		}
		output, ok := item["output"].(string)
		if !ok {
			continue
		}
		input[i] = map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{map[string]any{
				"type": "input_text",
				"text": output,
			}},
		}
		changed = true
	}
	if !changed {
		return body, false
	}
	normalized, err := json.Marshal(request)
	if err != nil {
		return body, false
	}
	return normalized, true
}

func hasUniqueJSONMembers(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if !consumeUniqueJSONValue(decoder) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

func consumeUniqueJSONValue(decoder *json.Decoder) bool {
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}

	switch delim {
	case '{':
		members := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return false
			}
			key, ok := keyToken.(string)
			if !ok {
				return false
			}
			if _, duplicate := members[key]; duplicate {
				return false
			}
			members[key] = struct{}{}
			if !consumeUniqueJSONValue(decoder) {
				return false
			}
		}
		end, err := decoder.Token()
		return err == nil && end == json.Delim('}')
	case '[':
		for decoder.More() {
			if !consumeUniqueJSONValue(decoder) {
				return false
			}
		}
		end, err := decoder.Token()
		return err == nil && end == json.Delim(']')
	default:
		return false
	}
}

func isResponsesCallOutputType(typ string) bool {
	return strings.HasSuffix(typ, "_call_output") || typ == "tool_search_output"
}

func isCodexDelegationCandidate(item map[string]any) bool {
	if stringField(item, "type") != "function_call_output" ||
		!isCodexDelegationTool(stringField(item, "namespace"), stringField(item, "name")) {
		return false
	}
	output, ok := item["output"].(string)
	return ok && validCodexDelegationEnvelope(output)
}

func stringField(item map[string]any, key string) string {
	value, _ := item[key].(string)
	return value
}

func isCodexDelegationTool(namespace, name string) bool {
	return (namespace == "codex_app" || namespace == "codex_tui") &&
		(name == "create_thread" || name == "send_message_to_thread")
}

func validCodexDelegationEnvelope(value string) bool {
	decoder := xml.NewDecoder(strings.NewReader(value))
	var rootSeen, sourceSeen, inputSeen bool
	var childName string
	var childText bytes.Buffer
	depth := 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return rootSeen && depth == 0 && sourceSeen && inputSeen
		}
		if err != nil {
			return false
		}
		switch current := token.(type) {
		case xml.StartElement:
			depth++
			if current.Name.Space != "" || len(current.Attr) != 0 || (depth == 1 && current.Name.Local != "codex_delegation") || depth > 2 {
				return false
			}
			if depth == 1 {
				if rootSeen {
					return false
				}
				rootSeen = true
				continue
			}
			if current.Name.Local != "source_thread_id" && current.Name.Local != "input" {
				return false
			}
			childName = current.Name.Local
			childText.Reset()
		case xml.EndElement:
			if current.Name.Space != "" {
				return false
			}
			if depth == 2 {
				if current.Name.Local != childName || strings.TrimSpace(childText.String()) == "" {
					return false
				}
				if childName == "source_thread_id" {
					if sourceSeen {
						return false
					}
					sourceSeen = true
				} else {
					if inputSeen {
						return false
					}
					inputSeen = true
				}
				childName = ""
			}
			depth--
			if depth < 0 {
				return false
			}
		case xml.CharData:
			if depth == 2 {
				_, _ = childText.Write(current)
			} else if len(bytes.TrimSpace(current)) != 0 {
				return false
			}
		case xml.Comment:
			return false
		case xml.ProcInst, xml.Directive:
			return false
		}
	}
}

func (h *OpenAIGatewayHandler) acquireResponsesUserSlot(
	c *gin.Context,
	userID int64,
	userConcurrency int,
	reqStream bool,
	streamStarted *bool,
	reqLog *zap.Logger,
) (func(), bool) {
	ctx := c.Request.Context()
	userReleaseFunc, err := h.concurrencyHelper.AcquireUserSlotWithWait(c, userID, userConcurrency, reqStream, streamStarted)
	if err != nil {
		reqLog.Warn("openai.user_slot_acquire_failed", zap.Error(err))
		h.handleConcurrencyError(c, err, "user", *streamStarted)
		return nil, false
	}
	return wrapReleaseOnDone(ctx, userReleaseFunc), true
}

func (h *OpenAIGatewayHandler) acquireResponsesAccountSlot(
	c *gin.Context,
	groupID *int64,
	sessionHash string,
	selection *service.AccountSelectionResult,
	reqStream bool,
	streamStarted *bool,
	reqLog *zap.Logger,
) (func(), bool) {
	if selection == nil || selection.Account == nil {
		markOpsRoutingCapacityLimited(c)
		h.handleStreamingAwareError(c, http.StatusServiceUnavailable, "api_error", "No available accounts", *streamStarted)
		return nil, false
	}

	ctx := c.Request.Context()
	account := selection.Account
	if selection.Acquired {
		return wrapReleaseOnDone(ctx, selection.ReleaseFunc), true
	}
	if selection.WaitPlan == nil {
		markOpsRoutingCapacityLimited(c)
		h.handleStreamingAwareError(c, http.StatusServiceUnavailable, "api_error", "No available accounts", *streamStarted)
		return nil, false
	}

	fastReleaseFunc, fastAcquired, err := h.concurrencyHelper.TryAcquireAccountSlot(
		ctx,
		account.ID,
		selection.WaitPlan.MaxConcurrency,
	)
	if err != nil {
		reqLog.Warn("openai.account_slot_quick_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		h.handleConcurrencyError(c, err, "account", *streamStarted)
		return nil, false
	}
	if fastAcquired {
		if err := h.gatewayService.BindStickySession(ctx, groupID, sessionHash, account.ID); err != nil {
			reqLog.Warn("openai.bind_sticky_session_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		}
		return wrapReleaseOnDone(ctx, fastReleaseFunc), true
	}

	canWait, counted, waitErr := h.concurrencyHelper.TryIncrementAccountWaitCount(ctx, account.ID, selection.WaitPlan.MaxWaiting)
	if waitErr != nil {
		reqLog.Warn("openai.account_wait_counter_increment_failed", zap.Int64("account_id", account.ID), zap.Error(waitErr))
	} else if !canWait {
		reqLog.Info("openai.account_wait_queue_full",
			zap.Int64("account_id", account.ID),
			zap.Int("max_waiting", selection.WaitPlan.MaxWaiting),
		)
		h.handleStreamingAwareErrorWithCode(c, http.StatusTooManyRequests, "rate_limit_error", gatewayQueueFullCode, "Too many pending requests, please retry later", *streamStarted)
		return nil, false
	}

	accountWaitCounted := counted
	releaseWait := func() {
		if accountWaitCounted {
			h.concurrencyHelper.DecrementAccountWaitCount(ctx, account.ID)
			accountWaitCounted = false
		}
	}
	defer releaseWait()

	accountReleaseFunc, err := h.concurrencyHelper.AcquireAccountSlotWithWaitTimeout(
		c,
		account.ID,
		selection.WaitPlan.MaxConcurrency,
		selection.WaitPlan.Timeout,
		reqStream,
		streamStarted,
	)
	if err != nil {
		reqLog.Warn("openai.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		h.handleConcurrencyError(c, err, "account", *streamStarted)
		return nil, false
	}

	// Slot acquired: no longer waiting in queue.
	releaseWait()
	if err := h.gatewayService.BindStickySession(ctx, groupID, sessionHash, account.ID); err != nil {
		reqLog.Warn("openai.bind_sticky_session_failed", zap.Int64("account_id", account.ID), zap.Error(err))
	}
	return wrapReleaseOnDone(ctx, accountReleaseFunc), true
}

// ResponsesWebSocket handles OpenAI Responses API WebSocket ingress endpoint
// GET /openai/v1/responses (Upgrade: websocket)
func (h *OpenAIGatewayHandler) ResponsesWebSocket(c *gin.Context) {
	h.ResponsesWebSocketWithCompositeRouting(c, nil)
}

func (h *OpenAIGatewayHandler) ResponsesWebSocketWithCompositeRouting(c *gin.Context, resolve func(context.Context, *service.APIKey, string, string) (context.Context, error)) {
	if apiKey, ok := middleware2.GetAPIKeyFromContext(c); ok && rejectSystemOneOnlyPlatform(c, apiKey, h.errorResponse) {
		return
	}
	if !isOpenAIWSUpgradeRequest(c.Request) {
		h.errorResponse(c, http.StatusUpgradeRequired, "invalid_request_error", "WebSocket upgrade required (Upgrade: websocket)")
		return
	}
	setOpenAIClientTransportWS(c)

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
		"handler.openai_gateway.responses_ws",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
		zap.Bool("openai_ws_mode", true),
	)
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}
	reqLog.Info("openai.websocket_ingress_started")
	clientIP := middleware2.SecurityClientIP(c)
	userAgent := strings.TrimSpace(c.GetHeader("User-Agent"))

	// Keep downstream Codex WebSocket frames uncompressed. Some entry proxies and
	// clients advertise permessage-deflate but close the tunnel before the first
	// response.create frame is delivered. Disabling negotiation avoids that
	// fragile hop while preserving the WebSocket protocol itself.
	wsConn, err := coderws.Accept(c.Writer, c.Request, &coderws.AcceptOptions{
		CompressionMode: coderws.CompressionDisabled,
	})
	if err != nil {
		reqLog.Warn("openai.websocket_accept_failed",
			zap.Error(err),
			zap.String("client_ip", clientIP),
			zap.String("request_user_agent", userAgent),
			zap.String("upgrade_header", strings.TrimSpace(c.GetHeader("Upgrade"))),
			zap.String("connection_header", strings.TrimSpace(c.GetHeader("Connection"))),
			zap.String("sec_websocket_version", strings.TrimSpace(c.GetHeader("Sec-WebSocket-Version"))),
			zap.Bool("has_sec_websocket_key", strings.TrimSpace(c.GetHeader("Sec-WebSocket-Key")) != ""),
		)
		return
	}
	defer func() {
		_ = wsConn.CloseNow()
	}()
	wsConn.SetReadLimit(service.ResolveOpenAIWSClientReadLimitBytes(h.cfg))

	// Capture client/server lifecycle BEFORE deriving the WS ingress capacity
	// lease context so bounded downstream terminal writes survive lease loss
	// while still honoring real client disconnect / server shutdown (V12-R38).
	clientLifecycleCtx := c.Request.Context()
	ctx := clientLifecycleCtx
	maxIngressConns := 0
	if h.cfg != nil {
		maxIngressConns = h.cfg.Gateway.OpenAIWS.MaxIngressConnectionsPerAPIKey
	}
	if maxIngressConns > 0 {
		leaseCtx, releaseLease, leaseAcquired, leaseErr := h.concurrencyHelper.AcquireOpenAIWSIngressLease(clientLifecycleCtx, apiKey.ID, maxIngressConns)
		if leaseErr != nil {
			reqLog.Warn("openai.websocket_ingress_lease_acquire_failed",
				zap.Int64("api_key_id", apiKey.ID),
				zap.Int("max_ingress_connections", maxIngressConns),
				zap.Error(leaseErr),
			)
			closeOpenAIClientWS(wsConn, coderws.StatusTryAgainLater, "websocket ingress capacity unavailable, please retry later")
			return
		}
		if !leaseAcquired {
			reqLog.Warn("openai.websocket_ingress_connection_limit_exceeded",
				zap.Int64("api_key_id", apiKey.ID),
				zap.Int("max_ingress_connections", maxIngressConns),
			)
			closeOpenAIClientWS(wsConn, coderws.StatusTryAgainLater, "too many concurrent websocket connections for this api key")
			return
		}
		if releaseLease != nil {
			defer releaseLease()
		}
		ctx = leaseCtx
		c.Request = c.Request.WithContext(ctx)
	}

	var clientWSClosed atomic.Bool
	closeClientWSOnce := func(status coderws.StatusCode, reason string) {
		if clientWSClosed.CompareAndSwap(false, true) {
			closeOpenAIClientWS(wsConn, status, reason)
		}
	}
	closeClientWSFailoverExhaustedOnce := func(failoverErr *service.UpstreamFailoverError) {
		if clientWSClosed.CompareAndSwap(false, true) {
			closeOpenAIWSFailoverExhausted(c, wsConn, failoverErr)
		}
	}
	var releaseAccountSlotFn func()
	// Centralized ingress control-plane abort classification (V12-R38 / R65 / R102):
	// checks BOTH err and context.Cause(ctx) for preemption and lease loss BEFORE
	// ordinary error handling, retries, scheduler failure reporting, or closes.
	handleIngressControlAbort := func(stage string, accountID int64, activeModel string, err error, terminalAlreadyWritten ...bool) bool {
		terminalWritten := service.OpenAIWSTerminalEventWritten(err)
		if len(terminalAlreadyWritten) > 0 && terminalAlreadyWritten[0] {
			terminalWritten = true
		}
		if service.IsOpenAIWSSessionPreempted(ctx, err) {
			if releaseAccountSlotFn != nil {
				releaseAccountSlotFn()
			}
			reqLog.Info("openai.websocket_ingress_preempted",
				zap.Int64("account_id", accountID),
				zap.String("stage", stage),
			)
			clientWSClosed.Store(true)
			return true
		}
		if service.IsOpenAIWSIngressLeaseLost(ctx, err) {
			if releaseAccountSlotFn != nil {
				releaseAccountSlotFn()
			}
			reqLog.Warn("openai.websocket_ingress_lease_lost",
				zap.Int64("account_id", accountID),
				zap.Int64("api_key_id", apiKey.ID),
				zap.String("stage", stage),
			)
			if !service.OpenAIWSClientAlreadyClosed(err) {
				if stage != "read_first_message" && !terminalWritten && !clientWSClosed.Load() {
					writeOpenAIWSIngressLeaseLostFailedEvent(clientLifecycleCtx, wsConn, activeModel)
				}
				closeClientWSOnce(coderws.StatusTryAgainLater, "websocket ingress capacity lease lost; please reconnect")
			} else {
				clientWSClosed.Store(true)
			}
			return true
		}
		return false
	}

	firstMessageTimeout := service.ResolveOpenAIWSClientFirstMessageTimeout(h.cfg)
	msgType, firstMessage, err := service.ReadOpenAIWSClientMessage(
		ctx,
		wsConn,
		firstMessageTimeout,
		coderws.StatusPolicyViolation,
		"missing first response.create message",
	)
	if err != nil {
		if handleIngressControlAbort("read_first_message", 0, "", err) {
			return
		}
		closeStatus, closeReason := summarizeWSCloseErrorForLog(err)
		reqLog.Warn("openai.websocket_read_first_message_failed",
			zap.String("error", sanitizeProxyErrorForLog(err, nil)),
			zap.String("client_ip", clientIP),
			zap.String("close_status", closeStatus),
			zap.String("close_reason", sanitizeWSCloseReasonForLog(closeReason, nil)),
			zap.Duration("read_timeout", firstMessageTimeout),
		)
		closeClientWSOnce(coderws.StatusPolicyViolation, "missing first response.create message")
		return
	}
	if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
		closeOpenAIClientWS(wsConn, coderws.StatusPolicyViolation, "unsupported websocket message type")
		return
	}
	if !gjson.ValidBytes(firstMessage) {
		closeOpenAIClientWS(wsConn, coderws.StatusPolicyViolation, "invalid JSON payload")
		return
	}
	if turnMetadata := strings.TrimSpace(c.GetHeader("x-codex-turn-metadata")); turnMetadata != "" {
		firstMessage, err = service.AttachCodexTurnMetadata(firstMessage, turnMetadata)
		if err != nil {
			closeOpenAIClientWS(wsConn, coderws.StatusPolicyViolation, "invalid Codex turn metadata")
			return
		}
	}
	if compaction := service.ParseOpenAIWSCompactionContext(firstMessage, c.Request.Header); compaction.NativeResponses && !h.gatewayService.IsOpenAIRemoteCompactionV2Enabled(ctx) {
		writeOpenAIRemoteCompactionV2DisabledWSError(ctx, wsConn)
		closeOpenAIClientWS(wsConn, coderws.StatusTryAgainLater, "remote_compaction_v2_disabled")
		return
	}

	firstModelField := gjson.GetBytes(firstMessage, "model")
	if !firstModelField.Exists() || firstModelField.Type != gjson.String {
		closeClientWSOnce(coderws.StatusPolicyViolation, "model must be a non-empty string in first response.create payload")
		return
	}
	reqModel := strings.TrimSpace(firstModelField.String())
	if reqModel == "" {
		closeClientWSOnce(coderws.StatusPolicyViolation, "model is required in first response.create payload")
		return
	}
	if apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite {
		if resolve == nil {
			closeOpenAIClientWS(wsConn, coderws.StatusInternalError, "composite routing is unavailable")
			return
		}
		resolved, resolveErr := resolve(ctx, apiKey, reqModel, service.CompositeRouteEndpointResponses)
		if resolveErr != nil {
			status, message, reason := compositeGatewayError(resolveErr)
			writeCompositeWSRoutingError(ctx, wsConn, status, message, reason)
			return
		}
		platform, _ := service.ResolvedTargetPlatformFromContext(resolved)
		if platform == service.PlatformTypeSafe {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			writeCompositeWSRoutingError(ctx, wsConn, http.StatusNotFound, systemOneOnlyPlatformMessage, "")
			return
		}
		if !domain.UsesOpenAIGateway(platform) {
			writeCompositeWSRoutingError(ctx, wsConn, http.StatusBadRequest, "The resolved provider does not support Responses WebSocket", "")
			return
		}
		ctx = resolved
		c.Request = c.Request.WithContext(ctx)
	}
	previousResponseID := strings.TrimSpace(gjson.GetBytes(firstMessage, "previous_response_id").String())
	previousResponseIDKind := service.ClassifyOpenAIPreviousResponseIDKind(previousResponseID)
	if previousResponseID != "" && previousResponseIDKind == service.OpenAIPreviousResponseIDKindMessageID {
		closeOpenAIClientWS(wsConn, coderws.StatusPolicyViolation, "previous_response_id must be a response.id (resp_*), not a message id")
		return
	}
	reqLog = reqLog.With(
		zap.Bool("ws_ingress", true),
		zap.String("model", reqModel),
		zap.Bool("has_previous_response_id", previousResponseID != ""),
		zap.String("previous_response_id_kind", previousResponseIDKind),
	)
	setOpsRequestContext(c, reqModel, true)
	setOpsEndpointContext(c, "", int16(service.RequestTypeWSV2))

	if decision := h.checkSecurityAuditStage(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, reqModel, firstMessage, "first_turn"); decision != nil && !decision.AllowNextStage {
		writeSecurityAuditWSError(ctx, wsConn, decision)
		closeOpenAIClientWS(wsConn, securityAuditWSCloseStatus(decision), securityAuditWSCloseReason(decision))
		return
	}

	if service.IsImageGenerationPermissionIntentForPlatform("/v1/responses", reqModel, firstMessage, openAICompatibleRequestPlatform(apiKey, c.Request.Context())) && !service.GroupAllowsImageGeneration(apiKey.Group) {
		closeOpenAIClientWS(wsConn, coderws.StatusPolicyViolation, service.ImageGenerationPermissionMessage())
		return
	}

	// Use the same role/capability/execution classifier as HTTP. WebSocket is a
	// transport detail and must not turn a mapped background request into image
	// generation or reject a valid hosted-image user turn.
	codexRouteWS := h.gatewayService.ResolveCodexImageGenerationRoute(ctx, apiKey.GroupID, reqModel)
	if codexRouteWS.ConfigurationError != "" {
		closeOpenAIClientWS(wsConn, coderws.StatusInternalError, codexRouteWS.ConfigurationError)
		return
	}
	channelMappingWS := codexRouteWS.Mapping
	codexDecisionWS := service.CodexImageRequestDecision{Execution: service.CodexImageExecutionOrdinary}
	if codexRouteWS.Enabled {
		codexDecisionWS = service.ClassifyCodexImageRequest(reqModel, codexRouteWS.Mapping.MappedModel, firstMessage)
		reqLog.Info("openai.codex_image_route_classified",
			zap.String("request_role", string(codexDecisionWS.Role)),
			zap.String("execution", string(codexDecisionWS.Execution)),
			zap.Bool("has_metadata", codexDecisionWS.HasMetadata),
			zap.Bool("has_extension", codexDecisionWS.HasExtension),
			zap.Bool("has_hosted_image", codexDecisionWS.HasHostedImage),
			zap.Bool("legacy_fallback", codexDecisionWS.LegacyFallback),
			zap.String("requested_model", reqModel),
			zap.String("mapped_model", codexRouteWS.Mapping.MappedModel),
		)
	}
	if codexDecisionWS.IsImageExecution() && !service.GroupAllowsImageGeneration(apiKey.Group) {
		closeOpenAIClientWS(wsConn, coderws.StatusPolicyViolation, service.ImageGenerationPermissionMessage())
		return
	}
	selectionGroupIDWS := apiKey.GroupID
	if codexDecisionWS.UsesOrchestratorGroup() {
		selectionGroupIDWS = codexRouteWS.OrchestratorGroupID
	}
	wsForwardModel := reqModel
	if !codexDecisionWS.UsesOrchestratorGroup() {
		wsForwardModel = openAIChannelForwardModel(channelMappingWS, reqModel)
	}
	selectionModelWS := wsForwardModel
	codexImageExtensionCandidateWS := codexDecisionWS.Execution == service.CodexImageExecutionExtension
	codexSystemBackgroundTurnWS := codexDecisionWS.Execution == service.CodexImageExecutionTextBypass && service.IsCodexSystemBackgroundTurn(firstMessage)
	wsRouteFamily := string(codexDecisionWS.Execution)
	usageChannelMappingWS := channelMappingWS
	if codexDecisionWS.Execution == service.CodexImageExecutionTextBypass {
		usageChannelMappingWS.ChannelID = 0
		usageChannelMappingWS.Mapped = false
		usageChannelMappingWS.MappedModel = reqModel
		usageChannelMappingWS.BillingModelSource = service.BillingModelSourceRequested
	}
	c.Set(service.OpenAICodexImageGenerationExtensionContextKey, false)
	c.Set(service.OpenAICodexSystemBackgroundContextKey, codexSystemBackgroundTurnWS)
	isOpenAIImageModel := func(model string) bool {
		return service.IsImageGenerationIntent("/v1/responses", model, []byte(`{}`))
	}
	isOrdinaryNativeImage := func(payload []byte, model string, route service.CodexImageGenerationRoute) bool {
		if route.Enabled || !service.GroupAllowsImageGeneration(apiKey.Group) || isOpenAIImageModel(model) {
			return false
		}
		if route.Mapping.Mapped && isOpenAIImageModel(route.Mapping.MappedModel) {
			return false
		}
		return service.IsImageGenerationIntent("/v1/responses", model, payload)
	}
	isUnsupportedOrdinaryWSImage := func(payload []byte, model string, route service.CodexImageGenerationRoute) bool {
		if route.Enabled {
			decision := service.ClassifyCodexImageRequest(model, route.Mapping.MappedModel, payload)
			if decision.Execution != service.CodexImageExecutionOrdinary {
				return false
			}
		}
		if !service.GroupAllowsImageGeneration(apiKey.Group) {
			requestPlatform := openAICompatibleRequestPlatform(apiKey, c.Request.Context())
			if service.IsImageGenerationPermissionIntentForPlatform("/v1/responses", model, payload, requestPlatform) {
				return true
			}
			return route.Mapping.Mapped && service.IsImageGenerationPermissionIntentForPlatform("/v1/responses", route.Mapping.MappedModel, payload, requestPlatform)
		}
		if isOrdinaryNativeImage(payload, model, route) {
			return false
		}
		if service.IsImageGenerationIntent("/v1/responses", model, payload) {
			return true
		}
		return route.Mapping.Mapped && service.IsImageGenerationIntent("/v1/responses", route.Mapping.MappedModel, payload)
	}
	if isUnsupportedOrdinaryWSImage(firstMessage, reqModel, codexRouteWS) {
		reqLog.Info("openai.websocket_image_generation_unsupported",
			zap.Int("turn", 1),
			zap.String("mapped_model", channelMappingWS.MappedModel),
			zap.Bool("channel_mapped", channelMappingWS.Mapped),
		)
		writeOpenAIWSImageGenerationUnsupported(ctx, wsConn, reqModel)
		closeOpenAIClientWS(wsConn, coderws.StatusPolicyViolation, openAIWSImageGenerationUnsupportedMessage)
		return
	}
	classifyWSRouteFamily := func(payload []byte, model string) string {
		route := h.gatewayService.ResolveCodexImageGenerationRoute(ctx, apiKey.GroupID, model)
		if route.ConfigurationError != "" {
			return "invalid"
		}
		if !route.Enabled {
			if isOrdinaryNativeImage(payload, model, route) {
				return "native_hosted_image"
			}
			return string(service.CodexImageExecutionOrdinary)
		}
		return string(service.ClassifyCodexImageRequest(model, route.Mapping.MappedModel, payload).Execution)
	}

	var slotMu sync.Mutex
	var currentUserRelease func()
	var currentAccountRelease func()
	releaseAccountSlot := func() {
		slotMu.Lock()
		release := currentAccountRelease
		currentAccountRelease = nil
		slotMu.Unlock()
		if release != nil {
			release()
		}
	}
	releaseTurnSlots := func() {
		slotMu.Lock()
		accountRelease := currentAccountRelease
		currentAccountRelease = nil
		userRelease := currentUserRelease
		currentUserRelease = nil
		slotMu.Unlock()
		if accountRelease != nil {
			accountRelease()
		}
		if userRelease != nil {
			userRelease()
		}
	}
	// 必须尽早注册，确保任何 early return 都能释放已获取的并发槽位。
	releaseAccountSlotFn = releaseAccountSlot
	defer releaseTurnSlots()

	clientReader := service.NewOpenAIWSClientReader(wsConn)
	defer func() {
		_ = wsConn.CloseNow()
		clientReader.Wait()
	}()
	ctx = service.WithOpenAIWSClientReader(ctx, clientReader)
	c.Request = c.Request.WithContext(ctx)

	ensureUserSlotHeld := func(activeModel string) bool {
		slotMu.Lock()
		alreadyHeld := currentUserRelease != nil
		slotMu.Unlock()
		if alreadyHeld {
			return true
		}
		userReleaseFunc, userAcquired, err := h.concurrencyHelper.TryAcquireUserSlotForAPIKey(ctx, subject.UserID, subject.Concurrency, apiKey.ID)
		if err != nil {
			if handleIngressControlAbort("acquire_user_slot", 0, activeModel, err) {
				return false
			}
			reqLog.Warn("openai.websocket_user_slot_acquire_failed", zap.Error(err))
			closeClientWSOnce(coderws.StatusInternalError, "failed to acquire user concurrency slot")
			return false
		}
		if !userAcquired {
			if userReleaseFunc != nil {
				userReleaseFunc()
			}
			if handleIngressControlAbort("acquire_user_slot", 0, activeModel, nil) {
				return false
			}
			closeClientWSOnce(coderws.StatusTryAgainLater, "too many concurrent requests, please retry later")
			return false
		}
		if service.IsOpenAIWSIngressLeaseLost(ctx, nil) || service.IsOpenAIWSSessionPreempted(ctx, nil) {
			if userReleaseFunc != nil {
				userReleaseFunc()
			}
			handleIngressControlAbort("acquire_user_slot", 0, activeModel, nil)
			return false
		}
		slotMu.Lock()
		if currentUserRelease != nil {
			slotMu.Unlock()
			if userReleaseFunc != nil {
				userReleaseFunc()
			}
			return true
		}
		currentUserRelease = wrapReleaseOnDone(ctx, userReleaseFunc)
		slotMu.Unlock()
		return true
	}
	if !ensureUserSlotHeld(reqModel) {
		return
	}

	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	requestPlatform := openAICompatibleRequestPlatform(apiKey, c.Request.Context())
	if err := h.billingCacheService.CheckBillingEligibility(ctx, apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		if handleIngressControlAbort("billing_eligibility", 0, reqModel, err) {
			return
		}
		reqLog.Info("openai.websocket_billing_eligibility_check_failed", zap.Error(err))
		closeClientWSOnce(coderws.StatusPolicyViolation, "billing check failed")
		return
	}

	// 余额模式在途预占（V03-R12，会话级）：按首帧估算一次，会话期间续期；每轮计费任务接管引用，
	// 会话结束且所有轮次计费落库后释放。HTTP 回退路径从 c.Request 取 context，所以两处都更新。
	inflightCtx, inflightDone, inflightErr := reserveInflightBalanceCtx(ctx, h.billingCacheService, h.gatewayService, apiKey, subscription,
		tokenInflightEstimate(reqModel, firstMessage, service.InflightOpenAIServiceTier(firstMessage)))
	if inflightErr != nil {
		if handleIngressControlAbort("inflight_reservation", 0, reqModel, inflightErr) {
			return
		}
		reqLog.Info("openai.websocket_inflight_reservation_rejected", zap.Error(inflightErr))
		closeClientWSOnce(coderws.StatusPolicyViolation, "billing check failed")
		return
	}
	defer inflightDone()
	ctx = inflightCtx
	c.Request = c.Request.WithContext(ctx)

	sessionHash := h.gatewayService.GenerateSessionHashWithFallback(
		c,
		firstMessage,
		openAIWSIngressFallbackSessionSeed(subject.UserID, apiKey.ID, apiKey.GroupID),
	)
	ctx = service.WithOpenAIGuardianParentAffinity(ctx, c, firstMessage, reqModel)
	// The first response.create frame is available here: explicit IDs are
	// checked directly and body-derived sessions use the coarse scope gate.
	if cyberBlockKey := h.findBlockedCyberSessionForAPIKey(c, apiKey, firstMessage); cyberBlockKey != "" {
		writeCyberSessionBlockedWSError(ctx, wsConn)
		closeOpenAIClientWS(wsConn, coderws.StatusPolicyViolation, "session blocked by cyber-security policy")
		h.enqueueCyberSessionBlockedOpsEntry(c, apiKey, reqModel, cyberBlockKey)
		return
	}
	cyberBlockedThisConn := false
	cyberBlockPendingAfterFailover := false
	var cyberTurnBodiesMu sync.Mutex
	cyberTurnBodies := map[int][]byte{1: append([]byte(nil), firstMessage...)}
	setCyberTurnBody := func(turn int, payload []byte) {
		cyberTurnBodiesMu.Lock()
		cyberTurnBodies[turn] = append([]byte(nil), payload...)
		cyberTurnBodiesMu.Unlock()
	}
	takeCyberTurnBody := func(turn int) []byte {
		cyberTurnBodiesMu.Lock()
		body := cyberTurnBodies[turn]
		delete(cyberTurnBodies, turn)
		cyberTurnBodiesMu.Unlock()
		return body
	}
	applyWSChannelMapping := func(payload []byte, model string) ([]byte, error) {
		route := h.gatewayService.ResolveCodexImageGenerationRoute(ctx, apiKey.GroupID, model)
		if route.ConfigurationError != "" {
			return nil, errors.New(route.ConfigurationError)
		}
		mapping := route.Mapping
		if !mapping.Mapped {
			return payload, nil
		}
		decision := service.CodexImageRequestDecision{Execution: service.CodexImageExecutionOrdinary}
		if route.Enabled {
			decision = service.ClassifyCodexImageRequest(model, mapping.MappedModel, payload)
		}
		if decision.Execution != service.CodexImageExecutionOrdinary {
			return service.PrepareCodexImageRouteRequest(payload, model, mapping.MappedModel, decision)
		}
		return h.gatewayService.ReplaceModelInBody(payload, mapping.MappedModel), nil
	}
	type openAIWSAttemptDescriptor struct {
		payload                      []byte
		publicModel                  string
		previousResponseID           string
		codexRoute                   service.CodexImageGenerationRoute
		codexDecision                service.CodexImageRequestDecision
		channelMapping               service.ChannelMappingResult
		usageChannelMapping          service.ChannelMappingResult
		selectionGroupID             *int64
		selectionModel               string
		requiredCapability           service.OpenAIEndpointCapability
		selectionTransport           service.OpenAIUpstreamTransport
		useTokenCost                 bool
		previousResponseCanMove      bool
		canSwitchAccountSilently     bool
		codexImageExtensionCandidate bool
		codexSystemBackgroundTurn    bool
		ordinaryNativeImage          bool
		payloadHash                  string
	}
	buildAttemptDescriptor := func(payload []byte, publicModel string, precomputedRoute *service.CodexImageGenerationRoute) (openAIWSAttemptDescriptor, error) {
		model := strings.TrimSpace(publicModel)
		if model == "" {
			model = strings.TrimSpace(gjson.GetBytes(payload, "model").String())
		}
		if model == "" {
			model = reqModel
		}
		var route service.CodexImageGenerationRoute
		if precomputedRoute != nil {
			route = *precomputedRoute
		} else {
			route = h.gatewayService.ResolveCodexImageGenerationRoute(ctx, apiKey.GroupID, model)
		}
		if route.ConfigurationError != "" {
			return openAIWSAttemptDescriptor{}, errors.New(route.ConfigurationError)
		}
		decision := service.CodexImageRequestDecision{Execution: service.CodexImageExecutionOrdinary}
		if route.Enabled {
			decision = service.ClassifyCodexImageRequest(model, route.Mapping.MappedModel, payload)
		}
		selectionGroupID := apiKey.GroupID
		if decision.UsesOrchestratorGroup() {
			selectionGroupID = route.OrchestratorGroupID
		}
		forwardModel := model
		if !decision.UsesOrchestratorGroup() {
			forwardModel = openAIChannelForwardModel(route.Mapping, model)
		}
		usageMapping := route.Mapping
		if decision.Execution == service.CodexImageExecutionTextBypass {
			usageMapping.ChannelID = 0
			usageMapping.Mapped = false
			usageMapping.MappedModel = model
			usageMapping.BillingModelSource = service.BillingModelSourceRequested
		}
		prevID := strings.TrimSpace(gjson.GetBytes(payload, "previous_response_id").String())
		coverage := service.AnalyzeToolCallOutputContextCoverageBytes(payload)
		prevCanMove := !coverage.HasFunctionCallOutput || coverage.ContextCoversAllCallIDs
		ordinaryImg := isOrdinaryNativeImage(payload, model, route)
		codexExtCandidate := decision.Execution == service.CodexImageExecutionExtension
		codexSysBg := decision.Execution == service.CodexImageExecutionTextBypass && service.IsCodexSystemBackgroundTurn(payload)
		useTokenCost := !codexExtCandidate && decision.Execution != service.CodexImageExecutionHostedImage && !ordinaryImg && !service.IsImageGenerationIntentForPlatform("/v1/responses", model, payload, requestPlatform)
		transport := service.OpenAIUpstreamTransportResponsesWebsocketV2
		if requestPlatform == service.PlatformGrok {
			transport = service.OpenAIUpstreamTransportHTTPSSE
		}
		if prevID == "" && (codexExtCandidate || decision.Execution == service.CodexImageExecutionHostedImage || ordinaryImg) {
			transport = service.OpenAIUpstreamTransportAny
		}
		reqCap := service.OpenAIEndpointCapabilityChatCompletions
		if requestPlatform == service.PlatformOpenAI && service.IsExplicitImageGenerationIntent("/v1/responses", model, payload) {
			reqCap = service.OpenAIEndpointCapabilityResponses
		}
		return openAIWSAttemptDescriptor{
			payload:                      payload,
			publicModel:                  model,
			previousResponseID:           prevID,
			codexRoute:                   route,
			codexDecision:                decision,
			channelMapping:               route.Mapping,
			usageChannelMapping:          usageMapping,
			selectionGroupID:             selectionGroupID,
			selectionModel:               forwardModel,
			requiredCapability:           reqCap,
			selectionTransport:           transport,
			useTokenCost:                 useTokenCost,
			previousResponseCanMove:      prevCanMove,
			canSwitchAccountSilently:     prevID == "" && prevCanMove,
			codexImageExtensionCandidate: codexExtCandidate,
			codexSystemBackgroundTurn:    codexSysBg,
			ordinaryNativeImage:          ordinaryImg,
			payloadHash:                  service.HashUsageRequestPayload(payload),
		}, nil
	}

	excludedAccountIDs := map[int64]struct{}{}
	attemptDesc, descErr := buildAttemptDescriptor(firstMessage, reqModel, &codexRouteWS)
	if descErr != nil {
		closeClientWSOnce(coderws.StatusInternalError, descErr.Error())
		return
	}
	_ = selectionGroupIDWS
	_ = selectionModelWS
	_ = codexImageExtensionCandidateWS
	_ = codexSystemBackgroundTurnWS
	_ = usageChannelMappingWS
	_ = channelMappingWS

	preemptionArmed := false
	grokCredentialFailurePending := false
	var lastFailoverErr *service.UpstreamFailoverError
	// A failed first-turn HTTP/SSE bridge is still buffered: the client has seen
	// nothing yet. Keep one request-level OAuth 429 gate and the HTTP Responses
	// switch budget so the loop can retry a different account without a second write.
	oauth429FailoverState := service.OpenAIOAuth429FailoverState{}
	wsBridgeSwitchCount := 0
	wsBridgeMaxSwitches := effectiveMaxAccountSwitches(ctx, h.cfg, h.maxAccountSwitches)
	if wsBridgeMaxSwitches <= 0 {
		// Handlers built without gateway config still get a bounded budget.
		wsBridgeMaxSwitches = maxOpenAIWSSilentSwitchAttempts
	}
	for attempt := 1; attempt <= maxOpenAIWSSilentSwitchAttempts; attempt++ {
		// Ensure the previous account slot is released BEFORE selecting or
		// acquiring a new account, and ensure the logical user slot is held
		// (retained across pre-output failover or cleanly reacquired; V12-R73).
		releaseAccountSlot()
		if !ensureUserSlotHeld(attemptDesc.publicModel) {
			return
		}
		selection, scheduleDecision, err := h.gatewayService.SelectAccountWithSchedulerForCapability(
			ctx,
			attemptDesc.selectionGroupID,
			attemptDesc.previousResponseID,
			sessionHash,
			attemptDesc.selectionModel,
			excludedAccountIDs,
			attemptDesc.selectionTransport,
			attemptDesc.requiredCapability,
			false,
			attemptDesc.previousResponseCanMove,
			attemptDesc.useTokenCost,
			requestPlatform,
		)
		if err != nil && handleIngressControlAbort("select_account", 0, attemptDesc.publicModel, err) {
			return
		}
		if err != nil && attemptDesc.previousResponseID == "" && requestPlatform == service.PlatformOpenAI && attemptDesc.selectionTransport == service.OpenAIUpstreamTransportResponsesWebsocketV2 {
			// Prefer a reusable upstream WebSocket. If the group only has an
			// OpenAI-compatible Chat Completions account, allow the first turn to
			// select it and bridge the downstream Codex WebSocket through HTTP.
			selection, scheduleDecision, err = h.gatewayService.SelectAccountWithSchedulerForCapability(
				ctx,
				attemptDesc.selectionGroupID,
				attemptDesc.previousResponseID,
				sessionHash,
				attemptDesc.selectionModel,
				excludedAccountIDs,
				service.OpenAIUpstreamTransportAny,
				attemptDesc.requiredCapability,
				false,
				true,
				attemptDesc.useTokenCost,
				requestPlatform,
			)
			if err == nil {
				reqLog.Info("openai.websocket_account_http_fallback_selection")
			}
		}
		if err != nil {
			if handleIngressControlAbort("select_account", 0, attemptDesc.publicModel, err) {
				return
			}
			reqLog.Warn("openai.websocket_account_select_failed", zap.Error(err), zap.Int("silent_retry_attempt", attempt))
			if wsTeamBlocked(c) {
				writeOpenAITeamWorkspaceWSError(ctx, wsConn)
				closeClientWSOnce(coderws.StatusTryAgainLater, "team_workspace_deactivated")
				return
			}
			if grokCredentialFailurePending {
				closeGrokWSCredentialFailure(c, wsConn)
				return
			}
			if lastFailoverErr != nil {
				closeClientWSFailoverExhaustedOnce(lastFailoverErr)
				return
			}
			closeClientWSOnce(coderws.StatusTryAgainLater, "no available account")
			return
		}
		if selection == nil || selection.Account == nil {
			if handleIngressControlAbort("select_account_empty", 0, attemptDesc.publicModel, nil) {
				return
			}
			if grokCredentialFailurePending {
				closeGrokWSCredentialFailure(c, wsConn)
				return
			}
			if wsTeamBlocked(c) {
				writeOpenAITeamWorkspaceWSError(ctx, wsConn)
				closeClientWSOnce(coderws.StatusTryAgainLater, "team_workspace_deactivated")
				return
			}
			if lastFailoverErr != nil {
				closeClientWSFailoverExhaustedOnce(lastFailoverErr)
				return
			}
			closeClientWSOnce(coderws.StatusTryAgainLater, "no available account")
			return
		}

		account := selection.Account
		if !preemptionArmed {
			preemptCtx, cleanup, armed := h.gatewayService.BeginOpenAIWSIngressSessionPreemptionWithClient(ctx, c, account, firstMessage, wsConn)
			if armed {
				ctx = preemptCtx
				c.Request = c.Request.WithContext(ctx)
				preemptionArmed = true
				defer cleanup()
			}
		}
		useCodexImageExtensionWS := attemptDesc.codexImageExtensionCandidate
		c.Set(service.OpenAICodexImageGenerationExtensionContextKey, useCodexImageExtensionWS)
		c.Set(service.OpenAICodexSystemBackgroundContextKey, attemptDesc.codexSystemBackgroundTurn)
		wsFirstMessage := attemptDesc.payload
		if attemptDesc.channelMapping.Mapped {
			mappedBody, mapErr := applyWSChannelMapping(attemptDesc.payload, attemptDesc.publicModel)
			if mapErr != nil {
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
				closeClientWSOnce(coderws.StatusPolicyViolation, "invalid websocket request payload")
				return
			}
			wsFirstMessage = mappedBody
		}
		if attemptDesc.previousResponseID != "" && !scheduleDecision.StickyPreviousHit && attemptDesc.previousResponseCanMove {
			wsFirstMessage = service.RemovePreviousResponseIDFromBody(wsFirstMessage)
		}
		accountMaxConcurrency := account.Concurrency
		if selection.WaitPlan != nil && selection.WaitPlan.MaxConcurrency > 0 {
			accountMaxConcurrency = selection.WaitPlan.MaxConcurrency
		}
		accountReleaseFunc := selection.ReleaseFunc
		if !selection.Acquired {
			if selection.WaitPlan == nil {
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				if handleIngressControlAbort("acquire_account_slot", account.ID, attemptDesc.publicModel, nil) {
					return
				}
				closeClientWSOnce(coderws.StatusTryAgainLater, "account is busy, please retry later")
				return
			}
			fastReleaseFunc, fastAcquired, err := h.concurrencyHelper.TryAcquireAccountSlot(
				ctx,
				account.ID,
				selection.WaitPlan.MaxConcurrency,
			)
			if err != nil {
				if fastReleaseFunc != nil {
					fastReleaseFunc()
				}
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				if handleIngressControlAbort("acquire_account_slot", account.ID, attemptDesc.publicModel, err) {
					return
				}
				reqLog.Warn("openai.websocket_account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(err))
				closeClientWSOnce(coderws.StatusInternalError, "failed to acquire account concurrency slot")
				return
			}
			if !fastAcquired {
				if fastReleaseFunc != nil {
					fastReleaseFunc()
				}
				if accountReleaseFunc != nil {
					accountReleaseFunc()
				}
				if handleIngressControlAbort("acquire_account_slot", account.ID, attemptDesc.publicModel, nil) {
					return
				}
				closeClientWSOnce(coderws.StatusTryAgainLater, "account is busy, please retry later")
				return
			}
			accountReleaseFunc = fastReleaseFunc
		}
		if service.IsOpenAIWSIngressLeaseLost(ctx, nil) || service.IsOpenAIWSSessionPreempted(ctx, nil) {
			if accountReleaseFunc != nil {
				accountReleaseFunc()
			}
			handleIngressControlAbort("acquire_account_slot", account.ID, attemptDesc.publicModel, nil)
			return
		}
		slotMu.Lock()
		currentAccountRelease = wrapReleaseOnDone(ctx, accountReleaseFunc)
		slotMu.Unlock()
		token, _, err := h.gatewayService.GetRequestCredential(ctx, c, account)
		if err != nil {
			releaseAccountSlot()
			if handleIngressControlAbort("get_request_credential", account.ID, attemptDesc.publicModel, err) {
				return
			}
			if account.IsGrokOAuth() {
				if ctx.Err() != nil {
					return
				}
				if !oauth429FailoverState.GrokOAuth429FollowupPending() && shouldRetryGrokWSCredentialFailure(err, attempt, attemptDesc.canSwitchAccountSilently) {
					grokCredentialFailurePending = true
					excludedAccountIDs[account.ID] = struct{}{}
					continue
				}
				closeGrokWSCredentialFailure(c, wsConn)
				return
			}
			reqLog.Warn("openai.websocket_get_access_token_failed", zap.Int64("account_id", account.ID), zap.String("error", sanitizeProxyErrorForLog(err, account)))
			closeClientWSOnce(coderws.StatusInternalError, "failed to get access token")
			return
		}
		grokCredentialFailurePending = false
		if err := h.gatewayService.BindStickySession(ctx, attemptDesc.selectionGroupID, sessionHash, account.ID); err != nil {
			reqLog.Warn("openai.websocket_bind_sticky_session_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		}

		reqLog.Debug("openai.websocket_account_selected",
			zap.Int64("account_id", account.ID),
			zap.String("account_name", account.Name),
			zap.String("schedule_layer", scheduleDecision.Layer),
			zap.Int("candidate_count", scheduleDecision.CandidateCount),
			zap.Int("silent_retry_attempt", attempt),
		)

		wsProtocolDecision := h.gatewayService.ResolveOpenAIWSProtocol(account)
		explicitWSHTTPBridge := h.cfg != nil && h.cfg.Gateway.OpenAIWS.Enabled &&
			h.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled &&
			account.Platform == service.PlatformOpenAI &&
			account.ResolveOpenAIResponsesWebSocketV2Mode(h.cfg.Gateway.OpenAIWS.IngressModeDefault) == service.OpenAIWSIngressModeHTTPBridge
		if attemptDesc.previousResponseID == "" && wsProtocolDecision.Transport == service.OpenAIUpstreamTransportHTTPSSE && !explicitWSHTTPBridge {
			reqLog.Info("openai.websocket_account_http_transport_selected",
				zap.Int64("account_id", account.ID),
				zap.String("reason", wsProtocolDecision.Reason),
			)
			fb := h.tryFallbackOpenAIWebSocketIngressToHTTP(ctx, c, wsConn, reqLog, apiKey, account, attemptDesc.publicModel, wsFirstMessage, attemptDesc.usageChannelMapping)
			releaseAccountSlot()
			if fb.handled {
				clientWSClosed.Store(true)
				return
			}
			if handleIngressControlAbort("http_transport_fallback", account.ID, attemptDesc.publicModel, fb.abortErr, fb.terminalWritten) {
				return
			}
			handled, missingTerminal, bridgeFailoverErr := fb.handled, fb.missingTerminal, fb.failoverErr
			if missingTerminal && !oauth429FailoverState.GrokOAuth429FollowupPending() &&
				attemptDesc.canSwitchAccountSilently && ctx.Err() == nil && attempt < maxOpenAIWSSilentSwitchAttempts {
				h.gatewayService.ReportOpenAIAccountScheduleResultWithModel(account.ID, openAIScheduleReportModel(account, attemptDesc.selectionModel, nil), false, nil)
				excludedAccountIDs[account.ID] = struct{}{}
				continue
			}
			if !handled && wsTeamBlocked(c) && attempt == 1 && !oauth429FailoverState.GrokOAuth429FollowupPending() {
				excludedAccountIDs[account.ID] = struct{}{}
				continue
			}
			if !handled && wsTeamBlocked(c) {
				writeOpenAITeamWorkspaceWSError(ctx, wsConn)
				closeClientWSOnce(coderws.StatusTryAgainLater, "team_workspace_deactivated")
				return
			}
			if !handled && bridgeFailoverErr != nil {
				// The bridge failed before anything reached the client. Reuse the
				// HTTP Responses failover rules (account-scoped retry, one Grok
				// OAuth 429 follow-up, bounded switches) instead of going terminal.
				if h.continueOpenAIWebSocketHTTPBridgeFailover(
					ctx, c, wsConn, reqLog, account, bridgeFailoverErr,
					&oauth429FailoverState, wsBridgeSwitchCount, wsBridgeMaxSwitches, attempt, attemptDesc.canSwitchAccountSilently,
					attemptDesc.selectionModel,
				) {
					wsBridgeSwitchCount++
					excludedAccountIDs[account.ID] = struct{}{}
					continue
				}
				return
			}
			if !handled {
				closeClientWSOnce(coderws.StatusInternalError, "http upstream fallback failed")
			}
			return
		}

		completedWSTurns := 0
		var activeTurnModelMu sync.Mutex
		activeTurnModel := attemptDesc.publicModel
		setActiveTurnModel := func(m string) {
			if trimmed := strings.TrimSpace(m); trimmed != "" {
				activeTurnModelMu.Lock()
				activeTurnModel = trimmed
				activeTurnModelMu.Unlock()
			}
		}
		getActiveTurnModel := func() string {
			activeTurnModelMu.Lock()
			m := activeTurnModel
			activeTurnModelMu.Unlock()
			return m
		}
		maxReasoningEffort, reasoningEffortMappings, maxReasoningEffortOverLimit, _ := openAIReasoningEffortPolicyForRequest(c.Request.Context(), apiKey)
		// 零值语义（重要）：首轮准入由握手路径完成，passthrough 不调用 BeforeTurn，
		// 因此首轮保持零值并回退到 TurnStarted 记录的首轮开始时刻。后续 turn 在
		// response.create 写入上游前调用 BeforeTurn，按当时的利润门复核并冻结定价。
		type openAIWSTurnPricingSnapshot struct {
			pricingAt              time.Time
			upstreamCostMultiplier *decimal.Decimal
		}
		var turnPricingMu sync.Mutex
		turnPricingByTurn := make(map[int]openAIWSTurnPricingSnapshot)
		turnStartedAt := make(map[int]time.Time)
		firstTurnStartedAt := time.Now()
		hooks := &service.OpenAIWSIngressHooks{
			InitialRequestModel:         attemptDesc.publicModel,
			InitialTurnStartedAt:        firstTurnStartedAt,
			ClientLifecycleContext:      clientLifecycleCtx,
			MaxReasoningEffort:          maxReasoningEffort,
			ReasoningEffortMappings:     reasoningEffortMappings,
			MaxReasoningEffortOverLimit: maxReasoningEffortOverLimit,
			TurnStarted: func(turn int, startedAt time.Time) {
				if startedAt.IsZero() {
					return
				}
				turnPricingMu.Lock()
				turnStartedAt[turn] = startedAt
				turnPricingMu.Unlock()
			},
			BeforeRequest: func(turn int, payload []byte, originalModel string) ([]byte, error) {
				c.Set(securityAuditWSTurnContextKey, turn)
				setCyberTurnBody(turn, payload)
				if turn == 1 {
					if attemptDesc.publicModel != "" {
						setActiveTurnModel(attemptDesc.publicModel)
					} else {
						setActiveTurnModel(originalModel)
					}
				} else {
					setActiveTurnModel(originalModel)
				}
				// Connection-level cyber gate runs before any upstream write so
				// native and passthrough ingress both reject without side effects.
				if cyberBlockedThisConn && !h.cyberPolicyLogOnly(c, apiKey) {
					return nil, service.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, cyberSessionBlockedClientMsg, nil)
				}
				if turn == 1 {
					return payload, nil
				}
				if !gjson.ValidBytes(payload) {
					return nil, service.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", errors.New("invalid json"))
				}
				model := strings.TrimSpace(originalModel)
				if model == "" {
					model = strings.TrimSpace(gjson.GetBytes(payload, "model").String())
				}
				if model == "" {
					model = attemptDesc.publicModel
				}
				setActiveTurnModel(model)
				if apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite && model != reqModel {
					return nil, service.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "model changed; reconnect to resolve a new route", nil)
				}
				if turnFamily := classifyWSRouteFamily(payload, model); turnFamily != wsRouteFamily {
					reqLog.Info("openai.websocket_route_family_changed",
						zap.Int("turn", turn),
						zap.String("connection_family", wsRouteFamily),
						zap.String("turn_family", turnFamily),
					)
					return nil, service.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "request route changed; reconnect and retry", nil)
				}
				route := h.gatewayService.ResolveCodexImageGenerationRoute(ctx, apiKey.GroupID, model)
				if isUnsupportedOrdinaryWSImage(payload, model, route) {
					reqLog.Info("openai.websocket_image_generation_unsupported",
						zap.Int("turn", turn),
						zap.String("mapped_model", route.Mapping.MappedModel),
						zap.Bool("channel_mapped", route.Mapping.Mapped),
					)
					writeOpenAIWSImageGenerationUnsupported(ctx, wsConn, model)
					return nil, service.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, openAIWSImageGenerationUnsupportedMessage, nil)
				}
				mappedPayload, mapErr := applyWSChannelMapping(payload, model)
				if mapErr != nil {
					return nil, service.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", mapErr)
				}
				if decision := h.checkSecurityAuditStage(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, model, payload, "subsequent_turn"); decision != nil && !decision.AllowNextStage {
					writeSecurityAuditWSError(ctx, wsConn, decision)
					return nil, service.NewOpenAIWSClientCloseError(securityAuditWSCloseStatus(decision), securityAuditWSCloseReason(decision), nil)
				}
				return mappedPayload, nil
			},
			BeforeTurn: func(turn int) error {
				service.BeginOpsStreamTurn(c, turn)
				// turn==1 的会话屏蔽已由握手层检查覆盖；连接内 flag 只拦后续 turn。
				if cyberBlockedThisConn && !h.cyberPolicyLogOnly(c, apiKey) {
					return service.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, cyberSessionBlockedClientMsg, nil)
				}
				// 长连接跨峰谷/倍率刷新防护：每个 turn 按当前时刻重装利润门并复核
				// 当前账号，越线即要求客户端重连重选（连接绑定单一上游账号，无法中途换号）。
				turnCtx, turnAt := h.gatewayService.WithOpenAITurnPricingContext(ctx, apiKey.GroupID)
				admittedAccount, vetoed, reason := h.gatewayService.ProfitControlVetoLatest(turnCtx, account)
				if vetoed {
					reqLog.Info("openai.websocket_turn_profit_vetoed",
						zap.Int("turn", turn),
						zap.Int64("account_id", account.ID),
						zap.String("reason", reason),
					)
					return service.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "account is no longer eligible for this connection, please reconnect", nil)
				}
				var admittedMultiplier *decimal.Decimal
				if admittedAccount != nil {
					admittedMultiplier = service.CloneDecimalSnapshot(admittedAccount.UpstreamCostMultiplier)
				}
				turnPricingMu.Lock()
				turnPricingByTurn[turn] = openAIWSTurnPricingSnapshot{
					pricingAt:              turnAt,
					upstreamCostMultiplier: admittedMultiplier,
				}
				turnPricingMu.Unlock()
				if turn == 1 {
					return nil
				}
				// 防御式清理：避免异常路径下旧槽位覆盖导致泄漏。
				releaseTurnSlots()
				// 非首轮 turn 需要重新抢占并发槽位，避免长连接空闲占槽。
				userReleaseFunc, userAcquired, err := h.concurrencyHelper.TryAcquireUserSlotForAPIKey(ctx, subject.UserID, subject.Concurrency, apiKey.ID)
				if err != nil {
					return service.NewOpenAIWSClientCloseError(coderws.StatusInternalError, "failed to acquire user concurrency slot", err)
				}
				if !userAcquired {
					if userReleaseFunc != nil {
						userReleaseFunc()
					}
					if service.IsOpenAIWSIngressLeaseLost(ctx, nil) || service.IsOpenAIWSSessionPreempted(ctx, nil) {
						return context.Cause(ctx)
					}
					return service.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "too many concurrent requests, please retry later", nil)
				}
				accountReleaseFunc, accountAcquired, err := h.concurrencyHelper.TryAcquireAccountSlot(ctx, account.ID, accountMaxConcurrency)
				if err != nil {
					if userReleaseFunc != nil {
						userReleaseFunc()
					}
					return service.NewOpenAIWSClientCloseError(coderws.StatusInternalError, "failed to acquire account concurrency slot", err)
				}
				if !accountAcquired {
					if accountReleaseFunc != nil {
						accountReleaseFunc()
					}
					if userReleaseFunc != nil {
						userReleaseFunc()
					}
					if service.IsOpenAIWSIngressLeaseLost(ctx, nil) || service.IsOpenAIWSSessionPreempted(ctx, nil) {
						return context.Cause(ctx)
					}
					return service.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "account is busy, please retry later", nil)
				}
				if service.IsOpenAIWSIngressLeaseLost(ctx, nil) || service.IsOpenAIWSSessionPreempted(ctx, nil) {
					if accountReleaseFunc != nil {
						accountReleaseFunc()
					}
					if userReleaseFunc != nil {
						userReleaseFunc()
					}
					return context.Cause(ctx)
				}
				slotMu.Lock()
				currentUserRelease = wrapReleaseOnDone(ctx, userReleaseFunc)
				currentAccountRelease = wrapReleaseOnDone(ctx, accountReleaseFunc)
				slotMu.Unlock()
				return nil
			},
			AfterTurn: func(turn int, result *service.OpenAIForwardResult, turnErr error) {
				turnPricingMu.Lock()
				frozenPricing, hasFrozenPricing := turnPricingByTurn[turn]
				delete(turnPricingByTurn, turn)
				startedAt := turnStartedAt[turn]
				delete(turnStartedAt, turn)
				turnPricingMu.Unlock()
				if result != nil {
					if hasFrozenPricing && !frozenPricing.pricingAt.IsZero() {
						result.RequestStartedAt = frozenPricing.pricingAt
					} else if result.RequestStartedAt.IsZero() && !startedAt.IsZero() {
						result.RequestStartedAt = startedAt
					}
				}
				cyberBlockBody := takeCyberTurnBody(turn)
				// 每次 attempt 都清 cyber mark；failover 链结束前保留 recorded guard，
				// 避免同一逻辑 turn 换号后重复落风控。
				defer func() {
					clearCyberPolicyAttemptState(c, !cyberBlockPendingAfterFailover)
				}()
				if turnErr != nil && !service.OpenAIWSIngressTurnWroteDownstream(turnErr) {
					// Retain the logical user slot across pre-output silent account
					// retries (Turn 1 or subsequent turns; V12-R73). Release the
					// failed account slot immediately; defer releaseTurnSlots()
					// releases the user slot if the handler exits without retrying.
					releaseAccountSlot()
				} else {
					releaseTurnSlots()
				}
				turnRequestedModel := ""
				turnUpstreamModel := ""
				if result != nil {
					if model := strings.TrimSpace(result.Model); model != "" && (turn > 1 || attemptDesc.publicModel == "") {
						turnRequestedModel = model
					}
					turnUpstreamModel = strings.TrimSpace(result.UpstreamModel)
				}
				if turnRequestedModel == "" {
					if turn == 1 && attemptDesc.publicModel != "" {
						turnRequestedModel = attemptDesc.publicModel
					} else if captured := getActiveTurnModel(); captured != "" {
						turnRequestedModel = captured
					} else {
						turnRequestedModel = attemptDesc.publicModel
					}
				}
				if turnRequestedModel != "" {
					setActiveTurnModel(turnRequestedModel)
				}
				if turnUpstreamModel == "" {
					turnUpstreamModel = turnRequestedModel
				}
				turnUsageMapping := attemptDesc.usageChannelMapping
				if turnRequestedModel != attemptDesc.publicModel {
					turnRoute := h.gatewayService.ResolveCodexImageGenerationRoute(ctx, apiKey.GroupID, turnRequestedModel)
					if turnRoute.ConfigurationError == "" {
						turnUsageMapping = turnRoute.Mapping
					}
				}
				turnUsageFields := turnUsageMapping.ToUsageFields(turnRequestedModel, turnUpstreamModel)
				usageCostMultiplier := service.CloneDecimalSnapshot(account.UpstreamCostMultiplier)
				if hasFrozenPricing {
					usageCostMultiplier = service.CloneDecimalSnapshot(frozenPricing.upstreamCostMultiplier)
				}
				usageAccount := account
				if hasFrozenPricing || account.IsGrok() {
					// Keep an immutable per-turn account snapshot so billing uses the
					// exact profit-admitted UpstreamCostMultiplier (and Grok's turn-local
					// quota Extra) across sync and async usage recording.
					turnAccount := *account
					if hasFrozenPricing {
						turnAccount.UpstreamCostMultiplier = service.CloneDecimalSnapshot(usageCostMultiplier)
					}
					usageAccount = &turnAccount
				}
				cyberMarked := service.GetOpsCyberPolicy(c) != nil
				cyberPayloadHash := attemptDesc.payloadHash
				if len(cyberBlockBody) > 0 {
					cyberPayloadHash = service.HashUsageRequestPayload(cyberBlockBody)
				}
				h.recordCyberPolicyIfMarked(c, apiKey, usageAccount, subscription, turnRequestedModel, turnErr != nil, cyberBlockBody, turnUsageFields, cyberPayloadHash)
				cyberBlockedThisConn, cyberBlockPendingAfterFailover = advanceOpenAIWSCyberBlockState(
					cyberBlockedThisConn,
					cyberBlockPendingAfterFailover,
					cyberMarked && !h.cyberPolicyLogOnly(c, apiKey),
					turnErr,
				)
				if turnErr != nil {
					hasBillableImages := result != nil && result.ImageCount > 0
					hasBillableTokens := result != nil && (result.Usage.InputTokens > 0 ||
						result.Usage.ImageInputTokens > 0 ||
						result.Usage.OutputTokens > 0 ||
						result.Usage.CacheCreationInputTokens > 0 ||
						result.Usage.CacheReadInputTokens > 0)
					if !hasBillableImages && !hasBillableTokens {
						return
					}
					// cyber 命中时该 turn 的用量已由 recordCyberPolicyIfMarked(forwardErrored=true)
					// 按真实 token 记录，这里不再走下方 RecordUsage，避免同一 turn 双写/双扣费。
					if service.GetOpsCyberPolicy(c) != nil {
						return
					}
					if hasBillableImages {
						reqLog.Warn("openai.websocket_partial_error_with_image_result",
							zap.Int64("account_id", account.ID),
							zap.Int("image_count", result.ImageCount),
							zap.String("error", sanitizeProxyErrorForLog(turnErr, account)),
						)
					} else {
						reqLog.Warn("openai.websocket_partial_error_with_usage_result",
							zap.Int64("account_id", account.ID),
							zap.Int("input_tokens", result.Usage.InputTokens),
							zap.Int("output_tokens", result.Usage.OutputTokens),
							zap.String("error", sanitizeProxyErrorForLog(turnErr, account)),
						)
					}
				}
				if result == nil {
					return
				}
				completedWSTurns++
				if useCodexImageExtensionWS || attemptDesc.codexSystemBackgroundTurn {
					return
				}
				if account.Type == service.AccountTypeOAuth {
					h.gatewayService.UpdateCodexUsageSnapshotFromHeaders(ctx, account.ID, result.ResponseHeaders)
				}
				if turnErr == nil && result.SucceededForScheduling() {
					turnScheduleModel := openAIChannelForwardModel(turnUsageMapping, turnRequestedModel)
					h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(turnScheduleModel, result), true, result.FirstTokenMs)
				}
				inboundEndpoint := GetInboundEndpoint(c)
				upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)
				upstreamAttempts := usageUpstreamAttemptsSnapshot(c)
				// V03-R11 审计：在 gin.Context 有效时补齐只读审计字段。
				stampOpenAIUsageAudit(c, result)
				usageSessionID := service.ExtractClientSessionID(c)
				cyberBlocked := service.GetOpsCyberPolicy(c) != nil
				turnPayloadHashSource := attemptDesc.payload
				if len(cyberBlockBody) > 0 {
					turnPayloadHashSource = cyberBlockBody
				}
				turnPayloadHash := service.HashUsageRequestPayload(turnPayloadHashSource)
				usageResult := result.CloneForUsageRecord(usageAccount)
				clonedCostMultiplier := service.CloneDecimalSnapshot(usageCostMultiplier)
				requestedPublicModel := compositeRequestedPublicModel(apiKey, turnRequestedModel)
				clonedAttempts := service.CloneUsageUpstreamAttempts(upstreamAttempts)
				h.submitOpenAIUsageRecordTask(ctx, usageResult, func(taskCtx context.Context) {
					if err := h.gatewayService.RecordUsage(taskCtx, &service.OpenAIRecordUsageInput{
						Result:                 usageResult,
						APIKey:                 apiKey,
						User:                   apiKey.User,
						Account:                usageAccount,
						UpstreamCostMultiplier: clonedCostMultiplier,
						Subscription:           subscription,
						InboundEndpoint:        inboundEndpoint,
						UpstreamEndpoint:       upstreamEndpoint,
						UserAgent:              userAgent,
						IPAddress:              clientIP,
						SessionID:              usageSessionID,
						RequestPayloadHash:     turnPayloadHash,
						APIKeyService:          h.apiKeyService,
						ChannelUsageFields:     turnUsageFields,
						RequestedPublicModel:   requestedPublicModel,
						UpstreamAttempts:       clonedAttempts,
						CyberBlocked:           cyberBlocked,
					}); err != nil {
						reqLog.Error("openai.websocket_record_usage_failed",
							zap.Int64("account_id", usageAccount.ID),
							zap.String("request_id", usageResult.RequestID),
							zap.Error(err),
						)
					}
				})
			},
		}

		// Image-producing Responses turns use the HTTP upstream path even when the
		// Codex client connected over WebSocket. Extension turns need namespace
		// restoration, and hosted image turns are not portable across WS providers.
		if (useCodexImageExtensionWS || attemptDesc.codexDecision.Execution == service.CodexImageExecutionHostedImage || attemptDesc.ordinaryNativeImage) && attemptDesc.previousResponseID == "" {
			// Image families stay terminal: retrying another account could duplicate
			// a successful-but-undelivered image, so failover errors are ignored,
			// while control-plane aborts and terminal-write state propagate cleanly.
			fb := h.tryFallbackOpenAIWebSocketIngressToHTTP(ctx, c, wsConn, reqLog, apiKey, account, attemptDesc.publicModel, wsFirstMessage, attemptDesc.usageChannelMapping)
			releaseAccountSlot()
			if fb.handled {
				clientWSClosed.Store(true)
				return
			}
			if handleIngressControlAbort("image_http_fallback", account.ID, attemptDesc.publicModel, fb.abortErr, fb.terminalWritten) {
				return
			}
			// These request families deliberately use an HTTP upstream. Falling
			// through to the WebSocket proxy would call the same image account a
			// second time and could duplicate a successful-but-undelivered image.
			closeClientWSOnce(coderws.StatusInternalError, "image http upstream failed")
			return
		}

		if err := h.gatewayService.ProxyResponsesWebSocketFromClient(ctx, c, wsConn, account, token, wsFirstMessage, hooks); err != nil {
			// Extract the failing turn's model BEFORE control abort / scheduler
			// failure reporting so subsequent-turn model switches are attributed
			// to the actual failing turn (V12-R72 / V12-R107).
			failingPublicModel := getActiveTurnModel()
			var nextAttemptPayload []byte
			var hasNextAttemptPayload bool
			if service.OpenAIWSIngressHasSafeCurrentTurnReplay(err) {
				if candidate, ok := service.OpenAIWSNextAttemptMessage(attemptDesc.payload, err); ok {
					nextAttemptPayload = candidate
					hasNextAttemptPayload = true
					if m := strings.TrimSpace(gjson.GetBytes(candidate, "model").String()); m != "" {
						failingPublicModel = m
					}
				}
			}
			if failingPublicModel == "" {
				failingPublicModel = attemptDesc.publicModel
			}
			if handleIngressControlAbort("proxy_relay", account.ID, failingPublicModel, err) {
				return
			}
			if isOpenAIWSClientCancellation(clientLifecycleCtx, err) {
				releaseAccountSlot()
				reqLog.Info("openai.websocket_ingress_closed_normally", zap.Int64("account_id", account.ID))
				var clientClose *service.OpenAIWSClientCloseError
				if errors.As(err, &clientClose) {
					closeClientWSOnce(clientClose.StatusCode(), clientClose.Reason())
				} else {
					closeClientWSOnce(coderws.StatusNormalClosure, "")
				}
				return
			}
			failingSelectionModel := attemptDesc.selectionModel
			if failingPublicModel != attemptDesc.publicModel {
				if failingRoute := h.gatewayService.ResolveCodexImageGenerationRoute(ctx, apiKey.GroupID, failingPublicModel); failingRoute.ConfigurationError == "" {
					failingSelectionModel = openAIChannelForwardModel(failingRoute.Mapping, failingPublicModel)
				} else {
					failingSelectionModel = failingPublicModel
				}
			}
			if !service.ShouldSkipOpenAISchedulerFailureReport(err) {
				h.gatewayService.ReportOpenAIAccountScheduleResultWithModel(account.ID, openAIScheduleReportModel(account, failingSelectionModel, nil), false, nil)
			}
			closeStatus, rawCloseReason := summarizeWSCloseErrorForLog(err)
			closeReason := sanitizeWSCloseReasonForLog(rawCloseReason, account)
			proxyFailedFields := appendSanitizedProxyLogFields([]zap.Field{
				zap.Int64("account_id", account.ID),
				zap.Int("silent_retry_attempt", attempt),
				zap.String("error", sanitizeProxyErrorForLog(err, account)),
				zap.String("close_status", closeStatus),
				zap.String("close_reason", closeReason),
			}, account)
			reqLog.Warn("openai.websocket_proxy_failed", proxyFailedFields...)

			// Record WS upstream error so OpsErrorLoggerMiddleware can persist it.
			// WS requests have HTTP 101 status, which bypasses the normal error path.
			if closeStatus != "" && closeStatus != "-" {
				wsProxyID, wsProxyName := service.OpsUpstreamWSProxyAttribution(account)
				service.AppendOpsUpstreamError(c, service.OpsUpstreamErrorEvent{
					AccountID: account.ID,
					Platform:  account.Platform,
					ProxyID:   wsProxyID,
					ProxyName: wsProxyName,
					Kind:      "ws_error",
					Message:   closeReason,
					Detail:    closeStatus,
				})
			}

			releaseAccountSlot()

			var failoverErr *service.UpstreamFailoverError
			if errors.As(err, &failoverErr) && failoverErr != nil {
				lastFailoverErr = failoverErr
			}

			teamWorkspaceResolverEnabled := h.gatewayService.IsOpenAITeamLinkedResolverEnabled(c.Request.Context())
			teamWorkspaceBlocked := isOpenAITeamWorkspaceFailoverForAccount(account, err, teamWorkspaceResolverEnabled)
			teamSwitchAlreadyUsed := wsTeamBlocked(c)
			if teamWorkspaceBlocked {
				c.Set(openAITeamWorkspaceBlockedContextKey, true)
			}
			if shouldSilentlySwitchOpenAIWSAccount(attemptDesc.canSwitchAccountSilently, completedWSTurns, attempt, err, teamSwitchAlreadyUsed, teamWorkspaceResolverEnabled, account.Platform) {
				if !hasNextAttemptPayload {
					nextAttemptPayload, hasNextAttemptPayload = service.OpenAIWSNextAttemptMessage(attemptDesc.payload, err)
				}
				if hasNextAttemptPayload {
					nextModel := strings.TrimSpace(gjson.GetBytes(nextAttemptPayload, "model").String())
					if nextModel == "" {
						nextModel = failingPublicModel
					}
					nextDesc, nextDescErr := buildAttemptDescriptor(nextAttemptPayload, nextModel, nil)
					if nextDescErr == nil {
						attemptDesc = nextDesc
						setCyberTurnBody(1, attemptDesc.payload)
						excludedAccountIDs[account.ID] = struct{}{}
						switchLogFields := appendSanitizedProxyLogFields([]zap.Field{
							zap.Int64("failed_account_id", account.ID),
							zap.Int("next_attempt", attempt+1),
							zap.String("reason", closeReason),
						}, account)
						reqLog.Info("openai.websocket_silent_retry_switch_account", switchLogFields...)
						continue
					}
				}
			}
			if teamWorkspaceBlocked {
				service.MarkOpenAIWSIngressRelayFailure(ctx, c, err)
				writeOpenAITeamWorkspaceWSError(ctx, wsConn)
				closeClientWSOnce(coderws.StatusTryAgainLater, "team_workspace_deactivated")
				return
			}

			var closeErr *service.OpenAIWSClientCloseError
			if errors.As(err, &closeErr) {
				if !service.OpenAIWSClientAlreadyClosed(err) {
					closeClientWSOnce(closeErr.StatusCode(), closeErr.Reason())
				} else {
					clientWSClosed.Store(true)
				}
				return
			}
			if service.IsOpenAIWSHTTPFallbackSafe(err) {
				fb := h.tryFallbackOpenAIWebSocketIngressToHTTP(ctx, c, wsConn, reqLog, apiKey, account, attemptDesc.publicModel, wsFirstMessage, attemptDesc.usageChannelMapping)
				if fb.handled {
					clientWSClosed.Store(true)
					return
				}
				if handleIngressControlAbort("http_fallback_after_ws_error", account.ID, attemptDesc.publicModel, fb.abortErr, fb.terminalWritten) {
					return
				}
			}
			if failoverErr != nil {
				closeClientWSFailoverExhaustedOnce(failoverErr)
				return
			}
			service.MarkOpenAIWSIngressRelayFailure(ctx, c, err)
			if _, recorded := service.GetOpsStreamError(c); !recorded {
				closeClientWSFailoverExhaustedOnce(nil)
				return
			}
			closeClientWSOnce(coderws.StatusInternalError, "upstream websocket proxy failed")
			return
		}
		reqLog.Info("openai.websocket_ingress_closed", zap.Int64("account_id", account.ID))
		return
	}

	if lastFailoverErr != nil {
		closeClientWSFailoverExhaustedOnce(lastFailoverErr)
		return
	}
	closeClientWSOnce(coderws.StatusTryAgainLater, "upstream websocket unavailable")
}

type openAIWSHTTPFallbackResult struct {
	handled         bool
	missingTerminal bool
	failoverErr     *service.UpstreamFailoverError
	abortErr        error
	terminalWritten bool
}

func (h *OpenAIGatewayHandler) tryFallbackOpenAIWebSocketIngressToHTTP(
	ctx context.Context,
	c *gin.Context,
	wsConn *coderws.Conn,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	account *service.Account,
	requestedModel string,
	body []byte,
	channelMappingWS service.ChannelMappingResult,
) openAIWSHTTPFallbackResult {
	if h == nil || h.gatewayService == nil || c == nil || wsConn == nil || account == nil {
		return openAIWSHTTPFallbackResult{}
	}
	if ctx == nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return openAIWSHTTPFallbackResult{}
	}
	if strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) != "" {
		return openAIWSHTTPFallbackResult{}
	}
	forwardBody := body
	if strings.TrimSpace(gjson.GetBytes(body, "type").String()) == "response.create" {
		var normalizeErr error
		forwardBody, normalizeErr = sjson.DeleteBytes(body, "type")
		if normalizeErr != nil {
			if reqLog != nil {
				reqLog.Warn("openai.websocket_http_fallback_request_normalize_failed", zap.Error(normalizeErr))
			}
			return openAIWSHTTPFallbackResult{}
		}
	}
	fallbackRecorder := newOpenAIHTTPFallbackRecorder()
	fallbackCtx, _ := gin.CreateTestContext(fallbackRecorder)
	fallbackCtx.Request = c.Request.Clone(ctx)
	fallbackCtx.Request.Body = nil
	for key, value := range c.Keys {
		if key == service.OpenAIParsedRequestBodyKey {
			continue
		}
		fallbackCtx.Set(key, value)
	}
	fallbackCtx.Set(service.OpenAICodexImageGenerationToolCalledContextKey, false)
	setOpenAIClientTransportHTTP(fallbackCtx)
	if account.IsGrok() {
		fallbackCtx.Set(service.GrokWSHTTPRequireTerminalKey, true)
	}
	result, err := h.gatewayService.Forward(fallbackCtx.Request.Context(), fallbackCtx, account, forwardBody)
	// The HTTP fallback uses a detached gin context; relay any cyber mark so the
	// caller records the same audit/usage/session-block once.
	if mark := service.GetOpsCyberPolicy(fallbackCtx); mark != nil {
		service.MarkOpsCyberPolicy(c, *mark)
	}
	bridgeSubscription, _ := middleware2.GetSubscriptionFromContext(c)
	var bridgeCyberBlockBody []byte
	if service.GetOpsCyberPolicy(c) != nil {
		bridgeCyberBlockBody = body
	}
	h.recordCyberPolicyIfMarked(c, apiKey, account, bridgeSubscription, requestedModel, err != nil, bridgeCyberBlockBody, channelMappingWS.ToUsageFields(requestedModel, ""), service.HashUsageRequestPayload(body))
	if errors.Is(err, pkghttputil.ErrRequestBodyMemoryBudget) {
		h.handleForwardRequestBodyMemoryOverload(fallbackCtx, err, false)
	}
	if err != nil {
		// Check BOTH original err AND context.Cause(ctx) BEFORE relaying any
		// error body or mutating failover state so the handler remains the
		// single owner of the bounded failure event and 1013 close.
		if service.IsOpenAIWSIngressLeaseLost(ctx, err) || service.IsOpenAIWSSessionPreempted(ctx, err) {
			return openAIWSHTTPFallbackResult{
				abortErr:        err,
				terminalWritten: service.OpenAIWSTerminalEventWritten(err),
			}
		}
		if isOpenAITeamWorkspaceFailover(err, h.gatewayService.IsOpenAITeamLinkedResolverEnabled(ctx)) {
			c.Set(openAITeamWorkspaceBlockedContextKey, true)
		}
		// Forward normally writes the upstream error before returning it. Relay
		// that structured failure to Codex when available; the caller still treats
		// the HTTP attempt as terminal for image request families.
		terminalWritten := false
		if len(fallbackRecorder.BodyBytes()) > 0 {
			_, terminalWritten = writeOpenAIHTTPFallbackBodyToWSWithTerminal(ctx, wsConn, fallbackRecorder)
		}
		if reqLog != nil {
			fallbackFailFields := appendSanitizedProxyLogFields([]zap.Field{
				zap.Int64("account_id", account.ID),
				zap.String("error", sanitizeProxyErrorForLog(err, account)),
			}, account)
			reqLog.Warn("openai.websocket_http_fallback_failed", fallbackFailFields...)
		}
		if service.IsOpenAIWSIngressLeaseLost(ctx, nil) || service.IsOpenAIWSSessionPreempted(ctx, nil) {
			return openAIWSHTTPFallbackResult{
				abortErr:        context.Cause(ctx),
				terminalWritten: terminalWritten,
			}
		}
		var failure *service.UpstreamFailoverError
		if len(fallbackRecorder.BodyBytes()) == 0 && errors.As(err, &failure) && failure.Reason == service.GrokWSHTTPMissingTerminalReason {
			// The upstream stream ended before any terminal frame. The caller
			// retries the first turn on the backup account.
			return openAIWSHTTPFallbackResult{missingTerminal: true}
		}
		if len(fallbackRecorder.BodyBytes()) == 0 && failure != nil && account.IsGrokOAuth() {
			// Nothing reached the client yet. A protocol-compliant failover error
			// from a Grok OAuth account can be handed back to the bounded account
			// selection loop; the caller decides, and no second write happens here.
			return openAIWSHTTPFallbackResult{failoverErr: failure}
		}
		return openAIWSHTTPFallbackResult{terminalWritten: terminalWritten}
	}
	if service.IsOpenAIWSIngressLeaseLost(ctx, nil) || service.IsOpenAIWSSessionPreempted(ctx, nil) {
		return openAIWSHTTPFallbackResult{
			abortErr: context.Cause(ctx),
		}
	}
	if result == nil {
		return openAIWSHTTPFallbackResult{}
	}
	codexImageToolCalled := service.CodexImageGenerationToolCalled(fallbackCtx)
	if codexImageToolCalled {
		c.Set(service.OpenAICodexImageGenerationToolCalledContextKey, true)
	}
	wroteBody, terminalWritten := writeOpenAIHTTPFallbackBodyToWSWithTerminal(ctx, wsConn, fallbackRecorder)
	if !wroteBody {
		if service.IsOpenAIWSIngressLeaseLost(ctx, nil) || service.IsOpenAIWSSessionPreempted(ctx, nil) {
			return openAIWSHTTPFallbackResult{
				abortErr:        context.Cause(ctx),
				terminalWritten: terminalWritten,
			}
		}
		return openAIWSHTTPFallbackResult{terminalWritten: terminalWritten}
	}
	if service.IsOpenAIWSIngressLeaseLost(ctx, nil) || service.IsOpenAIWSSessionPreempted(ctx, nil) {
		return openAIWSHTTPFallbackResult{
			abortErr:        context.Cause(ctx),
			terminalWritten: terminalWritten,
		}
	}
	if reqLog != nil {
		reqLog.Info("openai.websocket_http_fallback_succeeded",
			zap.Int64("account_id", account.ID),
			zap.String("request_id", result.RequestID),
		)
	}
	if result.SucceededForScheduling() {
		httpFallbackScheduleModel := openAIChannelForwardModel(channelMappingWS, requestedModel)
		h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(httpFallbackScheduleModel, result), true, result.FirstTokenMs)
	}
	codexImageExtension, _ := c.Get(service.OpenAICodexImageGenerationExtensionContextKey)
	codexImageExtensionEnabled, _ := codexImageExtension.(bool)
	codexSystemBackground, _ := c.Get(service.OpenAICodexSystemBackgroundContextKey)
	codexSystemBackgroundEnabled, _ := codexSystemBackground.(bool)
	if apiKey != nil && (!codexImageExtensionEnabled || !codexImageToolCalled) && !codexSystemBackgroundEnabled {
		inboundEndpoint := GetInboundEndpoint(c)
		upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)
		usageChannelMapping := channelMappingWS
		if codexImageExtensionEnabled && !codexImageToolCalled {
			usageChannelMapping.ChannelID = 0
			usageChannelMapping.Mapped = false
			usageChannelMapping.MappedModel = requestedModel
			usageChannelMapping.BillingModelSource = service.BillingModelSourceRequested
		}
		upstreamAttempts := usageUpstreamAttemptsSnapshot(c)
		// V03-R11 审计：在 gin.Context 有效时补齐只读审计字段。
		stampOpenAIUsageAudit(c, result)
		usageSessionID := service.ExtractClientSessionID(c)
		// Snapshot request-derived values at submit time. The queued task may run
		// after the gin context or the body buffer has been reused or mutated.
		usageUserAgent := strings.TrimSpace(c.GetHeader("User-Agent"))
		usageClientIP := middleware2.SecurityClientIP(c)
		usageRequestPayloadHash := service.HashUsageRequestPayload(body)
		cyberBlocked := service.GetOpsCyberPolicy(c) != nil
		usageResult := result.CloneForUsageRecord(account)
		upstreamCostMultiplier := service.CloneDecimalSnapshot(account.UpstreamCostMultiplier)
		channelUsageFields := usageChannelMapping.ToUsageFields(requestedModel, usageResult.UpstreamModel)
		requestedPublicModel := compositeRequestedPublicModel(apiKey, requestedModel)
		clonedAttempts := service.CloneUsageUpstreamAttempts(upstreamAttempts)
		h.submitOpenAIUsageRecordTask(c.Request.Context(), usageResult, func(taskCtx context.Context) {
			if err := h.gatewayService.RecordUsage(taskCtx, &service.OpenAIRecordUsageInput{
				Result:                 usageResult,
				APIKey:                 apiKey,
				User:                   apiKey.User,
				Account:                account,
				UpstreamCostMultiplier: upstreamCostMultiplier,
				InboundEndpoint:        inboundEndpoint,
				UpstreamEndpoint:       upstreamEndpoint,
				UserAgent:              usageUserAgent,
				IPAddress:              usageClientIP,
				SessionID:              usageSessionID,
				RequestPayloadHash:     usageRequestPayloadHash,
				APIKeyService:          h.apiKeyService,
				ChannelUsageFields:     channelUsageFields,
				RequestedPublicModel:   requestedPublicModel,
				UpstreamAttempts:       clonedAttempts,
				CyberBlocked:           cyberBlocked,
			}); err != nil && reqLog != nil {
				reqLog.Error("openai.websocket_http_fallback_record_usage_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			}
		})
	}
	closeOpenAIClientWS(wsConn, coderws.StatusNormalClosure, "fallback to http completed")
	return openAIWSHTTPFallbackResult{handled: true, terminalWritten: terminalWritten}
}

// continueOpenAIWebSocketHTTPBridgeFailover applies the HTTP Responses failover
// policy to a first-turn bridge failure that never reached the client. It
// returns true when the caller should retry on another account; otherwise it
// closes the client socket with a status derived from the upstream failure.
//
// The request-level OpenAIOAuth429FailoverState is shared across attempts, so a
// Grok OAuth 429 buys exactly one follow-up account and any failure after it
// stops the loop.
func (h *OpenAIGatewayHandler) continueOpenAIWebSocketHTTPBridgeFailover(
	ctx context.Context,
	c *gin.Context,
	wsConn *coderws.Conn,
	reqLog *zap.Logger,
	account *service.Account,
	failure *service.UpstreamFailoverError,
	state *service.OpenAIOAuth429FailoverState,
	switchCount, maxSwitches, attempt int,
	canMove bool,
	reportModel ...string,
) bool {
	exhausted := func() bool {
		h.closeOpenAIWebSocketHTTPBridgeFailover(c, wsConn, failure)
		return false
	}
	if account == nil || failure == nil || state == nil {
		return exhausted()
	}
	// A cancelled client request must not trigger another upstream call; the
	// caller closes as usual and no close frame is forced here.
	if ctx.Err() != nil {
		return false
	}
	if !canMove || attempt >= maxOpenAIWSSilentSwitchAttempts {
		return exhausted()
	}
	if failure.IsCredentialFailure() {
		closeGrokWSCredentialFailure(c, wsConn)
		return false
	}
	if switchCount >= maxSwitches {
		return exhausted()
	}
	nextSwitchCount := switchCount + 1
	if (isGrokOAuth429BudgetFailure(account, failure.StatusCode, state) || shouldRespectOAuth429StormStop(c.Request.Context(), h.cfg)) &&
		h.gatewayService.ShouldStopOpenAIOAuth429Failover(account, failure.StatusCode, nextSwitchCount, state) {
		return exhausted()
	}
	if failure.ShouldReportAccountScheduleFailure() && !service.ShouldSkipOpenAISchedulerFailureReport(failure) {
		model := ""
		if len(reportModel) > 0 {
			model = reportModel[0]
		}
		h.gatewayService.ReportOpenAIAccountScheduleResultForAccountWithModel(account, openAIScheduleRoutingModel(model, nil), false, nil, failure)
	}
	h.gatewayService.RecordOpenAIAccountSwitch()
	if reqLog != nil {
		bridgeSwitchFields := appendSanitizedProxyLogFields([]zap.Field{
			zap.Int64("account_id", account.ID),
			zap.Int("upstream_status", failure.StatusCode),
			zap.Int("switch_count", nextSwitchCount),
			zap.Int("max_switches", maxSwitches),
		}, account)
		reqLog.Warn("openai.websocket_http_bridge_failover_switching", bridgeSwitchFields...)
	}
	return true
}

// closeOpenAIWebSocketHTTPBridgeFailover terminates the client WebSocket after
// the bridge failover budget is spent. Callers only reach it when the bridge
// wrote nothing downstream, so this is the single terminal write.
func (h *OpenAIGatewayHandler) closeOpenAIWebSocketHTTPBridgeFailover(c *gin.Context, wsConn *coderws.Conn, failure *service.UpstreamFailoverError) {
	if failure == nil {
		closeOpenAIClientWS(wsConn, coderws.StatusInternalError, "http upstream fallback failed")
		return
	}
	status, errType, message := h.mapUpstreamError(failure.StatusCode)
	if c != nil {
		service.SetOpsUpstreamError(c, failure.StatusCode, service.ExtractUpstreamErrorMessage(failure.ResponseBody), "")
		service.MarkOpsStreamFailure(c, errType, "http_bridge_exhausted", message, status)
	}
	switch failure.StatusCode {
	case http.StatusTooManyRequests:
		closeOpenAIClientWS(wsConn, coderws.StatusTryAgainLater, "upstream rate limit exceeded, please retry later")
	case 529, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		closeOpenAIClientWS(wsConn, coderws.StatusTryAgainLater, "upstream service temporarily unavailable")
	case http.StatusUnauthorized, http.StatusForbidden:
		closeOpenAIClientWS(wsConn, coderws.StatusPolicyViolation, "upstream authentication failed")
	default:
		closeOpenAIClientWS(wsConn, coderws.StatusInternalError, "http upstream fallback failed")
	}
}

const openAITeamWorkspaceBlockedContextKey = "openai_ws_team_workspace_blocked"
const openAITeamWorkspacePlatformContextKey = "openai_team_workspace_platform"
const maxOpenAIWSSilentSwitchAttempts = 3

func closeGrokWSCredentialFailure(c *gin.Context, conn *coderws.Conn) {
	// The upgrade has already committed the HTTP status. Record the terminal
	// failure without changing the close frame or counting a recovered retry twice.
	service.MarkOpsStreamFailure(c, "upstream_error", "account_auth", service.GrokCredentialUnavailableClientMessage, http.StatusServiceUnavailable)
	closeOpenAIClientWS(conn, coderws.StatusTryAgainLater, service.GrokCredentialUnavailableClientMessage)
}

func closeOpenAIWSFailoverExhausted(c *gin.Context, conn *coderws.Conn, failoverErr *service.UpstreamFailoverError) {
	const errorCode = "upstream_ws_failover_exhausted"
	intendedStatus := http.StatusBadGateway
	errorType := "upstream_error"
	message := "upstream websocket proxy failed"
	closeStatus := coderws.StatusInternalError
	failoverReason := ""

	if failoverErr != nil {
		failoverReason = strings.TrimSpace(string(failoverErr.Reason))
		if failoverErr.Stage == service.GatewayFailureStageAccountAuth {
			intendedStatus = http.StatusServiceUnavailable
			errorType = "api_error"
			message = service.GrokCredentialUnavailableClientMessage
			closeStatus = coderws.StatusTryAgainLater
		} else {
			switch failoverErr.StatusCode {
			case http.StatusTooManyRequests:
				intendedStatus = http.StatusTooManyRequests
				errorType = "rate_limit_error"
				message = "upstream rate limit exceeded, please retry later"
				closeStatus = coderws.StatusTryAgainLater
			case 529, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				intendedStatus = failoverErr.StatusCode
				message = "upstream service temporarily unavailable"
				closeStatus = coderws.StatusTryAgainLater
			case http.StatusUnauthorized, http.StatusForbidden:
				intendedStatus = failoverErr.StatusCode
				errorType = "authentication_error"
				message = "upstream websocket authentication failed"
				closeStatus = coderws.StatusPolicyViolation
			}
		}
	}

	if failoverReason != "" {
		requestLogger(c, "handler.openai_gateway.responses").Warn(
			"openai.websocket_failover_exhausted",
			zap.String("error_code", errorCode),
			zap.String("error_type", errorType),
			zap.Int("intended_status", intendedStatus),
			zap.String("failover_reason", failoverReason),
		)
	}
	service.MarkOpsStreamFailure(c, errorType, errorCode, message, intendedStatus)
	closeOpenAIClientWS(conn, closeStatus, message)
}

func shouldRetryGrokWSCredentialFailure(err error, attempt int, canMove bool) bool {
	var failure *service.UpstreamFailoverError
	return canMove && attempt < maxOpenAIWSSilentSwitchAttempts &&
		errors.As(err, &failure) && failure.IsCredentialFailure() &&
		failure.Scope == service.GatewayFailureScopeAccount && failure.ShouldRetryNextAccount()
}

func isOpenAITeamWorkspaceFailover(err error, resolverEnabled ...bool) bool {
	if len(resolverEnabled) > 0 && !resolverEnabled[0] {
		return false
	}
	var failoverErr *service.UpstreamFailoverError
	return errors.As(err, &failoverErr) && failoverErr != nil && service.IsOpenAITeamWorkspaceDeactivated(failoverErr.StatusCode, failoverErr.ResponseBody)
}

func isOpenAITeamWorkspaceFailoverForAccount(account *service.Account, err error, resolverEnabled bool) bool {
	if account == nil || account.Platform != service.PlatformOpenAI {
		return false
	}
	return isOpenAITeamWorkspaceFailover(err, resolverEnabled)
}

func isOpenAITeamWorkspaceFailoverForContext(c *gin.Context, err error, resolverEnabled bool) bool {
	if c == nil || !resolverEnabled {
		return false
	}
	platform, _ := c.Get(openAITeamWorkspacePlatformContextKey)
	if p, ok := platform.(string); ok && p != "" && p != service.PlatformOpenAI {
		return false
	}
	return isOpenAITeamWorkspaceFailover(err, true)
}

func shouldSilentlySwitchOpenAIWSAccount(canSwitch bool, completedTurns, attempt int, err error, teamSwitchAlreadyUsed bool, resolverEnabled bool, platform ...string) bool {
	if attempt >= maxOpenAIWSSilentSwitchAttempts || teamSwitchAlreadyUsed {
		return false
	}
	if errors.Is(err, service.ErrOpenAIWSIngressLeaseLost) || service.OpenAIWSIngressTurnWroteDownstream(err) {
		return false
	}
	if completedTurns > 0 {
		// Subsequent turns may switch accounts ONLY before any downstream
		// output AND only when carrying a validated safe current-turn replay
		// payload (V12-R73 / V12-R93).
		return service.OpenAIWSIngressHasSafeCurrentTurnReplay(err) && service.IsOpenAIWSSilentRetrySafe(err)
	}
	if !canSwitch {
		return false
	}
	if isOpenAITeamWorkspaceFailover(err, resolverEnabled) {
		if len(platform) > 0 && platform[0] != string(service.PlatformOpenAI) {
			return false
		}
		return attempt == 1
	}
	return service.IsOpenAIWSSilentRetrySafe(err)
}

func wsTeamBlocked(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, ok := c.Get(openAITeamWorkspaceBlockedContextKey)
	blocked, _ := value.(bool)
	return ok && blocked
}

func writeOpenAITeamWorkspaceWSError(ctx context.Context, conn *coderws.Conn) {
	if conn == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	payload := []byte(`{"event_id":"evt_team_workspace_deactivated","type":"error","error":{"type":"api_error","code":"team_workspace_deactivated","message":"OpenAI Team workspace is temporarily unavailable"}}`)
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = conn.Write(writeCtx, coderws.MessageText, payload)
}

func writeOpenAIHTTPFallbackBodyToWS(ctx context.Context, wsConn *coderws.Conn, recorder *openAIHTTPFallbackRecorder) bool {
	wrote, _ := writeOpenAIHTTPFallbackBodyToWSWithTerminal(ctx, wsConn, recorder)
	return wrote
}

func isOpenAIWSTerminalPayloadType(eventType string) bool {
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "error":
		return true
	default:
		return false
	}
}

func writeOpenAIHTTPFallbackBodyToWSWithTerminal(ctx context.Context, wsConn *coderws.Conn, recorder *openAIHTTPFallbackRecorder) (wrote bool, terminalWritten bool) {
	if wsConn == nil || recorder == nil {
		return false, false
	}
	body := recorder.BodyBytes()
	if recorder.Code() >= 400 {
		msg := strings.TrimSpace(gjson.GetBytes(body, "error.message").String())
		if msg == "" {
			msg = http.StatusText(recorder.Code())
		}
		payload := fmt.Sprintf(`{"type":"response.failed","error":{"type":"upstream_error","message":%q}}`, msg)
		if wsConn.Write(ctx, coderws.MessageText, []byte(payload)) == nil {
			return true, true
		}
		return false, false
	}
	contentType := strings.ToLower(recorder.Header().Get("Content-Type"))
	if strings.Contains(contentType, "text/event-stream") || bytes.Contains(body, []byte("data:")) {
		scanner := bufio.NewScanner(bytes.NewReader(body))
		buf := make([]byte, 0, 64*1024)
		scanner.Buffer(buf, 16*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "" || payload == "[DONE]" {
				continue
			}
			if err := wsConn.Write(ctx, coderws.MessageText, []byte(payload)); err != nil {
				return false, terminalWritten
			}
			wrote = true
			if isOpenAIWSTerminalPayloadType(gjson.Get(payload, "type").String()) {
				terminalWritten = true
			}
		}
		return wrote && scanner.Err() == nil, terminalWritten
	}
	trimmedBody := bytes.TrimSpace(body)
	if len(trimmedBody) == 0 || !gjson.ValidBytes(trimmedBody) {
		return false, false
	}
	if eventType := strings.TrimSpace(gjson.GetBytes(trimmedBody, "type").String()); strings.HasPrefix(eventType, "response.") {
		if wsConn.Write(ctx, coderws.MessageText, trimmedBody) == nil {
			return true, isOpenAIWSTerminalPayloadType(eventType)
		}
		return false, false
	}
	payload := []byte(`{"type":"response.completed","response":` + string(trimmedBody) + `}`)
	if wsConn.Write(ctx, coderws.MessageText, payload) == nil {
		return true, true
	}
	return false, false
}

func (h *OpenAIGatewayHandler) recoverResponsesPanic(c *gin.Context, streamStarted *bool) {
	recovered := recover()
	if recovered == nil {
		return
	}

	started := false
	if streamStarted != nil {
		started = *streamStarted
	}
	wroteFallback := h.ensureForwardErrorResponse(c, started)
	requestLogger(c, "handler.openai_gateway.responses").Error(
		"openai.responses_panic_recovered",
		zap.Bool("fallback_error_response_written", wroteFallback),
		zap.Any("panic", recovered),
		zap.ByteString("stack", debug.Stack()),
	)
}

// recoverAnthropicMessagesPanic recovers from panics in the Anthropic Messages
// handler and returns an Anthropic-formatted error response.
func (h *OpenAIGatewayHandler) recoverAnthropicMessagesPanic(c *gin.Context, streamStarted *bool) {
	recovered := recover()
	if recovered == nil {
		return
	}

	started := streamStarted != nil && *streamStarted
	requestLogger(c, "handler.openai_gateway.messages").Error(
		"openai.messages_panic_recovered",
		zap.Bool("stream_started", started),
		zap.Any("panic", recovered),
		zap.ByteString("stack", debug.Stack()),
	)
	if !started {
		h.anthropicErrorResponse(c, http.StatusInternalServerError, "api_error", "Internal server error")
	}
}

func (h *OpenAIGatewayHandler) ensureResponsesDependencies(c *gin.Context, reqLog *zap.Logger) bool {
	missing := h.missingResponsesDependencies()
	if len(missing) == 0 {
		return true
	}

	if reqLog == nil {
		reqLog = requestLogger(c, "handler.openai_gateway.responses")
	}
	reqLog.Error("openai.handler_dependencies_missing", zap.Strings("missing_dependencies", missing))

	if c != nil && c.Writer != nil && !c.Writer.Written() {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": gin.H{
				"type":    "api_error",
				"message": "Service temporarily unavailable",
			},
		})
	}
	return false
}

func (h *OpenAIGatewayHandler) missingResponsesDependencies() []string {
	missing := make([]string, 0, 5)
	if h == nil {
		return append(missing, "handler")
	}
	if h.gatewayService == nil {
		missing = append(missing, "gatewayService")
	}
	if h.billingCacheService == nil {
		missing = append(missing, "billingCacheService")
	}
	if h.apiKeyService == nil {
		missing = append(missing, "apiKeyService")
	}
	if h.concurrencyHelper == nil || h.concurrencyHelper.concurrencyService == nil {
		missing = append(missing, "concurrencyHelper")
	}
	return missing
}

func getContextInt64(c *gin.Context, key string) (int64, bool) {
	if c == nil || key == "" {
		return 0, false
	}
	v, ok := c.Get(key)
	if !ok {
		return 0, false
	}
	switch t := v.(type) {
	case int64:
		return t, true
	case int:
		return int64(t), true
	case int32:
		return int64(t), true
	case float64:
		return int64(t), true
	default:
		return 0, false
	}
}

// submitUsageRecordTask 提交计费任务。parent 是请求 context：任务接管其上的在途预占引用，
// 计费落库后归还；任务被丢弃时立即归还（V03-R12）。
func (h *OpenAIGatewayHandler) submitUsageRecordTask(parent context.Context, task service.UsageRecordTask) {
	if task == nil {
		return
	}
	task, abandon := wrapUsageRecordTaskInflight(parent, task)
	if h.usageRecordWorkerPool != nil {
		if mode := h.usageRecordWorkerPool.Submit(task); mode != service.UsageRecordSubmitModeDroppedStopped {
			if mode.Dropped() {
				abandon()
			}
			return
		}
		// 池已停止（进程关停窗口）：计费任务不能静默丢失，降级为内联同步执行。
		// 显式配置的 drop/sample 溢出丢弃仍按配置语义保留。
		logger.L().With(
			zap.String("component", "handler.openai_gateway.responses"),
		).Warn("openai.usage_record_task_stopped_sync_fallback")
	}
	// 回退路径：worker 池未注入或已停止时同步执行，避免退回到无界 goroutine 模式。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.L().With(
				zap.String("component", "handler.openai_gateway.responses"),
				zap.Any("panic", recovered),
			).Error("openai.usage_record_task_panic_recovered")
		}
	}()
	task(ctx)
}

func (h *OpenAIGatewayHandler) submitOpenAIUsageRecordTask(parent context.Context, result *service.OpenAIForwardResult, task service.UsageRecordTask, standaloneSearch ...bool) {
	if (len(standaloneSearch) > 0 && standaloneSearch[0]) || (result != nil && (result.ImageCount > 0 || result.GrokNativeSearchCount > 0)) {
		h.submitMandatoryUsageRecordTask(parent, task)
		return
	}
	h.submitUsageRecordTask(parent, task)
}

func (h *OpenAIGatewayHandler) submitMandatoryUsageRecordTask(parent context.Context, task service.UsageRecordTask) {
	if task == nil {
		return
	}
	// 必达任务：丢弃时同步执行，引用在执行结束时归还。
	task, _ = wrapUsageRecordTaskInflight(parent, task)
	if h.usageRecordWorkerPool != nil {
		if mode := h.usageRecordWorkerPool.Submit(task); !mode.Dropped() {
			return
		}
		logger.L().With(
			zap.String("component", "handler.openai_gateway.usage"),
		).Warn("openai.usage_record_task_mandatory_sync_fallback")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.L().With(
				zap.String("component", "handler.openai_gateway.usage"),
				zap.Any("panic", recovered),
			).Error("openai.usage_record_task_panic_recovered")
		}
	}()
	task(ctx)
}

func (h *OpenAIGatewayHandler) acquireImageGenerationSlot(c *gin.Context, streamStarted bool) (func(), bool) {
	if h == nil || h.cfg == nil || h.imageLimiter == nil {
		return nil, true
	}
	imageConcurrency := h.cfg.Gateway.ImageConcurrency
	wait := strings.TrimSpace(imageConcurrency.OverflowMode) == config.ImageConcurrencyOverflowModeWait
	release, err := h.imageLimiter.AcquireWithErr(
		c.Request.Context(),
		imageConcurrency.Enabled,
		imageConcurrency.MaxConcurrentRequests,
		wait,
		time.Duration(imageConcurrency.WaitTimeoutSeconds)*time.Second,
		imageConcurrency.MaxWaitingRequests,
	)
	if err == nil {
		return release, true
	}
	if c != nil && c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled) {
		err = context.Canceled
	}
	h.handleConcurrencyError(c, err, "image", streamStarted)
	return nil, false
}

// handleConcurrencyError handles concurrency-related acquire errors.
func (h *OpenAIGatewayHandler) handleConcurrencyError(c *gin.Context, err error, slotType string, streamStarted bool) {
	status, errType, code, message := concurrencyErrorResponse(err, slotType)
	h.handleStreamingAwareErrorWithCode(c, status, errType, code, message, streamStarted)
}

func (h *OpenAIGatewayHandler) handleFailoverExhausted(c *gin.Context, failoverErr *service.UpstreamFailoverError, streamStarted bool) {
	if failoverErr.IsCredentialFailure() {
		writeGrokCredentialFailure(c, streamStarted, h.handleStreamingAwareError)
		return
	}
	copyFailoverRetryAfter(c, failoverErr.ResponseHeaders)
	// 余额不足必须在通用上游错误映射之前保留其机器可读语义：上游常把
	// insufficient_balance 包装成 5xx/瞬态错误，若按状态码统一映射会丢成
	// 模糊的 502。这里同时保留真实上游状态（Ops）和稳定的客户端 code。
	if failoverErr.Reason == service.OpenAIImagesInsufficientBalanceReason {
		status := failoverErr.ClientStatusCode
		if status <= 0 {
			status = http.StatusPaymentRequired
		}
		message := strings.TrimSpace(failoverErr.ClientMessage)
		if message == "" {
			message = service.OpenAIImagesInsufficientBalanceMessage
		}
		service.SetOpsUpstreamError(c, failoverErr.StatusCode, message, "")
		h.handleStreamingAwareErrorWithCode(c, status, "upstream_error", service.OpenAIImagesInsufficientBalanceCode, message, streamStarted)
		return
	}
	statusCode := failoverErr.StatusCode
	responseBody := failoverErr.ResponseBody
	if isOpenAITeamWorkspaceFailoverForContext(c, failoverErr, h.gatewayService.IsOpenAITeamLinkedResolverEnabled(c.Request.Context())) {
		h.handleStreamingAwareError(c, http.StatusServiceUnavailable, "team_workspace_deactivated", "OpenAI Team workspace is temporarily unavailable", streamStarted)
		return
	}
	if service.IsOpenAISilentRefusalErrorBody(responseBody) {
		service.SetOpsUpstreamError(c, statusCode, service.OpenAISilentRefusalClientMessage(), "")
		h.handleStreamingAwareError(c, http.StatusBadGateway, "upstream_error", service.OpenAISilentRefusalClientMessage(), streamStarted)
		return
	}

	// 先检查透传规则
	if h.errorPassthroughService != nil && len(responseBody) > 0 {
		if rule := h.errorPassthroughService.MatchRule("openai", statusCode, responseBody); rule != nil {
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

			h.handleStreamingAwareError(c, respCode, "upstream_error", msg, streamStarted)
			return
		}
	}

	// 记录原始上游状态码，以便 ops 错误日志捕获真实的上游错误
	upstreamMsg := service.ExtractUpstreamErrorMessage(responseBody)
	service.SetOpsUpstreamError(c, statusCode, upstreamMsg, "")

	// 使用默认的错误映射
	status, errType, errMsg := h.mapUpstreamError(statusCode)
	h.handleStreamingAwareError(c, status, errType, errMsg, streamStarted)
}

// copyFailoverRetryAfter 把上游 failover 错误里的 Retry-After 带给客户端（上游 85a27fae3 /
// 343390057）。只接受 7 天以内的秒数或 HTTP 日期，拒绝换行等注入。
func copyFailoverRetryAfter(c *gin.Context, headers http.Header) {
	if c == nil || headers == nil {
		return
	}
	retryAfter := strings.TrimSpace(headers.Get("Retry-After"))
	if retryAfter == "" || len(retryAfter) > 128 || strings.ContainsAny(retryAfter, "\r\n") || !isSafeRetryAfter(retryAfter) {
		return
	}
	c.Header("Retry-After", retryAfter)
}

func isSafeRetryAfter(value string) bool {
	digitsOnly := true
	for _, char := range value {
		if char < '0' || char > '9' {
			digitsOnly = false
			break
		}
	}
	if digitsOnly {
		seconds, err := strconv.ParseUint(value, 10, 32)
		return err == nil && seconds <= uint64((7*24*time.Hour)/time.Second)
	}
	retryAt, err := http.ParseTime(value)
	if err != nil {
		return false
	}
	return !retryAt.After(time.Now().Add(7 * 24 * time.Hour))
}

// handleFailoverExhaustedSimple 简化版本，用于没有响应体的情况
func (h *OpenAIGatewayHandler) handleFailoverExhaustedSimple(c *gin.Context, statusCode int, streamStarted bool) {
	status, errType, errMsg := h.mapUpstreamError(statusCode)
	service.SetOpsUpstreamError(c, statusCode, errMsg, "")
	h.handleStreamingAwareError(c, status, errType, errMsg, streamStarted)
}

func (h *OpenAIGatewayHandler) mapUpstreamError(statusCode int) (int, string, string) {
	switch statusCode {
	case 401:
		return http.StatusBadGateway, "upstream_error", "Upstream authentication failed, please contact administrator"
	case 403:
		return http.StatusBadGateway, "upstream_error", "Upstream access forbidden, please contact administrator"
	case 429:
		return http.StatusTooManyRequests, "rate_limit_error", "Upstream rate limit exceeded, please retry later"
	case 529:
		return http.StatusServiceUnavailable, "upstream_error", "Upstream service overloaded, please retry later"
	case 500, 502, 503, 504:
		return http.StatusBadGateway, "upstream_error", "Upstream service temporarily unavailable"
	default:
		return http.StatusBadGateway, "upstream_error", "Upstream request failed"
	}
}

// finalizeResponsesForwardAttempt runs common post-attempt audit and latency
// bookkeeping before checking for local request-body memory overload, so cyber
// policy marks and response latency are never dropped on 503 early exit.
func (h *OpenAIGatewayHandler) finalizeResponsesForwardAttempt(
	c *gin.Context,
	apiKey *service.APIKey,
	account *service.Account,
	subscription *service.UserSubscription,
	reqModel string,
	sessionHashBody []byte,
	body []byte,
	channelFields service.ChannelUsageFields,
	forwardStart time.Time,
	result *service.OpenAIForwardResult,
	err error,
	streamStarted bool,
) bool {
	var cyberBlockBodyHTTP []byte
	if service.GetOpsCyberPolicy(c) != nil {
		cyberBlockBodyHTTP = sessionHashBody
	}
	h.recordCyberPolicyIfMarked(c, apiKey, account, subscription, reqModel, err != nil, cyberBlockBodyHTTP, channelFields, service.HashUsageRequestPayload(body))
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
	return h.handleForwardRequestBodyMemoryOverload(c, err, streamStarted)
}

// handleForwardRequestBodyMemoryOverload ends a request when rewriting exhausts
// local buffering capacity, without retrying or penalizing the upstream account.
func (h *OpenAIGatewayHandler) handleForwardRequestBodyMemoryOverload(c *gin.Context, err error, streamStarted bool) bool {
	if !errors.Is(err, pkghttputil.ErrRequestBodyMemoryBudget) {
		return false
	}
	// Stop compact heartbeats before inspecting or writing the response headers.
	if service.StopOpenAICompactSSEKeepaliveCommitted(c) {
		streamStarted = true
	}
	streamStarted = streamStarted || c.Writer.Written()
	if !c.Writer.Written() {
		c.Header("Retry-After", "1")
	}
	h.handleStreamingAwareError(c, http.StatusServiceUnavailable, "service_unavailable",
		"Request body buffering capacity is exhausted; retry later", streamStarted)
	c.Abort()
	return true
}

// handleStreamingAwareError handles errors that may occur after streaming has started
func (h *OpenAIGatewayHandler) handleStreamingAwareError(c *gin.Context, status int, errType, message string, streamStarted bool) {
	h.handleStreamingAwareErrorWithCode(c, status, errType, "", message, streamStarted)
}

// handleStreamingAwareErrorWithCode 与 handleStreamingAwareError 相同，但保留
// 机器可读的错误 code（例如 gateway_queue_full / gateway_concurrency_limit / insufficient_balance）。
// 空 code 不新增字段；已提交流只写一次协议终止。
func (h *OpenAIGatewayHandler) handleStreamingAwareErrorWithCode(c *gin.Context, status int, errType, code, message string, streamStarted bool) {
	if service.StopOpenAICompactSSEKeepaliveCommitted(c) {
		service.MarkOpsStreamErrorValue(c, service.OpsStreamError{
			ErrType:        errType,
			Code:           code,
			Message:        message,
			IntendedStatus: status,
		})
		service.WriteOpenAICompactSSEFailureMessageWithCode(c, status, errType, code, message)
		return
	}
	if streamStarted {
		service.MarkOpsStreamError(c, errType, message, status)
		if service.IsResponseCommitted(c) {
			return
		}
		// /v1/responses 的严格 SDK（Codex CLI）要求终止事件必须属于
		// response.completed/failed/incomplete/cancelled 集合。
		// 通用 `event: error` 帧不被识别为终止事件，会导致
		// "stream closed before response.completed"。
		if inboundIsResponses(c) {
			if writeResponsesFailedSSE(c, errType, code, message) {
				return
			}
		}
		flusher, ok := c.Writer.(http.Flusher)
		if ok {
			errorCode := ""
			if code != "" {
				errorCode = `,"code":` + strconv.Quote(code)
			}
			errorEvent := "event: error\ndata: " + `{"error":{"type":` + strconv.Quote(errType) + errorCode + `,"message":` + strconv.Quote(message) + `}}` + "\n\n"
			if _, err := fmt.Fprint(c.Writer, errorEvent); err != nil {
				_ = c.Error(err)
			}
			flusher.Flush()
			service.MarkResponseCommitted(c)
		}
		return
	}
	if code == "" {
		h.errorResponse(c, status, errType, message)
		return
	}
	c.JSON(status, gin.H{"error": gin.H{
		"type": errType, "code": code, "message": message,
	}})
	service.MarkResponseCommitted(c)
}

// openAIScheduleRoutingModel returns the UNMAPPED routing model for
// account-aware scheduler reporting (ReportOpenAIAccountScheduleResultForAccountWithModel),
// establishing a single canonicalization boundary so chained account model
// mappings (A -> B and B -> C) are never remapped twice (V12-R107).
func openAIScheduleRoutingModel(requestModel string, result *service.OpenAIForwardResult) string {
	if candidate := strings.TrimSpace(requestModel); candidate != "" {
		return candidate
	}
	if result != nil {
		if model := strings.TrimSpace(result.Model); model != "" {
			return model
		}
		if upstreamModel := strings.TrimSpace(result.UpstreamModel); upstreamModel != "" {
			return upstreamModel
		}
	}
	return ""
}

// openAIScheduleReportModel returns the canonical model key used when reporting
// account scheduling outcomes via accountID-only methods (V12-R107). It maps
// the routing model once through account rules so success clearing and failure
// attribution match the exact key used by model-scoped transient state.
func openAIScheduleReportModel(account *service.Account, requestModel string, result *service.OpenAIForwardResult) string {
	candidate := strings.TrimSpace(requestModel)
	if candidate == "" && result != nil {
		if model := strings.TrimSpace(result.Model); model != "" {
			candidate = model
		} else if upstreamModel := strings.TrimSpace(result.UpstreamModel); upstreamModel != "" {
			// UpstreamModel is already account-mapped; do not remap a second time.
			return upstreamModel
		}
	}
	return service.CanonicalOpenAIAccountSchedulingModel(account, candidate)
}

// handleOpenAIUpstreamStreamReadError consumes typed upstream stream read/truncation
// errors (upstream_http2_stream_error, upstream_stream_read_error,
// upstream_stream_truncated) before generic fallback so Ops records an SLA 502
// failure and the client receives exactly one sanitized error response with code.
func (h *OpenAIGatewayHandler) handleOpenAIUpstreamStreamReadError(c *gin.Context, err error, streamStarted bool) (string, bool, bool) {
	code, message, ok := service.OpenAIUpstreamStreamReadErrorDetails(err)
	if !ok {
		return "", false, false
	}
	if c == nil || c.Writer == nil {
		return code, false, true
	}
	compactKeepaliveCommitted := service.StopOpenAICompactSSEKeepaliveCommitted(c)
	service.StopOpenAIImagesJSONKeepaliveCommitted(c)
	if c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled) {
		markGatewayClientCanceledStatus(c)
		return code, false, true
	}
	service.MarkOpsStreamFailure(c, "upstream_error", code, message, http.StatusBadGateway)
	if compactKeepaliveCommitted {
		service.WriteOpenAICompactSSEFailureMessageWithCode(c, http.StatusBadGateway, "upstream_error", code, message)
		return code, true, true
	}
	if service.IsResponseCommitted(c) {
		return code, false, true
	}
	if c.Writer.Written() {
		contentType := c.Writer.Header().Get("Content-Type")
		if strings.EqualFold(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]), "application/json") {
			return code, false, true
		}
		streamStarted = true
	}
	h.handleStreamingAwareErrorWithCode(c, http.StatusBadGateway, "upstream_error", code, message, streamStarted)
	return code, true, true
}

// ensureForwardErrorResponse 在 Forward 返回错误但尚未写响应时补写统一错误响应。
func (h *OpenAIGatewayHandler) ensureForwardErrorResponse(c *gin.Context, streamStarted bool) bool {
	if c == nil || c.Writer == nil {
		return false
	}
	// 先停心跳再读 Writer 状态，避免与心跳 goroutine 竞争。
	compactKeepaliveCommitted := service.StopOpenAICompactSSEKeepaliveCommitted(c)
	if compactKeepaliveCommitted {
		streamStarted = true
	}
	imageKeepalivePresent := service.OpenAIImagesJSONKeepalivePresent(c)
	service.StopOpenAIImagesJSONKeepaliveCommitted(c)
	if c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled) {
		markGatewayClientCanceledStatus(c)
		return false
	}
	imageKeepalivePaddingOnly := false
	imageKeepaliveResponseWritten := false
	if imageKeepalivePresent {
		// 非流式 Images 的心跳只写空白。空白不能算作已给客户端最终响应：
		// 否则快速错误会被吞掉（客户端只看到 200 空白体），已写空白也不能
		// 阻止后续 failover。
		adjustedSize := service.OpenAIImagesJSONKeepaliveAdjustedWrittenSize(c)
		imageKeepalivePaddingOnly = adjustedSize < 0
		imageKeepaliveResponseWritten = adjustedSize >= 0
	}
	if service.IsResponseCommitted(c) || (!compactKeepaliveCommitted && imageKeepaliveResponseWritten) {
		return false
	}
	// 旧实现在 Writer.Written 时直接 return false，导致 ping 已 flush 之后的
	// 上游错误（http2 timeout、连接中断等）完全无法把错误传给客户端——
	// HTTP 200 已锁死，TCP 直接 EOF，Codex CLI 报 "stream closed before response.completed"。
	// 这里改成：Writer 已写过时强制走 streamStarted 分支，让
	// handleStreamingAwareError 通过 SSE 发协议合规的 response.failed。
	// 只有 Images JSON 心跳空白是例外：它不构成客户端已收到响应。
	if c.Writer.Written() && !imageKeepalivePaddingOnly {
		// A synchronous client error is already a complete response. Appending
		// an SSE terminal event would make its JSON body invalid.
		contentType := c.Writer.Header().Get("Content-Type")
		if strings.EqualFold(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]), "application/json") {
			return false
		}
		streamStarted = true
	}
	h.handleStreamingAwareError(c, http.StatusBadGateway, "upstream_error", "Upstream request failed", streamStarted)
	return true
}

// openAIForwardErrorAlreadyCommunicated reports whether Forward returned an
// error after it had already written the upstream terminal error response to
// the client.
//
// This matters for Responses streams (non-retryable `response.failed` events)
// and non-SSE JSON error responses: the handler must not append its generic
// fallback error or overwrite with 502. Streams that only emitted keepalive
// pings or partial SSE deltas still receive a protocol-compliant terminal event.
func openAIForwardErrorAlreadyCommunicated(c *gin.Context, writerSizeBeforeForward int, err error) bool {
	if err == nil || c == nil || c.Writer == nil {
		return false
	}
	currentSize := c.Writer.Size()
	if service.OpenAIImagesJSONKeepalivePresent(c) {
		currentSize = service.OpenAIImagesJSONKeepaliveAdjustedWrittenSize(c)
	} else if adjusted := service.OpenAICompactKeepaliveAdjustedWrittenSize(c); adjusted != currentSize {
		currentSize = adjusted
	}
	if currentSize == writerSizeBeforeForward {
		return false
	}

	contentType := strings.ToLower(strings.TrimSpace(strings.SplitN(c.Writer.Header().Get("Content-Type"), ";", 2)[0]))
	if contentType == "application/json" {
		return true
	}

	msg := strings.TrimSpace(err.Error())
	for _, prefix := range []string{
		"upstream response failed:",
		"non-streaming openai protocol error:",
	} {
		if strings.HasPrefix(msg, prefix) {
			return true
		}
	}
	return false
}

func shouldLogOpenAIForwardFailureAsWarn(c *gin.Context, wroteFallback bool) bool {
	if wroteFallback {
		return false
	}
	if c == nil || c.Writer == nil {
		return false
	}
	return c.Writer.Written()
}

// errorResponse returns OpenAI API format error response
// writeBodyTooLargePassthrough applies the error passthrough rules to the 413
// produced while reading the request body. It returns false when no rule
// matches, so the caller keeps the default 413 response.
func (h *OpenAIGatewayHandler) writeBodyTooLargePassthrough(c *gin.Context, status int, message string) bool {
	if status != http.StatusRequestEntityTooLarge || h.errorPassthroughService == nil {
		return false
	}
	defaultBody, err := json.Marshal(gin.H{"error": gin.H{"type": "invalid_request_error", "message": message}})
	if err != nil {
		return false
	}
	rule := h.errorPassthroughService.MatchRule("openai", status, defaultBody)
	if rule == nil {
		return false
	}
	respCode := status
	if !rule.PassthroughCode && rule.ResponseCode != nil {
		respCode = *rule.ResponseCode
	}
	msg := service.ExtractUpstreamErrorMessage(defaultBody)
	if !rule.PassthroughBody && rule.CustomMessage != nil {
		msg = *rule.CustomMessage
	}
	if rule.SkipMonitoring {
		c.Set(service.OpsSkipPassthroughKey, true)
	}
	h.errorResponse(c, respCode, "upstream_error", msg)
	return true
}

func (h *OpenAIGatewayHandler) errorResponse(c *gin.Context, status int, errType, message string) {
	if service.StopOpenAICompactSSEKeepaliveCommitted(c) {
		service.WriteOpenAICompactSSEFailureMessage(c, status, errType, message)
		return
	}
	c.JSON(status, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}

func setOpenAIClientTransportHTTP(c *gin.Context) {
	service.SetOpenAIClientTransport(c, service.OpenAIClientTransportHTTP)
}

func setOpenAIClientTransportWS(c *gin.Context) {
	service.SetOpenAIClientTransport(c, service.OpenAIClientTransportWS)
}

func ensureOpenAIPoolModeSessionHash(sessionHash string, account *service.Account) string {
	if sessionHash != "" || account == nil || !account.IsPoolMode() {
		return sessionHash
	}
	// 为当前请求生成一次性粘性会话键，确保同账号重试不会重新负载均衡到其他账号。
	return "openai-pool-retry-" + uuid.NewString()
}

func openAIWSIngressFallbackSessionSeed(userID, apiKeyID int64, groupID *int64) string {
	gid := int64(0)
	if groupID != nil {
		gid = *groupID
	}
	return fmt.Sprintf("openai_ws_ingress:%d:%d:%d", gid, userID, apiKeyID)
}

func isOpenAIWSUpgradeRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	return strings.Contains(strings.ToLower(strings.TrimSpace(r.Header.Get("Connection"))), "upgrade")
}

func closeOpenAIClientWS(conn *coderws.Conn, status coderws.StatusCode, reason string) {
	if conn == nil {
		return
	}
	reason = strings.TrimSpace(reason)
	if len(reason) > 120 {
		reason = reason[:120]
	}
	_ = conn.Close(status, reason)
	_ = conn.CloseNow()
}

const openAIWSImageGenerationUnsupportedMessage = "生图不支持ws的方式"

func writeOpenAIRemoteCompactionV2DisabledWSError(ctx context.Context, conn *coderws.Conn) {
	if conn == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	payload := []byte(`{"event_id":"evt_remote_compaction_v2_disabled","type":"error","error":{"type":"api_error","code":"remote_compaction_v2_disabled","message":"OpenAI Remote Compaction V2 is temporarily disabled"}}`)
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = conn.Write(writeCtx, coderws.MessageText, payload)
}

func writeOpenAIWSImageGenerationUnsupported(ctx context.Context, conn *coderws.Conn, model string) {
	if conn == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	model = strings.TrimSpace(model)
	payload, err := json.Marshal(gin.H{
		"event_id": "evt_image_generation_ws_unsupported",
		"type":     "response.failed",
		"response": gin.H{
			"object": "response",
			"status": "failed",
			"model":  model,
			"output": []any{},
			"error": gin.H{
				"type":    "invalid_request_error",
				"code":    "image_generation_ws_unsupported",
				"message": openAIWSImageGenerationUnsupportedMessage,
			},
		},
		"error": gin.H{
			"type":    "invalid_request_error",
			"code":    "image_generation_ws_unsupported",
			"message": openAIWSImageGenerationUnsupportedMessage,
		},
	})
	if err != nil {
		payload = []byte(`{"event_id":"evt_image_generation_ws_unsupported","type":"response.failed","response":{"object":"response","status":"failed","output":[],"error":{"type":"invalid_request_error","code":"image_generation_ws_unsupported","message":"生图不支持ws的方式"}},"error":{"type":"invalid_request_error","code":"image_generation_ws_unsupported","message":"生图不支持ws的方式"}}`)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = conn.Write(writeCtx, coderws.MessageText, payload)
}

func writeContentModerationWSError(ctx context.Context, conn *coderws.Conn, decision *service.ContentModerationDecision) {
	if conn == nil || decision == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	message := strings.TrimSpace(decision.Message)
	if message == "" {
		message = "content moderation blocked this request"
	}
	payload, err := json.Marshal(gin.H{
		"event_id": "evt_content_moderation_blocked",
		"type":     "error",
		"error": gin.H{
			"type":    "invalid_request_error",
			"code":    contentModerationErrorCode(decision),
			"message": message,
		},
	})
	if err != nil {
		payload = []byte(`{"event_id":"evt_content_moderation_blocked","type":"error","error":{"type":"invalid_request_error","code":"content_policy_violation","message":"content moderation blocked this request"}}`)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = conn.Write(writeCtx, coderws.MessageText, payload)
}

// isOpenAIWSClientCancellation reports whether a WebSocket proxy failure only
// reflects the client ending the session: a client-side normal close (1000) or
// a cancelled request context. Deadlines and all other failures keep their
// original attribution, so they still count against account health.
func isOpenAIWSClientCancellation(reqCtx context.Context, err error) bool {
	if err == nil {
		return false
	}
	var clientClose *service.OpenAIWSClientCloseError
	if errors.As(err, &clientClose) && clientClose.StatusCode() == coderws.StatusNormalClosure {
		return true
	}
	var reqCtxErr error
	if reqCtx != nil {
		reqCtxErr = reqCtx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(reqCtxErr, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, context.Canceled) && errors.Is(reqCtxErr, context.Canceled) {
		return true
	}
	// Upstream read/write wrappers name the upstream socket. A 1000 from the
	// upstream side is an upstream error and keeps its attribution.
	if !strings.Contains(err.Error(), "upstream websocket") {
		if coderws.CloseStatus(err) == coderws.StatusNormalClosure {
			return true
		}
		var closeErrPtr *coderws.CloseError
		if errors.As(err, &closeErrPtr) && closeErrPtr != nil && closeErrPtr.Code == coderws.StatusNormalClosure {
			return true
		}
	}
	return false
}

func writeOpenAIWSIngressLeaseLostFailedEvent(ctx context.Context, conn *coderws.Conn, model string) {
	if conn == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	model = strings.TrimSpace(model)
	const msg = "websocket ingress capacity lease lost; please reconnect"
	payload, err := json.Marshal(gin.H{
		"event_id": "evt_ws_ingress_lease_lost",
		"type":     "response.failed",
		"response": gin.H{
			"object": "response",
			"status": "failed",
			"model":  model,
			"output": []any{},
			"error": gin.H{
				"type":    "server_error",
				"code":    "ws_ingress_lease_lost",
				"message": msg,
			},
		},
		"error": gin.H{
			"type":    "server_error",
			"code":    "ws_ingress_lease_lost",
			"message": msg,
		},
	})
	if err != nil {
		payload = []byte(`{"event_id":"evt_ws_ingress_lease_lost","type":"response.failed","response":{"object":"response","status":"failed","output":[],"error":{"type":"server_error","code":"ws_ingress_lease_lost","message":"websocket ingress capacity lease lost; please reconnect"}},"error":{"type":"server_error","code":"ws_ingress_lease_lost","message":"websocket ingress capacity lease lost; please reconnect"}}`)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = conn.Write(writeCtx, coderws.MessageText, payload)
}

func summarizeWSCloseErrorForLog(err error) (string, string) {
	if err == nil {
		return "-", "-"
	}
	statusCode := coderws.CloseStatus(err)
	if statusCode == -1 {
		return "-", "-"
	}
	closeStatus := fmt.Sprintf("%d(%s)", int(statusCode), statusCode.String())
	closeReason := "-"
	var closeErr coderws.CloseError
	if errors.As(err, &closeErr) {
		reason := sanitizeWSCloseReasonForLog(closeErr.Reason, nil)
		if reason != "" {
			closeReason = reason
		}
	}
	return closeStatus, closeReason
}
