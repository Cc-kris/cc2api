package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// cursorResponsesUnsupportedFields are top-level Responses API parameters that
// Codex upstreams reject with "Unsupported parameter: ...". They must be
// stripped when forwarding a raw client body through the Responses-shape
// short-circuit in ForwardAsChatCompletions (see isResponsesShape branch).
// The normal Chat Completions → Responses conversion path is unaffected
// because ChatCompletionsRequest has no fields for these parameters — unknown
// fields are dropped naturally by json.Unmarshal. Kept semantically in sync
// with the list in openai_gateway_service.go:2034 used by the /v1/responses
// passthrough path.
var cursorResponsesUnsupportedFields = []string{
	"prompt_cache_retention",
	"safety_identifier",
	"metadata",
	"stream_options",
}

// applyOpenAIStructuredOutputCompatibility applies an explicit account-level
// compatibility downgrade for OpenAI-compatible upstreams that cannot handle
// strict JSON Schema output. Native mode leaves the request untouched.
//
// The downgrade is intentionally limited to response_format.type=json_schema:
// json_object and unrelated request fields must retain their original meaning.
func applyOpenAIStructuredOutputCompatibility(body []byte, account *Account) ([]byte, bool, string, error) {
	if account == nil || account.GetOpenAIStructuredOutputMode() != OpenAIStructuredOutputModeForceNonStrict {
		return body, false, "", nil
	}
	if gjson.GetBytes(body, "response_format.type").String() != "json_schema" ||
		!gjson.GetBytes(body, "response_format.json_schema").IsObject() {
		return body, false, "", nil
	}

	strict := gjson.GetBytes(body, "response_format.json_schema.strict")
	if strict.Exists() && strict.Type != gjson.True {
		return body, false, "", nil
	}
	requestedStrict := "omitted"
	if strict.Exists() {
		requestedStrict = strict.Raw
	}

	updated, err := sjson.SetBytes(body, "response_format.json_schema.strict", false)
	if err != nil {
		return body, false, requestedStrict, fmt.Errorf("set response_format.json_schema.strict=false: %w", err)
	}
	return updated, true, requestedStrict, nil
}

// ForwardAsChatCompletions accepts a Chat Completions request body, converts it
// to OpenAI Responses API format, forwards to the OpenAI upstream, and converts
// the response back to Chat Completions format.
//
// 历史背景：该函数原本对所有 OpenAI 账号无差别走 CC→Responses 转换 + /v1/responses
// 端点——这在 OAuth（ChatGPT 内部 API 仅支持 Responses）和官方 APIKey 账号上是
// 正确的，但 sub2api 接入 DeepSeek/Kimi/GLM 等第三方 OpenAI 兼容上游后假设破裂：
// 这些上游普遍只支持 /v1/chat/completions，无 /v1/responses 端点。
//
// 当前路由策略（基于账号覆盖模式/探测标记，详见 openai_compat.ShouldUseResponsesAPI）：
//   - APIKey 账号 + 强制或探测确认不支持 Responses → 走 forwardAsRawChatCompletions
//     直转上游 /v1/chat/completions，不做协议转换
//   - 其他所有情况（OAuth、APIKey 强制/探测确认支持、未探测）→ 走原有 CC→Responses
//     转换路径（保留旧行为，存量未探测账号零兼容破坏）
func (s *OpenAIGatewayService) ForwardAsChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	promptCacheKey string,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	beginUpstreamResponseModelObservation(c) // V03-R11：每次转发尝试重置上游响应模型观测（本路径未接观测时保持为空，避免沿用上次尝试的值）
	// Do not inherit a previous failover attempt's endpoint; this entry records
	// its own when it forwards through raw Chat Completions.
	ClearActualOpenAIUpstreamEndpoint(c)
	return s.forwardAsChatCompletions(ctx, c, account, body, promptCacheKey, defaultMappedModel, false)
}

func (s *OpenAIGatewayService) forwardAsChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	promptCacheKey string,
	defaultMappedModel string,
	compatPromptCacheTenantIsolated bool,
) (*OpenAIForwardResult, error) {
	rememberOpenCodeInboundBody(c, body)
	if account.IsGrok() {
		if account.IsGrokOAuth() {
			if eligible, reason := grokChatResponsesBridgeEligibility(body); eligible {
				return s.forwardGrokChatCompletionsViaResponses(ctx, c, account, body, promptCacheKey, defaultMappedModel)
			} else {
				logger.L().Debug("grok chat_completions: using raw fallback",
					zap.Int64("account_id", account.ID),
					zap.String("reason", reason),
				)
			}
		}
		return s.forwardAsRawChatCompletions(ctx, c, account, body, defaultMappedModel)
	}
	compatBody, downgraded, requestedStrict, compatErr := applyOpenAIStructuredOutputCompatibility(body, account)
	if compatErr != nil {
		return nil, compatErr
	}
	if downgraded {
		body = compatBody
		logger.L().Info("openai_chat_completions.structured_output_downgraded",
			zap.Int64("account_id", account.ID),
			zap.String("account_name", account.Name),
			zap.String("requested_strict", requestedStrict),
			zap.String("effective_strict", "false"),
			zap.String("reason", "upstream_compatibility_mode"),
		)
	}

	isResponsesShape := !gjson.GetBytes(body, "messages").Exists() && gjson.GetBytes(body, "input").Exists()
	inboundProtocol := APIProtocolChatCompletions
	if isResponsesShape {
		inboundProtocol = APIProtocolResponses
	}
	convertResponsesShape := isResponsesShape && (account.routesByModel() || account.IsAdaptiveAPIProtocol() || account.hasConfiguredProtocolRules())
	// 上游协议统一由 resolveUpstreamProtocolForRequest 判定。
	routingModel := upstreamRoutingModel(account, body, defaultMappedModel)
	if account.IsOpenCodeGo() && IsOpenCodeUnsupportedModel(routingModel) {
		return nil, writeOpenCodeUnsupportedModelError(c, false, routingModel)
	}
	upstreamProtocol, routeErr := s.resolveUpstreamProtocolForRequest(ctx, account, inboundProtocol, routingModel, body)
	if routeErr != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", routeErr.Error())
		return nil, routeErr
	}
	switch upstreamProtocol {
	case APIProtocolAnthropic:
		// /v1/chat/completions 入口无论入站为标准 Chat 还是 Cursor Responses 形状，
		// 均统一走 forwardChatCompletionsViaNativeAnthropic：完整保留输入并在下游
		// 始终输出 Chat Completions 协议（JSON 或 Chat chunks + [DONE]）。
		return s.forwardChatCompletionsViaNativeAnthropic(ctx, c, account, body, defaultMappedModel)
	case APIProtocolChatCompletions:
		if convertResponsesShape {
			chatBody, err := s.convertResponsesShapedChatBody(body)
			if err != nil {
				return nil, err
			}
			body = chatBody
		}
		return s.forwardAsRawChatCompletions(ctx, c, account, body, defaultMappedModel)
	}

	startTime := time.Now()

	// 1. Parse Chat Completions request
	var chatReq apicompat.ChatCompletionsRequest
	if err := json.Unmarshal(body, &chatReq); err != nil {
		return nil, fmt.Errorf("parse chat completions request: %w", err)
	}
	originalModel := chatReq.Model
	ctx = upstreamErrorModelContext(ctx, []string{originalModel})
	clientStream := chatReq.Stream
	includeUsage := chatReq.StreamOptions != nil && chatReq.StreamOptions.IncludeUsage

	// 2. Resolve model mapping early so compat prompt_cache_key injection can
	// derive a stable seed from the final upstream model family.
	billingModel := resolveOpenAIForwardModel(account, originalModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	if err := validateGPT61TerraCompatRequest(body, upstreamModel); err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	if err := validateGPT61SolCompatRequest(body, upstreamModel); err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}

	promptCacheKey = strings.TrimSpace(promptCacheKey)
	compatPromptCacheInjected := false
	if promptCacheKey == "" && !isResponsesShape && (account.UsesOpenAICodexProtocol() || account.IsOpenAIApiKey()) && shouldAutoInjectPromptCacheKeyForCompat(upstreamModel) {
		promptCacheKey = deriveCompatPromptCacheKey(&chatReq, upstreamModel)
		compatPromptCacheInjected = promptCacheKey != ""
		if compatPromptCacheInjected && account.IsOpenAIApiKey() {
			promptCacheKey = isolateOpenAISessionID(getAPIKeyIDFromContext(c), promptCacheKey)
			compatPromptCacheTenantIsolated = true
		}
	}

	// 3. Build the upstream (Responses API) body.
	//
	// Cursor compatibility: some clients (notably Cursor cloud) send Responses
	// API shaped bodies — `input: [...]` with no `messages` field — to the
	// /v1/chat/completions URL. Running those through ChatCompletionsToResponses
	// would silently drop Cursor's `input` array (the struct has no Input field)
	// and produce `input: null`, which Codex upstreams reject with
	// "Invalid type for 'input': expected a string, but got an object".
	//
	// Detect that shape and forward the raw body as-is, only rewriting `model`
	// to the resolved upstream model. The downstream codex OAuth transform will
	// still normalize store/stream/instructions/etc.
	var (
		responsesReq  *apicompat.ResponsesRequest
		responsesBody []byte
		err           error
	)
	if isResponsesShape {
		responsesBody, err = sjson.SetBytes(body, "model", upstreamModel)
		if err != nil {
			return nil, fmt.Errorf("rewrite model in responses-shape body: %w", err)
		}
		// Strip Responses API parameters that no Codex upstream accepts.
		// Because this branch forwards the raw body (the normal path rebuilds
		// it from ChatCompletionsRequest and drops unknown fields naturally),
		// we must filter these fields explicitly here — otherwise the upstream
		// rejects the request with "Unsupported parameter: ...".
		for _, field := range cursorResponsesUnsupportedFields {
			if stripped, derr := sjson.DeleteBytes(responsesBody, field); derr == nil {
				responsesBody = stripped
			}
		}
		responsesBody, normalizedServiceTier, err := normalizeResponsesBodyServiceTier(responsesBody)
		if err != nil {
			return nil, fmt.Errorf("normalize service_tier in responses-shape body: %w", err)
		}
		// Minimal stub populated from the raw body so downstream billing
		// propagation (ServiceTier, ReasoningEffort) keeps working.
		responsesReq = &apicompat.ResponsesRequest{
			Model:       upstreamModel,
			ServiceTier: normalizedServiceTier,
		}
		if effort := gjson.GetBytes(responsesBody, "reasoning.effort").String(); effort != "" {
			responsesReq.Reasoning = &apicompat.ResponsesReasoning{Effort: effort}
		}
	} else {
		// Normal path: convert Chat Completions → Responses.
		// ChatCompletionsToResponses always sets Stream=true (upstream always streams).
		responsesReq, err = chatCompletionsToResponses(s.cfg, &chatReq)
		if err != nil {
			return nil, fmt.Errorf("convert chat completions to responses: %w", err)
		}
		responsesReq.Model = upstreamModel
		normalizeResponsesRequestServiceTier(responsesReq)
		responsesBody, err = json.Marshal(responsesReq)
		if err != nil {
			return nil, fmt.Errorf("marshal responses request: %w", err)
		}
	}

	logFields := []zap.Field{
		zap.Int64("account_id", account.ID),
		zap.String("original_model", originalModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
		zap.Bool("stream", clientStream),
		zap.Bool("responses_shape", isResponsesShape),
	}
	if compatPromptCacheInjected {
		logFields = append(logFields,
			zap.Bool("compat_prompt_cache_key_injected", true),
			zap.String("compat_prompt_cache_key_sha256", hashSensitiveValueForLog(promptCacheKey)),
		)
	}
	logger.L().Debug("openai chat_completions: model mapping applied", logFields...)

	if account.UsesOpenAICodexProtocol() {
		var reqBody map[string]any
		if err := json.Unmarshal(responsesBody, &reqBody); err != nil {
			return nil, fmt.Errorf("unmarshal for codex transform: %w", err)
		}
		isJSONObjectFormat := strings.EqualFold(strings.TrimSpace(gjson.GetBytes(responsesBody, "text.format.type").String()), "json_object")
		codexResult := applyCodexOAuthTransformWithOptions(reqBody, codexOAuthTransformOptions{
			SkipDefaultInstructions:               !isResponsesShape,
			OmitPromotedSystemMessagesFromInput:   !isResponsesShape && !isJSONObjectFormat,
			PreservePromotedSystemMessagesInInput: !isResponsesShape && isJSONObjectFormat,
		})
		if codexResult.NormalizedModel != "" {
			upstreamModel = codexResult.NormalizedModel
		}
		if codexResult.PromptCacheKey != "" {
			promptCacheKey = codexResult.PromptCacheKey
		} else if promptCacheKey != "" {
			reqBody["prompt_cache_key"] = promptCacheKey
		}
		responsesBody, err = json.Marshal(reqBody)
		if err != nil {
			return nil, fmt.Errorf("remarshal after codex transform: %w", err)
		}
	}
	if account.Type == AccountTypeAPIKey {
		if trimmedKey := strings.TrimSpace(promptCacheKey); trimmedKey != "" {
			var reqBody map[string]any
			if err := json.Unmarshal(responsesBody, &reqBody); err != nil {
				return nil, fmt.Errorf("unmarshal for prompt cache key injection: %w", err)
			}
			if existing, ok := reqBody["prompt_cache_key"].(string); !ok || strings.TrimSpace(existing) == "" {
				reqBody["prompt_cache_key"] = trimmedKey
				responsesBody, err = json.Marshal(reqBody)
				if err != nil {
					return nil, fmt.Errorf("remarshal after prompt cache key injection: %w", err)
				}
			}
		}
	}

	// 4b. Apply OpenAI fast policy (may filter service_tier or block the request).
	updatedBody, policyErr := s.applyOpenAIFastPolicyToBody(ctx, account, upstreamModel, responsesBody)
	if policyErr != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(policyErr, &blocked) {
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
			writeChatCompletionsError(c, http.StatusForbidden, "permission_error", blocked.Message)
		}
		return nil, policyErr
	}
	responsesBody = updatedBody

	// 5. Get access token
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}

	// 6. Build upstream request
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	cancelUpstream := func() {}
	if clientStream {
		upstreamCtx, cancelUpstream = context.WithCancel(upstreamCtx)
	}
	defer cancelUpstream()
	upstreamReq, err := s.buildUpstreamRequest(upstreamCtx, c, account, responsesBody, token, true, promptCacheKey, false)
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}

	if promptCacheKey != "" {
		sessionKey := promptCacheKey
		if !compatPromptCacheTenantIsolated {
			sessionKey = isolateOpenAISessionID(getAPIKeyIDFromContext(c), promptCacheKey)
		}
		upstreamReq.Header.Set("session_id", generateSessionUUID(sessionKey))
	}

	// 7. Send request
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	// Chat→Responses conversion sends to the Responses endpoint.
	SetActualOpenAIUpstreamEndpoint(c, "/v1/responses")
	upstreamStart := time.Now()
	resp, err := s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	defer func() {
		cancelUpstream()
		_ = resp.Body.Close()
	}()

	// 8. Handle error response with failover
	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		completeErrorBody := len(respBody) < 2<<20
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(respBody))

		upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
		upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
		if !agentIdentityTaskRecoveryWasTried(ctx) && s.isAgentIdentityAccount(ctx, account) && isAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, respBody) {
			expectedTaskID := account.GetCredential("task_id")
			if err := s.recoverAgentIdentityTask(ctx, account, expectedTaskID); err != nil {
				return nil, fmt.Errorf("agent identity task recovery failed: %w", err)
			}
			return s.ForwardAsChatCompletions(markAgentIdentityTaskRecoveryTried(ctx), c, account, body, promptCacheKey, defaultMappedModel)
		}
		if account.Type == AccountTypeAPIKey &&
			openai_compat.ResolveResponsesSupport(account.Extra) == openai_compat.ResponsesSupportUnknown &&
			!isResponsesEndpointSupportedByStatus(resp.StatusCode) {
			logger.L().Info("openai chat_completions: /responses unsupported, falling back to raw chat completions",
				zap.Int64("account_id", account.ID),
				zap.Int("upstream_status", resp.StatusCode),
				zap.String("upstream_message", upstreamMsg),
			)
			return s.forwardAsRawChatCompletions(ctx, c, account, body, defaultMappedModel)
		}
		responsesMode, _ := account.Extra[openai_compat.ExtraKeyResponsesMode].(string)
		if account.IsOpenAIApiKey() &&
			openai_compat.NormalizeResponsesSupportMode(responsesMode) == openai_compat.ResponsesSupportModeAuto &&
			openai_compat.ResolveResponsesSupport(account.Extra) == openai_compat.ResponsesSupportYes &&
			!isResponsesShape &&
			(ctx == nil || ctx.Err() == nil) &&
			(c.Request == nil || c.Request.Context().Err() == nil) &&
			!IsResponseCommitted(c) &&
			!c.Writer.Written() &&
			completeErrorBody &&
			isConvertedResponsesInputStringRejection(resp.StatusCode, respBody) {
			logger.L().Info("openai chat_completions: structured Responses input rejected, falling back to raw chat completions",
				zap.Int64("account_id", account.ID),
				zap.Int("upstream_status", resp.StatusCode),
			)
			return s.forwardAsRawChatCompletions(ctx, c, account, body, defaultMappedModel)
		}
		if account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode) && !isUserContentRejectionBody(respBody) && !isOpenAIDeterministicRequestError(resp.StatusCode, respBody) && !isOpenAIContextWindowError(upstreamMsg, respBody) && !isOpenAIRequestBodyTooLargeError(resp.StatusCode, upstreamMsg, respBody) {
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			return nil, poolModeStatusFailover(resp, account)
		}
		// 检测 cyber_policy：标记但不 failover
		if detected, code, msg := detectOpenAICyberPolicy(respBody); detected {
			MarkOpsCyberPolicy(c, CyberPolicyMark{
				Code:           code,
				Message:        msg,
				Body:           string(respBody),
				UpstreamStatus: resp.StatusCode,
			})
		}
		if s.shouldFailoverOpenAIUpstreamResponse(ctx, resp.StatusCode, upstreamMsg, respBody) {
			upstreamDetail := ""
			if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
				maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
				if maxBytes <= 0 {
					maxBytes = 2048
				}
				upstreamDetail = truncateString(string(respBody), maxBytes)
			}
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "failover",
				Message:            upstreamMsg,
				Detail:             upstreamDetail,
			})
			shouldDisable := s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, upstreamModel)
			retryableOnSameAccount := !shouldDisable &&
				!isOpenAIContextWindowError(upstreamMsg, respBody) &&
				!isOpenAIRequestBodyTooLargeError(resp.StatusCode, upstreamMsg, respBody) &&
				(account.IsPoolModeRetryableStatus(resp.StatusCode) || isOpenAITransientProcessingError(resp.StatusCode, upstreamMsg, respBody))
			return nil, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, shouldDisable, retryableOnSameAccount)
		}
		return s.handleChatCompletionsErrorResponse(resp, c, account, originalModel)
	}

	// 9. Handle normal response
	var result *OpenAIForwardResult
	var handleErr error
	if clientStream {
		result, handleErr = s.handleChatStreamingResponse(resp, c, account, originalModel, billingModel, upstreamModel, includeUsage, startTime)
	} else {
		result, handleErr = s.handleChatBufferedStreamingResponse(resp, c, account, originalModel, billingModel, upstreamModel, startTime)
	}

	// Propagate ServiceTier and ReasoningEffort to result for billing
	if handleErr == nil && result != nil {
		if responsesReq.ServiceTier != "" {
			st := responsesReq.ServiceTier
			result.ServiceTier = &st
		}
		if responsesReq.Reasoning != nil && responsesReq.Reasoning.Effort != "" {
			re := responsesReq.Reasoning.Effort
			result.ReasoningEffort = &re
		}
	}

	// Extract and save Codex usage snapshot from response headers (for OAuth accounts)
	if handleErr == nil && account.UsesOpenAICodexProtocol() {
		if snapshot := ParseCodexRateLimitHeaders(resp.Header); snapshot != nil {
			s.updateCodexUsageSnapshot(ctx, account.ID, snapshot)
		}
	} else if handleErr == nil && account.IsShadow() && account.ParentAccountID != nil {
		notifyOpenAIAutoReset(*account.ParentAccountID)
	}

	return result, handleErr
}

var responsesInputStringValidationError = regexp.MustCompile(`^['"]loc['"]\s*:\s*\(\s*['"]body['"]\s*,\s*['"]input['"]\s*,\s*['"]str['"]\s*\)$`)
var responsesStringValidationMessage = regexp.MustCompile(`^['"]msg['"]\s*:\s*['"]Input should be a valid string['"]$`)
var responsesStringValidationType = regexp.MustCompile(`^['"]type['"]\s*:\s*['"]string_type['"]$`)
var responsesValidationErrors = regexp.MustCompile(`(?s)^([1-9][0-9]*) validation errors?(?: for [^\r\n:]+)?:\s*(\[.*\])$`)
var responsesInvalidInputTypeMessage = regexp.MustCompile(`(?i)^(?:Invalid type for ['"]input['"]:\s*)?Expected a string(?: for input)?, but got an (?:array|object) instead\.?$`)

func isResponsesInputStringValidationMessage(message string) bool {
	match := responsesValidationErrors.FindStringSubmatch(strings.TrimSpace(message))
	if match == nil {
		return false
	}
	entries, ok := splitResponsesValidationFields(match[2][1 : len(match[2])-1])
	count, err := strconv.Atoi(match[1])
	if !ok || err != nil || count != len(entries) {
		return false
	}
	matched := false
	for _, entry := range entries {
		if !strings.HasPrefix(entry, "{") || !strings.HasSuffix(entry, "}") {
			return false
		}
		fields, ok := splitResponsesValidationFields(entry[1 : len(entry)-1])
		if !ok {
			return false
		}
		location, message, stringType := false, false, false
		keys := make(map[string]bool, len(fields))
		for _, field := range fields {
			key, value, found := strings.Cut(field, ":")
			key = strings.TrimSpace(key)
			if !found || len(key) < 3 || (key[0] != '\'' && key[0] != '"') || key[len(key)-1] != key[0] || strings.TrimSpace(value) == "" || keys[key[1:len(key)-1]] {
				return false
			}
			keys[key[1:len(key)-1]] = true
			location = location || responsesInputStringValidationError.MatchString(field)
			message = message || responsesStringValidationMessage.MatchString(field)
			stringType = stringType || responsesStringValidationType.MatchString(field)
		}
		matched = matched || (location && message && stringType)
	}
	return matched
}

func splitResponsesValidationFields(value string) ([]string, bool) {
	var fields []string
	var brackets []byte
	var quote byte
	escaped := false
	start := 0
	for index := 0; index < len(value); index++ {
		character := value[index]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if character == '\\' {
				escaped = true
			} else if character == quote {
				quote = 0
			}
			continue
		}
		switch character {
		case '\'', '"':
			quote = character
		case '{', '[', '(':
			brackets = append(brackets, character)
		case '}', ']', ')':
			if len(brackets) == 0 {
				return nil, false
			}
			opening := brackets[len(brackets)-1]
			if (character == '}' && opening != '{') || (character == ']' && opening != '[') || (character == ')' && opening != '(') {
				return nil, false
			}
			brackets = brackets[:len(brackets)-1]
		case ',':
			if len(brackets) == 0 {
				field := strings.TrimSpace(value[start:index])
				if field == "" {
					return nil, false
				}
				fields = append(fields, field)
				start = index + 1
			}
		}
	}
	if quote != 0 || len(brackets) != 0 {
		return nil, false
	}
	if field := strings.TrimSpace(value[start:]); field != "" {
		fields = append(fields, field)
	}
	return fields, len(fields) > 0
}

func isConvertedResponsesInputStringRejection(status int, responseBody []byte) bool {
	if status != http.StatusBadRequest || !json.Valid(responseBody) {
		return false
	}
	envelope := gjson.ParseBytes(responseBody)
	for _, object := range []gjson.Result{envelope, envelope.Get("error")} {
		if !object.IsObject() {
			return false
		}
		keys := make(map[string]bool)
		unambiguous := true
		object.ForEach(func(key, value gjson.Result) bool {
			name := key.String()
			if keys[name] {
				unambiguous = false
				return false
			}
			keys[name] = true
			switch name {
			case "usage", "output", "output_text", "choices", "tool_calls", "response", "status", "incomplete_details":
				unambiguous = false
			case "code":
				code := strings.ToLower(strings.TrimSpace(value.String()))
				unambiguous = code == "" || code == "invalid_type" || code == "invalid_request_error"
			case "param":
				param := strings.ToLower(strings.TrimSpace(value.String()))
				unambiguous = param == "" || param == "input"
			case "type":
				errorType := strings.ToLower(strings.TrimSpace(value.String()))
				unambiguous = errorType == "" || errorType == "invalid_type" || errorType == "invalid_request_error"
			}
			return unambiguous
		})
		if !unambiguous {
			return false
		}
	}
	message := gjson.GetBytes(responseBody, "error.message").String()
	if isResponsesInputStringValidationMessage(message) {
		return true
	}
	code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(responseBody, "error.code").String()))
	typ := strings.ToLower(strings.TrimSpace(gjson.GetBytes(responseBody, "error.type").String()))
	if code != "invalid_type" && typ != "invalid_type" {
		return false
	}
	param := strings.ToLower(strings.TrimSpace(gjson.GetBytes(responseBody, "error.param").String()))
	if param != "input" {
		return false
	}
	message = strings.ToLower(strings.TrimSpace(message))
	return responsesInvalidInputTypeMessage.MatchString(message)
}

func normalizeResponsesRequestServiceTier(req *apicompat.ResponsesRequest) {
	if req == nil {
		return
	}
	req.ServiceTier = normalizedOpenAIServiceTierValue(req.ServiceTier)
}

func normalizeResponsesBodyServiceTier(body []byte) ([]byte, string, error) {
	if len(body) == 0 {
		return body, "", nil
	}
	rawServiceTier := gjson.GetBytes(body, "service_tier").String()
	if rawServiceTier == "" {
		return body, "", nil
	}
	normalizedServiceTier := normalizedOpenAIServiceTierValue(rawServiceTier)
	if normalizedServiceTier == "" {
		trimmed, err := sjson.DeleteBytes(body, "service_tier")
		return trimmed, "", err
	}
	if normalizedServiceTier == rawServiceTier {
		return body, normalizedServiceTier, nil
	}
	trimmed, err := sjson.SetBytes(body, "service_tier", normalizedServiceTier)
	return trimmed, normalizedServiceTier, err
}

func normalizedOpenAIServiceTierValue(raw string) string {
	normalized := normalizeOpenAIServiceTier(raw)
	if normalized == nil {
		return ""
	}
	return *normalized
}

// handleChatCompletionsErrorResponse reads an upstream error and returns it in
// OpenAI Chat Completions error format.
func (s *OpenAIGatewayService) handleChatCompletionsErrorResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	requestedModel ...string,
) (*OpenAIForwardResult, error) {
	return s.handleCompatErrorResponse(resp, c, account, writeChatCompletionsError, requestedModel...)
}

// chatTerminalFailedFailover builds the typed failover error for an ordinary
// response.failed terminal on the Chat path. The normalized ResponseBody keeps
// rule matching working, and RawFailedEvent keeps the exact upstream event.
func (s *OpenAIGatewayService) chatTerminalFailedFailover(c *gin.Context, account *Account, requestID string, payload []byte, headers http.Header, canonicalModel ...string) *UpstreamFailoverError {
	failure := s.newOpenAIStreamFailoverErrorWithModel(c, account, false, requestID, payload, extractOpenAISSEErrorMessage(payload), firstRequestedModel(canonicalModel), headers)
	failure.RawFailedEvent = append([]byte(nil), payload...)
	return failure
}

func chatContextWindowRejectionBody(payload []byte) gin.H {
	msg := extractOpenAISSEErrorMessage(payload)
	if !isOpenAIContextWindowError(msg, payload) {
		return nil
	}
	if msg == "" {
		msg = "The input exceeds the context window"
	}
	return gin.H{
		"type":    "invalid_request_error",
		"code":    "context_length_exceeded",
		"message": msg,
	}
}

// chatContentRejectionBody returns the Chat error object for a response.failed
// terminal that carries a content-policy code (moderation_blocked and similar).
// It returns nil for every other terminal. Only sanitized upstream fields are kept.
func chatContentRejectionBody(payload []byte) gin.H {
	errObj := gjson.GetBytes(payload, "response.error")
	if !errObj.Exists() {
		return nil
	}
	body := []byte(`{"error":` + errObj.Raw + `}`)
	if !isUserContentRejectionBody(body) {
		return nil
	}
	errType := sanitizeUpstreamErrorMessage(strings.TrimSpace(gjson.GetBytes(body, "error.type").String()))
	if errType == "" {
		errType = "invalid_request_error"
	}
	message := sanitizeUpstreamErrorMessage(strings.TrimSpace(gjson.GetBytes(body, "error.message").String()))
	if message == "" {
		message = "Upstream rejected the request content"
	}
	out := gin.H{"type": errType, "message": message}
	if code := sanitizeUpstreamErrorMessage(strings.TrimSpace(gjson.GetBytes(body, "error.code").String())); code != "" {
		out["code"] = code
	}
	if param := sanitizeUpstreamErrorMessage(strings.TrimSpace(gjson.GetBytes(body, "error.param").String())); param != "" {
		out["param"] = param
	}
	return out
}

// chatContentRejectionError is the internal error for a content rejection. It is
// a plain error, so failover never switches accounts for it.
func chatContentRejectionError(requestID string, errObj gin.H) error {
	message, _ := errObj["message"].(string)
	return fmt.Errorf("upstream content rejection (request_id=%s): %s", requestID, message)
}

// writeChatContentRejection writes a content rejection to the client and marks the
// response committed, so the handler's generic 502 fallback stays silent. Before
// any byte is written it sends a 400 JSON error. After output has started it sends
// one SSE error frame and nothing else (no finish, no [DONE]).
func writeChatContentRejection(c *gin.Context, errObj gin.H) {
	MarkResponseCommitted(c)
	if !c.Writer.Written() {
		c.JSON(http.StatusBadRequest, gin.H{"error": errObj})
		return
	}
	encoded, _ := json.Marshal(gin.H{"error": errObj})
	if _, err := fmt.Fprintf(c.Writer, "data: %s\n\n", encoded); err == nil {
		c.Writer.Flush()
	}
}

// handleChatBufferedStreamingResponse reads all Responses SSE events from the
// upstream, finds the terminal event, converts to a Chat Completions JSON
// response, and writes it to the client.
func (s *OpenAIGatewayService) handleChatBufferedStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	terminal, usage, acc, err := s.readOpenAICompatBufferedTerminal(resp, c, account, "openai chat_completions buffered", requestID, func(payload []byte) error {
		if err := writeOpenAIResponseFailedRule(c, account, false, requestID, payload, writeChatCompletionsError); err != nil {
			return err
		}
		if errObj := chatContextWindowRejectionBody(payload); errObj != nil {
			msg, _ := errObj["message"].(string)
			setOpsUpstreamError(c, http.StatusBadRequest, msg, "")
			writeChatContentRejection(c, errObj)
			return wrapOpenAIContextWindowError(fmt.Errorf("upstream context window exceeded (request_id=%s): %s", requestID, msg))
		}
		if errObj := chatContentRejectionBody(payload); errObj != nil {
			writeChatContentRejection(c, errObj)
			return chatContentRejectionError(requestID, errObj)
		}
		// No custom rule matched: an ordinary failed terminal must not become a Chat success.
		return s.chatTerminalFailedFailover(c, account, requestID, payload, resp.Header, upstreamModel)
	})
	if err != nil {
		return nil, s.newOpenAICompatBufferedReadFailoverError(c, account, resp, requestID, err)
	}

	if terminal == nil {
		wasWritten := c.Writer.Written()
		writeChatCompletionsError(c, http.StatusBadGateway, "api_error", "Upstream stream ended without a terminal response event")
		if !wasWritten {
			MarkResponseCommitted(c)
		}
		return nil, fmt.Errorf("upstream stream ended without terminal event")
	}
	finalResponse := terminal.Response

	// Carry the selected terminal usage into the buffered Chat response as well.
	finalResponse.Usage = openAICompatTerminalUsage(terminal)
	if requiresBillableGrokChatUsage(account, originalModel, billingModel, upstreamModel, finalResponse.Model, channelRequestedModelFromGin(c)) {
		if finalResponse.Usage != nil {
			usage.CacheCreationInputTokens = finalResponse.Usage.CacheCreationInputTokens
		}
		if (finalResponse.Status == "" || finalResponse.Status == "completed") && !hasBillableGrokChatUsage(usage) {
			return nil, newGrokMissingUsageFailoverError(c, account, firstNonEmpty(requestID, resp.Header.Get("xai-request-id")))
		}
	}

	// When the terminal event has an empty output array, reconstruct from
	// accumulated delta events so the client receives the full content.
	acc.SupplementResponseOutput(finalResponse)

	chatResp := apicompat.ResponsesToChatCompletions(finalResponse, originalModel)
	if isOpenAIChatCompletionsSilentRefusal(chatResp) {
		return nil, newOpenAISilentRefusalFailoverError(c, account, requestID)
	}

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	// The upstream response is SSE, but this branch converts it into a buffered
	// Chat Completions JSON response. Override the copied upstream content type.
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.JSON(http.StatusOK, chatResp)

	billingPayload, _ := json.Marshal(finalResponse)
	return &OpenAIForwardResult{
		RequestID:                   requestID,
		Usage:                       usage,
		Model:                       originalModel,
		BillingModel:                billingModel,
		UpstreamModel:               upstreamModel,
		UpstreamResponseModel:       ObservedUpstreamResponseModel(c),
		UpstreamResponseServiceTier: usage.ResponseServiceTier,
		Stream:                      false,
		Duration:                    time.Since(startTime),
		UpstreamBillingPayload:      billingPayload,
	}, nil
}

func (s *OpenAIGatewayService) newOpenAICompatBufferedReadFailoverError(
	c *gin.Context,
	account *Account,
	resp *http.Response,
	requestID string,
	err error,
) error {
	var readErr *openAICompatBufferedReadError
	if !errors.As(err, &readErr) || readErr == nil || errors.Is(readErr.cause, bufio.ErrTooLong) {
		return err
	}
	var requestContext context.Context
	if c != nil && c.Request != nil {
		requestContext = c.Request.Context()
	}
	if !shouldClassifyOpenAIUpstreamStreamReadError(readErr.cause, requestContext) {
		return err
	}

	classifiedErr := newOpenAIUpstreamStreamReadError(readErr.cause)
	code, message, ok := OpenAIUpstreamStreamReadErrorDetails(classifiedErr)
	if !ok {
		return err
	}
	payload, _ := json.Marshal(gin.H{
		"error": gin.H{
			"type":    "upstream_error",
			"code":    code,
			"message": message,
		},
	})
	var responseHeaders http.Header
	if resp != nil {
		responseHeaders = resp.Header
	}
	failoverErr := s.newOpenAIStreamFailoverError(c, account, false, requestID, payload, message, responseHeaders)
	// 保留稳定错误码，确保重试耗尽后客户端和错误透传规则仍能识别传输故障。
	failoverErr.ResponseBody = payload
	return failoverErr
}

// handleChatStreamingResponse reads Responses SSE events from upstream,
// converts each to Chat Completions SSE chunks, and writes them to the client.
func (s *OpenAIGatewayService) handleChatStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	includeUsage bool,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	headersWritten := false
	writeStreamHeaders := func() {
		if headersWritten {
			return
		}
		headersWritten = true
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
		}
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		c.Writer.Header().Set("Connection", "keep-alive")
		c.Writer.Header().Set("X-Accel-Buffering", "no")
		c.Writer.WriteHeader(http.StatusOK)
	}

	state := apicompat.NewResponsesEventToChatState()
	state.Model = originalModel
	state.IncludeUsage = includeUsage

	var usage OpenAIUsage
	var tierObserver openAIResponseServiceTierObserver
	var firstTokenMs *int
	var billingPayload []byte
	firstChunk := true
	clientDisconnected := false
	clientOutputStarted := false
	upstreamTerminalEvent := ""
	pendingSSE := make([]string, 0, 4)
	refusalDetector := newOpenAIChatSilentRefusalDetector()

	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, nil))

	streamInterval := s.openAICompatStreamIdleTimeout(account)
	var intervalTicker *time.Ticker
	if streamInterval > 0 {
		intervalTicker = time.NewTicker(streamInterval)
		defer intervalTicker.Stop()
	}
	var intervalCh <-chan time.Time
	if intervalTicker != nil {
		intervalCh = intervalTicker.C
	}

	resultWithUsage := func() *OpenAIForwardResult {
		var reqCtxErr error
		if c != nil && c.Request != nil {
			reqCtxErr = c.Request.Context().Err()
		}
		return &OpenAIForwardResult{
			RequestID:                   requestID,
			Usage:                       usage,
			Model:                       originalModel,
			BillingModel:                billingModel,
			UpstreamModel:               upstreamModel,
			UpstreamResponseModel:       ObservedUpstreamResponseModel(c),
			UpstreamResponseServiceTier: tierObserver.ServiceTier(),
			Stream:                      true,
			ClientDisconnect:            clientDisconnected || reqCtxErr != nil,
			UpstreamTerminalEvent:       upstreamTerminalEvent,
			Duration:                    time.Since(startTime),
			FirstTokenMs:                firstTokenMs,
			UpstreamBillingPayload:      append([]byte(nil), billingPayload...),
		}
	}

	requireUsage := requiresBillableGrokChatUsage(account, originalModel, billingModel, upstreamModel, channelRequestedModelFromGin(c))
	missingUsage := func() error {
		return newGrokMissingUsageFailoverError(c, account, firstNonEmpty(requestID, resp.Header.Get("xai-request-id")))
	}
	terminalMissingUsage := false
	canReleasePrelude := func() bool { return canReleaseChatPrelude(refusalDetector, requireUsage, usage) }
	var matchedFailure error
	// contentRejectedBeforeOutput is set when a content rejection was answered with
	// the 400 JSON body, so no output reached the client and the result stays nil.
	var contentRejectedBeforeOutput bool
	processDataLine := func(payload string) bool {
		// 保持大版本更新前的兼容口径：首 token 记录首个可解析的上游事件，
		// 包括 response.created/response.in_progress 等前置事件。
		if firstChunk {
			firstChunk = false
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}

		var event apicompat.ResponsesStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			logger.L().Warn("openai chat_completions stream: failed to parse event",
				zap.Error(err),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
			)
			return false
		}
		refusalDetector.ObservePayload([]byte(payload))
		// V06-T16：转换后的 Chat SSE 与原生 Responses 一样观测上游响应模型（只读审计）。
		observeOpenAIResponseModel(c, []byte(payload), event.Type)
		// 仅按兼容转换器支持的终止事件提取 usage，避免无意扩大事件语义。
		isTerminalEvent := isOpenAICompatResponsesTerminalEvent(event.Type)
		if isTerminalEvent {
			upstreamTerminalEvent = strings.TrimSpace(event.Type)
			billingPayload = append(billingPayload[:0], []byte(payload)...)
		}
		if event.Response != nil {
			requireUsage = requireUsage || requiresBillableGrokChatUsage(nil, event.Response.Model)
		}
		if isTerminalEvent {
			if terminalUsage := openAICompatTerminalUsage(&event); terminalUsage != nil {
				usage = copyOpenAIUsageFromResponsesUsage(terminalUsage)
				if requireUsage {
					usage.CacheCreationInputTokens = terminalUsage.CacheCreationInputTokens
				}
				// Cascaded gateways need observed usage even without client opt-in.
				state.IncludeUsage = true
			}
		}
		if event.Type == "response.failed" && !clientDisconnected {
			matchedFailure = writeOpenAICompatResponseFailedRule(c, account, requestID, []byte(payload), false, writeChatCompletionsError)
			if matchedFailure != nil {
				return true
			}
			// Context window rejections are deterministic client errors, never failed over.
			if errObj := chatContextWindowRejectionBody([]byte(payload)); errObj != nil {
				msg, _ := errObj["message"].(string)
				setOpsUpstreamError(c, http.StatusBadRequest, msg, "")
				contentRejectedBeforeOutput = !clientOutputStarted
				writeChatContentRejection(c, errObj)
				matchedFailure = wrapOpenAIContextWindowError(fmt.Errorf("upstream context window exceeded (request_id=%s): %s", requestID, msg))
				return true
			}
			// Content-policy rejections are returned to the client, never failed over.
			if errObj := chatContentRejectionBody([]byte(payload)); errObj != nil {
				contentRejectedBeforeOutput = !clientOutputStarted
				writeChatContentRejection(c, errObj)
				matchedFailure = chatContentRejectionError(requestID, errObj)
				return true
			}
			// No custom rule matched: stop before converting the failed terminal
			// into chunks, so it can never be emitted as a Chat success.
			matchedFailure = s.chatTerminalFailedFailover(c, account, requestID, []byte(payload), resp.Header, upstreamModel)
			return true
		}
		switch strings.TrimSpace(event.Type) {
		case "response.completed", "response.done":
			success := event.Response == nil || event.Response.Status == "" || event.Response.Status == "completed"
			if success && requireUsage && !hasBillableGrokChatUsage(usage) {
				terminalMissingUsage = true
				return true // Finalize with the missing-usage error, not a success frame.
			}
		}
		tierObserver.ObservePayload([]byte(payload), event.Type)

		if clientDisconnected {
			return isTerminalEvent
		}
		chunks := apicompat.ResponsesEventToChatChunks(&event, state)
		for _, chunk := range chunks {
			refusalDetector.ObserveChatChunk(chunk)
			sse, err := apicompat.ChatChunkToSSE(chunk)
			if err != nil {
				logger.L().Warn("openai chat_completions stream: failed to marshal chunk",
					zap.Error(err),
					zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				)
				continue
			}
			if !clientOutputStarted && !canReleasePrelude() {
				pendingSSE = append(pendingSSE, sse)
				continue
			}
			if !clientOutputStarted {
				writeStreamHeaders()
				for _, pending := range pendingSSE {
					if _, err := fmt.Fprint(c.Writer, pending); err != nil {
						clientDisconnected = true
						logger.L().Info("openai chat_completions stream: client disconnected while flushing pending chunks",
							zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
						)
						break
					}
				}
				pendingSSE = pendingSSE[:0]
				clientOutputStarted = !clientDisconnected
				if clientDisconnected {
					break
				}
			}
			if _, err := fmt.Fprint(c.Writer, sse); err != nil {
				clientDisconnected = true
				logger.L().Info("openai chat_completions stream: client disconnected, continuing to drain upstream for billing",
					zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				)
				break
			}
		}
		if len(chunks) > 0 && !clientDisconnected && clientOutputStarted {
			c.Writer.Flush()
		}
		return isTerminalEvent
	}

	finalizeStream := func() (*OpenAIForwardResult, error) {
		if matchedFailure != nil {
			if !c.Writer.Written() || contentRejectedBeforeOutput {
				return nil, matchedFailure
			}
			return resultWithUsage(), matchedFailure
		}
		if terminalMissingUsage {
			return nil, missingUsage()
		}
		if finalChunks := apicompat.FinalizeResponsesChatStream(state); len(finalChunks) > 0 && !clientDisconnected {
			for _, chunk := range finalChunks {
				refusalDetector.ObserveChatChunk(chunk)
				sse, err := apicompat.ChatChunkToSSE(chunk)
				if err != nil {
					continue
				}
				if !clientOutputStarted && !canReleasePrelude() {
					pendingSSE = append(pendingSSE, sse)
					continue
				}
				if !clientOutputStarted {
					writeStreamHeaders()
					for _, pending := range pendingSSE {
						if _, err := fmt.Fprint(c.Writer, pending); err != nil {
							clientDisconnected = true
							logger.L().Info("openai chat_completions stream: client disconnected during pending final flush",
								zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
							)
							break
						}
					}
					pendingSSE = pendingSSE[:0]
					clientOutputStarted = !clientDisconnected
					if clientDisconnected {
						break
					}
				}
				if _, err := fmt.Fprint(c.Writer, sse); err != nil {
					clientDisconnected = true
					logger.L().Info("openai chat_completions stream: client disconnected during final flush",
						zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
					)
					break
				}
			}
		}
		if !clientDisconnected && !clientOutputStarted {
			if refusalDetector.IsSilentRefusal() {
				return nil, newOpenAISilentRefusalFailoverError(c, account, requestID)
			}
			if len(pendingSSE) > 0 {
				writeStreamHeaders()
				for _, pending := range pendingSSE {
					if _, err := fmt.Fprint(c.Writer, pending); err != nil {
						clientDisconnected = true
						logger.L().Info("openai chat_completions stream: client disconnected during final pending flush",
							zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
						)
						break
					}
				}
				pendingSSE = pendingSSE[:0]
				clientOutputStarted = !clientDisconnected
			}
		}
		// Send [DONE] sentinel
		if !clientDisconnected {
			writeStreamHeaders()
			if _, err := fmt.Fprint(c.Writer, "data: [DONE]\n\n"); err != nil {
				clientDisconnected = true
				logger.L().Info("openai chat_completions stream: client disconnected during done flush",
					zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				)
			}
			clientOutputStarted = !clientDisconnected
		}
		if !clientDisconnected {
			c.Writer.Flush()
		}
		return resultWithUsage(), nil
	}

	handleScanErr := func(err error) {
		var requestCtx context.Context
		if c != nil && c.Request != nil {
			requestCtx = c.Request.Context()
		}
		if err != nil && shouldClassifyOpenAIUpstreamStreamReadError(err, requestCtx) {
			logger.FromContext(requestCtx).Warn("openai chat_completions stream: read error",
				zap.Error(err),
				zap.String("upstream_request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
			)
		}
	}
	classifyScanErr := func(err error) error {
		var requestCtx context.Context
		if c != nil && c.Request != nil {
			requestCtx = c.Request.Context()
		}
		if clientDisconnected || !shouldClassifyOpenAIUpstreamStreamReadError(err, requestCtx) {
			return fmt.Errorf("stream usage incomplete: %w", err)
		}
		classifiedErr := newOpenAIUpstreamStreamReadError(err)
		if c != nil {
			if code, message, ok := OpenAIUpstreamStreamReadErrorDetails(classifiedErr); ok {
				platform := PlatformOpenAI
				accountID := int64(0)
				accountName := ""
				if account != nil {
					platform = account.Platform
					accountID = account.ID
					accountName = account.Name
				}
				setOpsUpstreamError(c, http.StatusBadGateway, message, "")
				appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
					ProxyID:            opsUpstreamProxyID(account),
					ProxyName:          opsUpstreamProxyName(account),
					Platform:           platform,
					AccountID:          accountID,
					AccountName:        accountName,
					UpstreamStatusCode: http.StatusBadGateway,
					UpstreamRequestID:  strings.TrimSpace(requestID),
					Kind:               "http_error",
					Message:            message,
				})
				if clientOutputStarted || (c.Writer != nil && c.Writer.Written()) {
					MarkOpsStreamFailure(c, "upstream_error", code, message, http.StatusBadGateway)
				}
			}
		}
		return classifiedErr
	}
	missingTerminalErr := func() (*OpenAIForwardResult, error) {
		if requireUsage && !hasBillableGrokChatUsage(usage) {
			return nil, missingUsage()
		}
		return resultWithUsage(), fmt.Errorf("stream usage incomplete: missing terminal event")
	}
	processFrame := func(frame openAICompatSSEFrame) bool {
		payload := openAICompatPayloadWithEventType(frame.Data, frame.EventType)
		if strings.TrimSpace(payload) == "[DONE]" {
			return false
		}
		return processDataLine(payload)
	}

	// Determine keepalive interval
	keepaliveInterval := time.Duration(0)
	if s.cfg != nil && s.cfg.Gateway.StreamKeepaliveInterval > 0 {
		keepaliveInterval = time.Duration(s.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}

	// No keepalive: fast synchronous path
	if streamInterval <= 0 && keepaliveInterval <= 0 {
		var parser openAICompatSSEFrameParser
		for scanner.Scan() {
			line := scanner.Text()
			frame, ok := parser.AddLine(line)
			if !ok {
				continue
			}
			if strings.TrimSpace(frame.Data) == "[DONE]" {
				return missingTerminalErr()
			}
			if processFrame(frame) {
				return finalizeStream()
			}
		}
		if err := scanner.Err(); err != nil {
			handleScanErr(err)
			return resultWithUsage(), classifyScanErr(err)
		}
		if frame, ok := parser.Finish(); ok {
			if strings.TrimSpace(frame.Data) == "[DONE]" {
				return missingTerminalErr()
			}
			if processFrame(frame) {
				return finalizeStream()
			}
		}
		return missingTerminalErr()
	}

	// With keepalive: goroutine + channel + select
	type scanEvent struct {
		line string
		err  error
	}
	events := make(chan scanEvent, 16)
	done := make(chan struct{})
	var lastReadAt int64
	atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
	queueBudget := newSSEQueueBudget(s.cfg)
	sendEvent := func(ev scanEvent) bool {
		if !queueBudget.acquire(len(ev.line), done) {
			return false
		}
		select {
		case events <- ev:
			return true
		case <-done:
			queueBudget.release(len(ev.line))
			return false
		}
	}
	go func() {
		defer close(events)
		for scanner.Scan() {
			atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
			if !sendEvent(scanEvent{line: scanner.Text()}) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			_ = sendEvent(scanEvent{err: err})
		}
	}()
	defer close(done)

	var keepaliveTicker *time.Ticker
	if keepaliveInterval > 0 {
		keepaliveTicker = time.NewTicker(keepaliveInterval)
		defer keepaliveTicker.Stop()
	}
	var keepaliveCh <-chan time.Time
	if keepaliveTicker != nil {
		keepaliveCh = keepaliveTicker.C
	}
	lastDataAt := time.Now()
	var parser openAICompatSSEFrameParser

	for {
		select {
		case ev, ok := <-events:
			if ok {
				queueBudget.release(len(ev.line))
			}
			if !ok {
				if frame, ok := parser.Finish(); ok {
					if strings.TrimSpace(frame.Data) == "[DONE]" {
						return missingTerminalErr()
					}
					if processFrame(frame) {
						return finalizeStream()
					}
				}
				return missingTerminalErr()
			}
			if ev.err != nil {
				handleScanErr(ev.err)
				return resultWithUsage(), classifyScanErr(ev.err)
			}
			lastDataAt = time.Now()
			line := ev.line
			frame, ok := parser.AddLine(line)
			if !ok {
				continue
			}
			if strings.TrimSpace(frame.Data) == "[DONE]" {
				return missingTerminalErr()
			}
			if processFrame(frame) {
				return finalizeStream()
			}

		case <-intervalCh:
			lastRead := time.Unix(0, atomic.LoadInt64(&lastReadAt))
			if firstTokenMs == nil {
				if time.Since(startTime) < streamInterval {
					continue
				}
			} else if time.Since(lastRead) < streamInterval {
				continue
			}
			if account.IsGrok() {
				_ = resp.Body.Close()
				if !clientDisconnected {
					if failure := s.grokPreOutputIdleFailover(c, account, requestID, streamInterval, clientOutputStarted); failure != nil {
						return nil, failure
					}
				}
			}
			if clientDisconnected {
				return resultWithUsage(), fmt.Errorf("stream usage incomplete after timeout")
			}
			logger.L().Warn("openai chat_completions stream: data interval timeout",
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				zap.String("model", originalModel),
				zap.Duration("interval", streamInterval),
			)
			return resultWithUsage(), fmt.Errorf("stream data interval timeout")

		case <-keepaliveCh:
			if clientDisconnected {
				continue
			}
			if refusalDetector.Enabled() && !clientOutputStarted {
				continue
			}
			if time.Since(lastDataAt) < keepaliveInterval {
				continue
			}
			// Send SSE comment as keepalive
			writeStreamHeaders()
			if _, err := fmt.Fprint(c.Writer, ":\n\n"); err != nil {
				logger.L().Info("openai chat_completions stream: client disconnected during keepalive",
					zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				)
				clientDisconnected = true
				continue
			}
			c.Writer.Flush()
		}
	}
}

// writeChatCompletionsError writes an error response in OpenAI Chat Completions format.
func writeChatCompletionsError(c *gin.Context, statusCode int, errType, message string) {
	MarkResponseCommitted(c)
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}
