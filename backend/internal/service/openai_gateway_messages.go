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
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// ForwardAsAnthropic accepts an Anthropic Messages request body, converts it
// to OpenAI Responses API format, forwards to the OpenAI upstream, and converts
// the response back to Anthropic Messages format. This enables Claude Code
// clients to access OpenAI models through the standard /v1/messages endpoint.
func openAIMessagesGroupID(c *gin.Context) *int64 { id := getOpenAIGroupIDFromContext(c); return &id }

type openAIMessagesFullReplayKey struct{}

func (s *OpenAIGatewayService) ForwardAsAnthropic(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	promptCacheKey string,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	// Clear first: the early returns below (thinking prep, schema sanitize) must
	// not leave the previous failover attempt's endpoint visible to the handler.
	ClearActualOpenAIUpstreamEndpoint(c)
	rememberOpenCodeInboundBody(c, body)
	// Account-local thinking credentials cannot follow this request to a different
	// account. Keep this before all routing branches, including raw Messages.
	preparedBody, prepareErr := prepareMessagesThinkingForAccount(c, account, body)
	if prepareErr != nil {
		return nil, fmt.Errorf("sanitize Messages thinking for account switch: %w", prepareErr)
	}
	body = preparedBody
	// 工具 Schema 清洗必须先于所有分流：每条下游路径都会把 tools 原样带给上游，
	// 严格校验方会因 input_schema 里的 required:null 或 type:null 直接 400。
	if sanitizedBody, schemaChanged, schemaErr := sanitizeOpenAIResponsesToolSchemasForPlatform(body, account.Platform); schemaErr != nil {
		return nil, schemaErr
	} else if schemaChanged {
		body = sanitizedBody
	}
	beginUpstreamResponseModelObservation(c) // V03-R11：每次转发尝试重置上游响应模型观测（本路径未接观测时保持为空，避免沿用上次尝试的值）
	// OpenAI API Key Chat upstreams do not understand Anthropic web_search; use
	// the shared emulation only for an explicitly enabled, search-only request.
	if account != nil && account.Platform == PlatformOpenAI && account.Type == AccountTypeAPIKey &&
		shouldEmulateWebSearchFor(ctx, s.settingService, s.channelService, account, openAIMessagesGroupID(c), body, s.messagesWebSearchSearcher()) {
		stream := gjson.GetBytes(body, "stream").Bool()
		res, err := writeEmulatedWebSearch(ctx, c, account, body, gjson.GetBytes(body, "model").String(), stream, s.messagesWebSearchSearcher())
		if err != nil {
			return nil, err
		}
		clientDisconnect := res.ClientDisconnect || (ctx != nil && ctx.Err() != nil) || (c != nil && c.Request != nil && c.Request.Context().Err() != nil)
		return &OpenAIForwardResult{
			Model:            res.Model,
			Stream:           stream,
			ClientDisconnect: clientDisconnect,
			Duration:         res.Duration,
		}, nil
	}
	// 上游协议统一由 resolveUpstreamProtocolFor 判定：显式 api_protocol / 账号
	// credentials.protocol_rules / 模型协议目录 / 国产受控桥接与 OpenAI 探针在此收口。
	routingModel := upstreamRoutingModel(account, body, defaultMappedModel)
	if account.IsOpenCodeGo() && IsOpenCodeUnsupportedModel(routingModel) {
		return nil, writeOpenCodeUnsupportedModelError(c, true, routingModel)
	}
	switch s.resolveUpstreamProtocolFor(ctx, account, APIProtocolAnthropic, routingModel) {
	case APIProtocolAnthropic:
		return s.forwardAnthropicViaNativeMessages(ctx, c, account, body, defaultMappedModel)
	case APIProtocolChatCompletions:
		SetActualOpenAIUpstreamEndpoint(c, "/v1/chat/completions")
		// A key configured for a native Responses endpoint must not be sent to
		// the implicit vendor Chat host. Require an explicit Chat destination.
		if account != nil && account.Platform == PlatformDeepSeek && account.UsesNativeResponsesForDomesticProvider() &&
			!hasProtocolBaseURL(account.Credentials, OpenAIAPIProtocolChat) &&
			strings.TrimSpace(account.GetCredential("base_url")) == "" {
			return nil, errors.New("DeepSeek Messages requires a configured Chat endpoint for a native Responses account")
		}
		return s.forwardAnthropicViaRawChatCompletions(ctx, c, account, body, defaultMappedModel)
	}
	startTime := time.Now()

	// 1. Parse Anthropic request
	var anthropicReq apicompat.AnthropicRequest
	if err := json.Unmarshal(body, &anthropicReq); err != nil {
		return nil, fmt.Errorf("parse anthropic request: %w", err)
	}
	anthropicDigestReq := cloneAnthropicRequestForDigest(&anthropicReq)
	originalModel := anthropicReq.Model
	ctx = upstreamErrorModelContext(ctx, []string{originalModel})
	applyOpenAICompatModelNormalization(&anthropicReq)
	normalizedModel := anthropicReq.Model
	clientStream := anthropicReq.Stream // client's original stream preference

	// 2. Model mapping
	billingModel := resolveOpenAIForwardModel(account, normalizedModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	if err := validateGPT61TerraCompatRequest(body, upstreamModel); err != nil {
		writeAnthropicError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	if err := validateGPT61SolCompatRequest(body, upstreamModel); err != nil {
		writeAnthropicError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	promptCacheKey = strings.TrimSpace(promptCacheKey)
	apiKeyID := getAPIKeyIDFromContext(c)
	anthropicDigestChain := ""
	anthropicMatchedDigestChain := ""
	compatPromptCacheInjected := false
	if promptCacheKey == "" && account.Platform == PlatformGrok {
		if sessionSeed := extractClaudeCodeSessionID(c, body); sessionSeed != "" {
			promptCacheKey = sessionSeed
			compatPromptCacheInjected = true
		} else if sessionSeed := promptCacheKeyFromAnthropicMetadataSession(&anthropicReq); sessionSeed != "" {
			promptCacheKey = sessionSeed
			compatPromptCacheInjected = true
		}
	}
	if promptCacheKey == "" && shouldAutoInjectPromptCacheKeyForCompat(upstreamModel) {
		promptCacheKey = promptCacheKeyFromAnthropicMetadataSession(&anthropicReq)
		if promptCacheKey == "" {
			promptCacheKey = deriveAnthropicCacheControlPromptCacheKey(&anthropicReq)
		}
		if promptCacheKey == "" {
			anthropicDigestChain = buildOpenAICompatAnthropicDigestChain(anthropicDigestReq)
			if reusedKey, matchedChain := s.findOpenAICompatAnthropicDigestPromptCacheKey(account, apiKeyID, anthropicDigestChain); reusedKey != "" {
				promptCacheKey = reusedKey
				anthropicMatchedDigestChain = matchedChain
			} else {
				promptCacheKey = promptCacheKeyFromAnthropicDigest(anthropicDigestChain)
			}
		}
		compatPromptCacheInjected = promptCacheKey != ""
	}
	compatReplayTrimmed := false
	compatReplayGuardEnabled := shouldAutoInjectPromptCacheKeyForCompat(upstreamModel)
	compatContinuationEnabled := openAICompatContinuationEnabled(account, upstreamModel)
	previousResponseID := ""
	replayWithoutContinuation, _ := ctx.Value(openAIMessagesFullReplayKey{}).(bool)
	if compatContinuationEnabled && !replayWithoutContinuation {
		previousResponseID = s.getOpenAICompatSessionResponseID(ctx, c, account, promptCacheKey)
	}
	compatContinuationDisabled := compatContinuationEnabled &&
		s.isOpenAICompatSessionContinuationDisabled(ctx, c, account, promptCacheKey)
	compatTurnState := ""
	// OAuth/Plus relies on session_id + x-codex-turn-state; trimming to a
	// sliding 12-message window makes the cached prefix stall at system/tools.
	// Keep full replay there so upstream prompt caching can grow turn by turn.
	if compatReplayGuardEnabled && !account.UsesOpenAICodexProtocol() && previousResponseID == "" && !compatContinuationDisabled {
		compatReplayTrimmed = applyAnthropicCompatFullReplayGuard(&anthropicReq)
	}

	// 3. Convert Anthropic → Responses after compatibility-only replay guard.
	responsesReq, err := anthropicToResponses(s.cfg, &anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("convert anthropic to responses: %w", err)
	}

	// Upstream always uses streaming (upstream may not support sync mode).
	// The client's original preference determines the response format.
	responsesReq.Stream = true
	isStream := true

	// 3b. Handle BetaFastMode → service_tier: "priority"
	if containsBetaToken(c.GetHeader("anthropic-beta"), claude.BetaFastMode) {
		responsesReq.ServiceTier = "priority"
	}

	responsesReq.Model = upstreamModel
	if responsesReq.Reasoning != nil {
		responsesReq.Reasoning.Effort = openAICompatAnthropicReasoningEffort(&anthropicReq, upstreamModel, responsesReq.Reasoning.Effort)
	}
	if previousResponseID != "" {
		responsesReq.PreviousResponseID = previousResponseID
		trimAnthropicCompatResponsesInputToLatestTurn(responsesReq)
	}
	if compatReplayGuardEnabled && !account.UsesOpenAICodexProtocol() {
		appendOpenAICompatClaudeCodeTodoGuard(responsesReq)
	}

	logFields := []zap.Field{
		zap.Int64("account_id", account.ID),
		zap.String("original_model", originalModel),
		zap.String("normalized_model", normalizedModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
		zap.Bool("stream", isStream),
	}
	if compatPromptCacheInjected {
		logFields = append(logFields,
			zap.Bool("compat_prompt_cache_key_injected", true),
			zap.String("compat_prompt_cache_key_sha256", hashSensitiveValueForLog(promptCacheKey)),
		)
	}
	if compatReplayTrimmed {
		logFields = append(logFields,
			zap.Bool("compat_full_replay_trimmed", true),
			zap.Int("compat_messages_after_trim", len(anthropicReq.Messages)),
		)
	}
	if previousResponseID != "" {
		logFields = append(logFields,
			zap.Bool("compat_previous_response_id_attached", true),
			zap.String("compat_previous_response_id", summarizeOptionalOpenAIWSIdentifierForLog(previousResponseID)),
		)
	}
	if compatTurnState != "" {
		logFields = append(logFields, zap.Bool("compat_turn_state_attached", true))
	}
	logger.L().Debug("openai messages: model mapping applied", logFields...)

	// 4. Marshal Responses request body, then apply OAuth codex transform
	responsesBody, err := json.Marshal(responsesReq)
	if err != nil {
		return nil, fmt.Errorf("marshal responses request: %w", err)
	}
	if replayWithoutContinuation {
		// Results whose calls were available only through previous_response_id
		// cannot be replayed without that context. Keep complete local pairs.
		responsesBody, _, err = sanitizeOpenAIResponsesOrphanToolOutputsBody(responsesBody)
		if err != nil {
			return nil, fmt.Errorf("sanitize full Responses replay: %w", err)
		}
	}

	if account.UsesOpenAICodexProtocol() && account.Platform != PlatformGrok {
		var reqBody map[string]any
		if err := json.Unmarshal(responsesBody, &reqBody); err != nil {
			return nil, fmt.Errorf("unmarshal for codex transform: %w", err)
		}
		codexResult := applyCodexOAuthTransformWithOptions(reqBody, codexOAuthTransformOptions{
			SkipDefaultInstructions: true,
			PreserveToolCallIDs:     true,
		})
		forcedTemplateText := ""
		if s.cfg != nil {
			forcedTemplateText = s.cfg.Gateway.ForcedCodexInstructionsTemplate
		}
		templateUpstreamModel := upstreamModel
		if codexResult.NormalizedModel != "" {
			templateUpstreamModel = codexResult.NormalizedModel
		}
		existingInstructions, _ := reqBody["instructions"].(string)
		if strings.TrimSpace(existingInstructions) == "" {
			existingInstructions = extractPromptLikeInstructionsFromInput(reqBody)
		}
		if _, err := applyForcedCodexInstructionsTemplate(reqBody, forcedTemplateText, forcedCodexInstructionsTemplateData{
			ExistingInstructions: strings.TrimSpace(existingInstructions),
			OriginalModel:        originalModel,
			NormalizedModel:      normalizedModel,
			BillingModel:         billingModel,
			UpstreamModel:        templateUpstreamModel,
		}); err != nil {
			return nil, err
		}
		ensureCodexOAuthInstructionsField(reqBody)
		if shouldAutoInjectPromptCacheKeyForCompat(upstreamModel) {
			appendOpenAICompatClaudeCodeTodoGuardToRequestBody(reqBody)
		}
		if codexResult.NormalizedModel != "" {
			upstreamModel = codexResult.NormalizedModel
		}
		if codexResult.PromptCacheKey != "" {
			promptCacheKey = codexResult.PromptCacheKey
		}
		delete(reqBody, "prompt_cache_key")
		if shouldAutoInjectPromptCacheKeyForCompat(upstreamModel) {
			compatTurnState = s.getOpenAICompatSessionTurnState(ctx, c, account, promptCacheKey)
		}
		// OAuth codex transform forces stream=true upstream, so always use
		// the streaming response handler regardless of what the client asked.
		isStream = true
		responsesBody, err = json.Marshal(reqBody)
		if err != nil {
			return nil, fmt.Errorf("remarshal after codex transform: %w", err)
		}
	}

	// For API key accounts (including OpenAI-compatible upstream gateways),
	// ensure promptCacheKey is also propagated via the request body so that
	// upstreams using the Responses API can derive a stable session identifier
	// from prompt_cache_key. This makes our Anthropic /v1/messages compatibility
	// path behave more like a native Responses client.
	if account.Type == AccountTypeAPIKey {
		if trimmedKey := strings.TrimSpace(promptCacheKey); trimmedKey != "" {
			var reqBody map[string]any
			if err := json.Unmarshal(responsesBody, &reqBody); err != nil {
				return nil, fmt.Errorf("unmarshal for prompt cache key injection: %w", err)
			}
			if existing, ok := reqBody["prompt_cache_key"].(string); !ok || strings.TrimSpace(existing) == "" {
				reqBody["prompt_cache_key"] = trimmedKey
				updated, err := json.Marshal(reqBody)
				if err != nil {
					return nil, fmt.Errorf("remarshal after prompt cache key injection: %w", err)
				}
				responsesBody = updated
			}
		}
	}

	// 4c. Apply OpenAI fast policy (may filter service_tier or block the request).
	// Mirrors the Claude anthropic-beta "fast-mode-2026-02-01" filter, but keyed
	// on the body-level service_tier field (priority/flex).
	updatedBody, policyErr := s.applyOpenAIFastPolicyToBody(ctx, account, upstreamModel, responsesBody)
	if policyErr != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(policyErr, &blocked) {
			writeAnthropicError(c, http.StatusForbidden, "forbidden_error", blocked.Message)
		}
		return nil, policyErr
	}
	responsesBody = updatedBody
	policyBody, changed, reasoningErr := applyMessagesReasoningPolicy(ctx, c, responsesBody)
	if reasoningErr != nil {
		return nil, reasoningErr
	}
	if changed {
		responsesBody = policyBody
	}
	grokCacheIdentity := ""
	if account.Platform == PlatformGrok {
		grokIntentBody := responsesBody
		grokCacheIdentity = resolveGrokCacheIdentityFromSeed(c, grokIntentBody, explicitGrokCacheSeed(c, body, promptCacheKey), upstreamModel)
		patchedBody, patchErr := patchGrokResponsesBody(grokIntentBody, upstreamModel)
		if patchErr != nil {
			return nil, patchErr
		}
		allowToolCache := allowsGrokToolFreeCacheAugmentation(c, account)
		responsesBody, patchErr = applyGrokResponsesCacheIdentity(patchedBody, grokIntentBody, grokCacheIdentity, allowToolCache)
		if patchErr != nil {
			return nil, fmt.Errorf("apply grok prompt cache identity: %w", patchErr)
		}
		if allowToolCache {
			responsesBody, patchErr = applyGrokFreeMessagesFunctionToolCacheRoute(responsesBody, grokIntentBody, account, grokCacheIdentity)
			if patchErr != nil {
				return nil, fmt.Errorf("apply grok Free function-tool cache route: %w", patchErr)
			}
		}
	}

	// 5. Get access token
	token, _, err := s.getRequestCredential(ctx, c, account)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}

	// 6. Build upstream request
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	var upstreamReq *http.Request
	if account.Platform == PlatformGrok {
		upstreamReq, err = buildGrokResponsesRequest(upstreamCtx, c, account, responsesBody, token, grokCacheIdentity, s.cfg, s.settingService)
		SetActualOpenAIUpstreamEndpoint(c, grokChatResponsesEndpoint)
	} else {
		// Messages 桥保持 CCAI 现状：不发 originator，也不经 Codex 身份收口（V02-T15）。
		// 显式标记桥接上下文，避免请求体不带桥接标记时 buildUpstreamRequest 先补 originator、
		// 收口写入 version 后又被下面删掉 originator，留下不配套的身份头。
		setOpenAICompatMessagesBridgeContext(c, true)
		upstreamReq, err = s.buildUpstreamRequest(upstreamCtx, c, account, responsesBody, token, isStream, promptCacheKey, false)
	}
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}

	// Override session_id with a deterministic UUID derived from the isolated
	// session key, ensuring different API keys produce different upstream sessions.
	if account.Platform != PlatformGrok && promptCacheKey != "" {
		isolatedSessionID := generateSessionUUID(isolateOpenAISessionID(apiKeyID, promptCacheKey))
		upstreamReq.Header.Set("session_id", isolatedSessionID)
		if upstreamReq.Header.Get("conversation_id") != "" {
			upstreamReq.Header.Set("conversation_id", isolatedSessionID)
		}
	}
	if account.UsesOpenAICodexProtocol() && account.Platform != PlatformGrok {
		// Anthropic Messages compatibility uses the ChatGPT Codex SSE endpoint.
		// Match airgate-openai's request shape: the SSE endpoint does not need
		// the Responses experimental beta header, and forcing originator can make
		// ChatGPT select a different internal continuation path.
		upstreamReq.Header.Del("OpenAI-Beta")
		upstreamReq.Header.Del("originator")
	}
	if account.UsesOpenAICodexProtocol() && promptCacheKey != "" && strings.TrimSpace(c.GetHeader("conversation_id")) == "" {
		upstreamReq.Header.Del("conversation_id")
	}
	if compatTurnState != "" && upstreamReq.Header.Get("x-codex-turn-state") == "" {
		upstreamReq.Header.Set("x-codex-turn-state", compatTurnState)
	}

	// 7. Send request
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	var resp *http.Response
	recoveredEncryptedContent := false
	for {
		if recoveredEncryptedContent {
			upstreamCtxRetry, releaseRetry := detachUpstreamContext(ctx)
			upstreamReq, err = newGrokResponsesRequest(upstreamCtxRetry, c, account, responsesBody, token, grokCacheIdentity, upstreamReq.URL.String())
			releaseRetry()
			if err != nil {
				return nil, fmt.Errorf("build grok retry request: %w", err)
			}
		}

		resp, err = s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
		if err != nil {
			safeErr := sanitizeUpstreamErrorMessage(err.Error())
			setOpsUpstreamError(c, 0, safeErr, "")
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: 0,
				Kind:               "request_error",
				Message:            safeErr,
			})
			s.rateLimitService.noteOllamaCloudUsageTransportError(ctx, account, err)
			if foErr := newAnyErrorTransportFailover(ctx, s.cfg, err); foErr != nil {
				foErr.SameAccountRetryBudgetExhausted = recoveredEncryptedContent
				return nil, foErr
			}
			writeAnthropicError(c, http.StatusBadGateway, "api_error", "Upstream request failed")
			return nil, fmt.Errorf("upstream request failed: %s", safeErr)
		}
		if account.Platform != PlatformGrok || recoveredEncryptedContent || !isGrokEncryptedContentRecoveryStatus(resp.StatusCode) {
			break
		}

		respBody := s.readUpstreamErrorBody(resp)
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		if !isGrokInvalidEncryptedContentResponse(resp.StatusCode, respBody) {
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			break
		}
		retryBody, changed, trimErr := trimOpenAIEncryptedContentRetryBody(responsesBody)
		if trimErr != nil {
			return nil, fmt.Errorf("prepare Grok invalid encrypted_content retry: %w", trimErr)
		}
		if !changed {
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			break
		}
		responsesBody = retryBody
		recoveredEncryptedContent = true
		logger.L().Info("openai messages: retrying after stripping invalid Grok encrypted_content",
			zap.Int64("account_id", account.ID),
			zap.Bool("cache_identity_present", strings.TrimSpace(grokCacheIdentity) != ""),
		)
	}
	defer func() { _ = resp.Body.Close() }()

	// 8. Handle error response with failover
	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(respBody))

		upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
		upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
		if !agentIdentityTaskRecoveryWasTried(ctx) && s.isAgentIdentityAccount(ctx, account) && isAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, respBody) {
			expectedTaskID := account.GetCredential("task_id")
			if err := s.recoverAgentIdentityTask(ctx, account, expectedTaskID); err != nil {
				return nil, fmt.Errorf("agent identity task recovery failed: %w", err)
			}
			return s.ForwardAsAnthropic(markAgentIdentityTaskRecoveryTried(ctx), c, account, body, promptCacheKey, defaultMappedModel)
		}
		if account.Platform == PlatformGrok {
			s.handleGrokAccountUpstreamError(withGrokTeamRateLimitModel(ctx, upstreamModel), account, resp.StatusCode, resp.Header, respBody)
			// Request-shape errors are terminal for this Messages attempt. A
			// decryption rejection has already had its sole local recovery above.
			if !isGrokEncryptedContentRecoveryStatus(resp.StatusCode) && s.shouldFailoverGrokUpstreamError(ctx, resp.StatusCode, respBody) {
				return nil, &UpstreamFailoverError{
					StatusCode:                      resp.StatusCode,
					ResponseBody:                    respBody,
					ResponseHeaders:                 resp.Header.Clone(),
					RetryableOnSameAccount:          !recoveredEncryptedContent && account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode),
					SameAccountRetryBudgetExhausted: recoveredEncryptedContent,
				}
			}
			return s.handleAnthropicErrorResponse(resp, c, account, normalizedModel)
		}
		if previousResponseID != "" && (isOpenAICompatPreviousResponseNotFound(resp.StatusCode, upstreamMsg, respBody) || isOpenAICompatPreviousResponseUnsupported(resp.StatusCode, upstreamMsg, respBody)) {
			if isOpenAICompatPreviousResponseUnsupported(resp.StatusCode, upstreamMsg, respBody) {
				s.disableOpenAICompatSessionContinuation(ctx, c, account, promptCacheKey)
			} else {
				s.deleteOpenAICompatSessionResponseID(ctx, c, account, promptCacheKey)
			}
			logger.L().Info("openai messages: previous_response_id unavailable, retrying without continuation",
				zap.Int64("account_id", account.ID),
				zap.String("previous_response_id", summarizeOptionalOpenAIWSIdentifierForLog(previousResponseID)),
				zap.String("upstream_model", upstreamModel),
			)
			// Another request may bind a fresh ID for this session. This request
			// still gets exactly one replay, with no continuation attached.
			return s.ForwardAsAnthropic(context.WithValue(ctx, openAIMessagesFullReplayKey{}, true), c, account, body, promptCacheKey, defaultMappedModel)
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
		// Non-failover error: return Anthropic-formatted error to client
		return s.handleAnthropicErrorResponse(resp, c, account, normalizedModel)
	}
	if account.Platform == PlatformGrok {
		s.updateGrokUsageFromResponse(withGrokTeamRateLimitModel(ctx, upstreamModel), account, resp.Header, resp.StatusCode)
		// /v1/messages reaches Grok through the Responses upstream, so the
		// native search surcharge must be counted here too. Reuse the shared
		// counter built from the converted Responses request.
		searchCounter := newGrokSearchCounter(responsesBody)
		c.Set(grokSearchCounterKey, searchCounter)
		defer c.Set(grokSearchCounterKey, nil)
	}

	if account.UsesOpenAICodexProtocol() && promptCacheKey != "" {
		if turnState := strings.TrimSpace(resp.Header.Get("x-codex-turn-state")); turnState != "" {
			s.bindOpenAICompatSessionTurnState(ctx, c, account, promptCacheKey, turnState)
		}
	}

	// 9. Handle normal response
	// Upstream is always streaming; choose response format based on client preference.
	var result *OpenAIForwardResult
	var handleErr error
	if clientStream {
		result, handleErr = s.handleAnthropicStreamingResponse(resp, c, originalModel, billingModel, upstreamModel, startTime, account)
	} else {
		// Client wants JSON: buffer the streaming response and assemble a JSON reply.
		result, handleErr = s.handleAnthropicBufferedStreamingResponse(resp, c, originalModel, billingModel, upstreamModel, startTime, account)
	}

	// Propagate ServiceTier and ReasoningEffort to result for billing
	if handleErr == nil && result != nil {
		if compatContinuationEnabled && promptCacheKey != "" && result.ResponseID != "" {
			s.bindOpenAICompatSessionResponseID(ctx, c, account, promptCacheKey, result.ResponseID)
		}
		if promptCacheKey != "" && anthropicDigestChain != "" {
			s.bindOpenAICompatAnthropicDigestPromptCacheKey(account, apiKeyID, anthropicDigestChain, promptCacheKey, anthropicMatchedDigestChain)
		}
		if st := extractOpenAIServiceTierFromBody(responsesBody); st != nil {
			result.ServiceTier = st
		} else {
			result.ServiceTier = nil
		}
		if re := extractOpenAIReasoningEffortFromBody(responsesBody, firstNonEmpty(upstreamModel, billingModel, originalModel)); re != nil {
			result.ReasoningEffort = re
		} else if rawEffort := strings.Clone(strings.TrimSpace(gjson.GetBytes(responsesBody, "reasoning.effort").String())); strings.EqualFold(rawEffort, "none") {
			noneEffort := "none"
			result.ReasoningEffort = &noneEffort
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

// forwardAnthropicViaNativeMessages forwards an Anthropic Messages payload to
// an explicitly configured domestic native Messages endpoint. It is selected
// only for api_protocol=anthropic; adaptive accounts retain the proven Chat
// bridge as their controlled default.
func (s *OpenAIGatewayService) forwardAnthropicViaNativeMessages(ctx context.Context, c *gin.Context, account *Account, body []byte, defaultMappedModel string) (*OpenAIForwardResult, error) {
	startTime := time.Now()
	SetActualOpenAIUpstreamEndpoint(c, "/v1/messages")
	var request apicompat.AnthropicRequest
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, fmt.Errorf("parse anthropic request: %w", err)
	}
	originalModel := strings.TrimSpace(request.Model)
	if originalModel == "" {
		return nil, errors.New("model is required")
	}
	ctx = upstreamErrorModelContext(ctx, []string{originalModel})
	billingModel := resolveOpenAIForwardModel(account, originalModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	request.Model = upstreamModel
	normalizeGLM53AnthropicRequest(&request, upstreamModel)
	reasoningEffort := nativeMessagesReasoningEffort(&request, upstreamModel)
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}
	if ResolveThinkingProtocol(upstreamModel) == ThinkingProtocolPassbackRequired {
		if rewritten, applied := NormalizeChineseLLMThinking(payload, upstreamModel); applied {
			payload = rewritten
			logger.LegacyPrintf("service.openai_gateway", "Account %d: rewrote thinking.type for %s (Anthropic-SDK default 'enabled' -> vendor-specific)", account.ID, upstreamModel)
		}
	}
	token, _, err := s.getRequestCredential(ctx, c, account)
	if err != nil || strings.TrimSpace(token) == "" {
		if err == nil {
			err = errors.New("api_key not found in credentials")
		}
		return nil, err
	}
	targetURL, err := s.nativeAnthropicTargetURL(account)
	if err != nil {
		return nil, err
	}
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	req, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, targetURL, bytes.NewReader(payload))
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build Anthropic Messages request: %w", err)
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", token)
	req.Header.Set("anthropic-version", "2023-06-01")
	if request.Stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	applyOpenCodeUpstreamUserAgent(account, targetURL, req.Header)
	account.ApplyHeaderOverrides(req.Header)
	applyOpenCodeSessionHeader(c, account, targetURL, req.Header, payload, body)
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		upstreamMsg := sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(respBody))
		if account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode) && !isUserContentRejectionBody(respBody) && !isOpenAIDeterministicRequestError(resp.StatusCode, respBody) && !isOpenAIContextWindowError(upstreamMsg, respBody) && !isOpenAIRequestBodyTooLargeError(resp.StatusCode, upstreamMsg, respBody) {
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			return nil, poolModeStatusFailover(resp, account)
		}
		if s.shouldFailoverOpenAIUpstreamResponse(ctx, resp.StatusCode, upstreamMsg, respBody) {
			shouldDisable := s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, upstreamModel)
			retryableOnSameAccount := !shouldDisable && account.IsPoolMode() && (account.IsPoolModeRetryableStatus(resp.StatusCode) || isOpenAITransientProcessingError(resp.StatusCode, upstreamMsg, respBody))
			return nil, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, shouldDisable, retryableOnSameAccount)
		}
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
		return s.handleAnthropicErrorResponse(resp, c, account, originalModel)
	}
	var result *OpenAIForwardResult
	if request.Stream {
		result, err = s.forwardNativeAnthropicStream(resp, c, originalModel, billingModel, upstreamModel, startTime)
	} else {
		result, err = s.forwardNativeAnthropicJSON(resp, c, originalModel, billingModel, upstreamModel, startTime)
	}
	if result != nil {
		result.ReasoningEffort = reasoningEffort
	}
	return result, err
}

// isGLM53Model reports whether the upstream model is GLM-5.3.
func isGLM53Model(model string) bool {
	return strings.EqualFold(strings.TrimSpace(model), "glm-5.3")
}

// normalizeGLM53AnthropicRequest maps the explicit client effort onto the
// GLM-5.3 Anthropic scale (low, high, max) and enables thinking. Requests with
// no effort or thinking preference are left unchanged.
func normalizeGLM53AnthropicRequest(req *apicompat.AnthropicRequest, upstreamModel string) bool {
	if req == nil || !isGLM53Model(upstreamModel) {
		return false
	}
	raw := ""
	if req.OutputConfig != nil {
		raw = req.OutputConfig.Effort
	}
	if strings.TrimSpace(raw) == "" && req.Thinking != nil {
		raw = req.Thinking.Type
	}
	var effort string
	switch normalizeGLMEffortToken(raw) {
	case "disabled", "off", "none", "minimal", "low":
		effort = "low"
	case "enabled", "adaptive", "medium", "high":
		effort = "high"
	case "xhigh", "max", "ultra":
		effort = "max"
	default:
		return false
	}
	if req.Thinking == nil {
		req.Thinking = &apicompat.AnthropicThinking{}
	}
	req.Thinking.Type = "enabled"
	if req.OutputConfig == nil {
		req.OutputConfig = &apicompat.AnthropicOutputConfig{}
	}
	req.OutputConfig.Effort = effort
	return true
}

func (s *OpenAIGatewayService) forwardNativeAnthropicJSON(resp *http.Response, c *gin.Context, originalModel, billingModel, upstreamModel string, startTime time.Time) (*OpenAIForwardResult, error) {
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, fmt.Errorf("read native Anthropic response: %w", err)
	}
	var message apicompat.AnthropicResponse
	if err := json.Unmarshal(body, &message); err != nil {
		return nil, fmt.Errorf("parse native Anthropic response: %w", err)
	}
	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Data(http.StatusOK, "application/json", body)
	return &OpenAIForwardResult{RequestID: resp.Header.Get("x-request-id"), ResponseID: message.ID, Usage: anthropicUsageToOpenAIUsage(message.Usage), Model: originalModel, BillingModel: billingModel, UpstreamModel: upstreamModel, Stream: false, Duration: time.Since(startTime), UpstreamBillingPayload: append([]byte(nil), body...)}, nil
}

func (s *OpenAIGatewayService) forwardNativeAnthropicStream(resp *http.Response, c *gin.Context, originalModel, billingModel, upstreamModel string, startTime time.Time) (*OpenAIForwardResult, error) {
	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	// Native Messages events are already the client contract; keep their wire
	// form while capturing terminal usage for billing.
	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, nil))
	var rawUsage apicompat.AnthropicUsage
	var responseID string
	var firstTokenMs *int
	upstreamTerminalEvent := ""
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(strings.TrimSpace(line), "data:") {
			var event apicompat.AnthropicStreamEvent
			payload := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "data:"))
			if payload != "" && json.Unmarshal([]byte(payload), &event) == nil {
				if event.Type == "message_stop" {
					upstreamTerminalEvent = "message_stop"
				}
				if event.Message != nil {
					responseID = event.Message.ID
					rawUsage = apicompat.ReconcileAnthropicUsage(rawUsage, event.Message.Usage)
				}
				if event.Usage != nil {
					rawUsage = apicompat.ReconcileAnthropicUsage(rawUsage, *event.Usage)
				}
				if firstTokenMs == nil {
					value := int(time.Since(startTime).Milliseconds())
					firstTokenMs = &value
				}
			}
		}
		if _, err := fmt.Fprintln(c.Writer, line); err != nil {
			return nil, fmt.Errorf("write native Anthropic stream: %w", err)
		}
		c.Writer.Flush()
	}
	scanErr := scanner.Err()
	if scanErr != nil && !errors.Is(scanErr, context.Canceled) {
		return nil, fmt.Errorf("read native Anthropic stream: %w", scanErr)
	}
	clientDisconnect := errors.Is(scanErr, context.Canceled) || (c != nil && c.Request != nil && c.Request.Context().Err() != nil)
	return &OpenAIForwardResult{
		RequestID:             resp.Header.Get("x-request-id"),
		ResponseID:            responseID,
		Usage:                 anthropicUsageToOpenAIUsage(rawUsage),
		Model:                 originalModel,
		BillingModel:          billingModel,
		UpstreamModel:         upstreamModel,
		Stream:                true,
		ClientDisconnect:      clientDisconnect,
		UpstreamTerminalEvent: upstreamTerminalEvent,
		Duration:              time.Since(startTime),
		FirstTokenMs:          firstTokenMs,
	}, nil
}

func applyMessagesReasoningPolicy(ctx context.Context, c *gin.Context, body []byte) ([]byte, bool, error) {
	updated, changed, err := ApplyOpenAIReasoningEffortPolicyFromContext(ctx, body)
	var overLimit *ReasoningEffortOverLimitError
	if errors.As(err, &overLimit) {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		writeAnthropicError(c, http.StatusBadRequest, "invalid_request_error", overLimit.Error())
	}
	return updated, changed, err
}

const messagesRawChatEndpoint = "/v1/chat/completions"

// forwardAnthropicViaRawChatCompletions is the native Chat Completions path for
// Kimi, Zhipu and DeepSeek. It avoids routing Anthropic Messages through an
// unsupported Responses endpoint while preserving Anthropic responses for the
// caller.
func (s *OpenAIGatewayService) forwardAnthropicViaRawChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	startTime := time.Now()
	var anthropicReq apicompat.AnthropicRequest
	if err := json.Unmarshal(body, &anthropicReq); err != nil {
		return nil, fmt.Errorf("parse anthropic request: %w", err)
	}
	originalModel := strings.TrimSpace(anthropicReq.Model)
	if originalModel == "" {
		return nil, errors.New("model is required")
	}
	ctx = upstreamErrorModelContext(ctx, []string{originalModel})
	applyOpenAICompatModelNormalization(&anthropicReq)
	normalizedModel := strings.TrimSpace(anthropicReq.Model)
	chatReq, err := apicompat.AnthropicToChatCompletionsRequest(&anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("convert anthropic to chat completions: %w", err)
	}
	billingModel := resolveOpenAIForwardModel(account, normalizedModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	if err := validateGPT61TerraCompatRequest(body, upstreamModel); err != nil {
		writeAnthropicError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	if err := validateGPT61SolCompatRequest(body, upstreamModel); err != nil {
		writeAnthropicError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	if openai.IsGPT61SolModelSpelling(upstreamModel) && len(anthropicReq.Tools) > 0 {
		err := fmt.Errorf("gpt-6.1-sol requires Responses for tool calls; this account only supports Chat Completions")
		writeAnthropicError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	// 客户端显式写入的 reasoning effort 优先用于审计，并按映射后的上游模型
	// 区分 GPT-5.6 的 max 与 xhigh。
	reasoningEffort := extractOpenAIReasoningEffortFromBody(body, firstNonEmpty(upstreamModel, billingModel, originalModel))
	chatReq.Model = upstreamModel
	// 白名单家族（GPT-5.6、DeepSeek V4、GLM、Kimi/Moonshot、K3）保留 Anthropic
	// output_config.effort=max，不被转换器统一折叠为 xhigh。
	chatReq.ReasoningEffort = openAICompatAnthropicReasoningEffort(&anthropicReq, upstreamModel, chatReq.ReasoningEffort)
	chatReq.Stream = anthropicReq.Stream
	if chatReq.Stream {
		chatReq.StreamOptions = &apicompat.ChatStreamOptions{IncludeUsage: true}
	}
	if isGLMFamilyModel(upstreamModel) {
		chatReq.ReasoningEffort = glmChatEffort(chatReq.ReasoningEffort, isGLM53Model(upstreamModel))
	}
	chatBody, err := json.Marshal(chatReq)
	if err != nil {
		return nil, fmt.Errorf("marshal chat completions request: %w", err)
	}
	// Chat-only accounts bypass the Responses conversion above. Keep ordinary
	// groups' raw Chat behavior unchanged and enforce the resolved composite cap.
	if target, ok := ResolvedTargetPlatformFromContext(ctx); ok && target == PlatformOpenAI {
		updated, changed, policyErr := applyMessagesReasoningPolicy(ctx, c, chatBody)
		if policyErr != nil {
			return nil, policyErr
		}
		if changed {
			chatBody = updated
			reasoningEffort = extractOpenAIReasoningEffortFromBody(chatBody, upstreamModel)
		}
	}
	token, _, err := s.getRequestCredential(ctx, c, account)
	if err != nil || strings.TrimSpace(token) == "" {
		if err == nil {
			err = errors.New("api_key not found in credentials")
		}
		return nil, err
	}
	baseURL := account.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolChat)
	validatedURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base_url: %w", err)
	}
	targetURL := buildOpenAIChatCompletionsURL(validatedURL)
	chatBody, err = normalizeStrictChatDeveloperRoles(account, targetURL, chatBody)
	if err != nil {
		writeAnthropicError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	chatBody = ensureDeepSeekChatReasoningPlaceholders(account, chatBody)
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	upstreamReq, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, targetURL, bytes.NewReader(chatBody))
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}
	upstreamReq = upstreamReq.WithContext(WithHTTPUpstreamProfile(upstreamReq.Context(), HTTPUpstreamProfileOpenAI))
	if c != nil && c.Request != nil {
		for k, vals := range c.Request.Header {
			if !openaiCCRawAllowedHeaders[strings.ToLower(k)] {
				continue
			}
			for _, v := range vals {
				upstreamReq.Header.Add(k, v)
			}
		}
	}
	upstreamReq.Header.Set("Content-Type", "application/json")
	upstreamReq.Header.Set("Authorization", "Bearer "+token)
	if chatReq.Stream {
		upstreamReq.Header.Set("Accept", "text/event-stream")
	} else {
		upstreamReq.Header.Set("Accept", "application/json")
	}
	applyOpenCodeUpstreamUserAgent(account, targetURL, upstreamReq.Header)
	account.ApplyHeaderOverrides(upstreamReq.Header)
	applyOpenCodeSessionHeader(c, account, targetURL, upstreamReq.Header, chatBody, body)
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	if account.Platform != PlatformGrok {
		SetActualOpenAIUpstreamEndpoint(c, "/v1/chat/completions")
	}
	resp, err := s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		upstreamMsg := sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(respBody))
		if account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode) && !isUserContentRejectionBody(respBody) && !isOpenAIDeterministicRequestError(resp.StatusCode, respBody) && !isOpenAIContextWindowError(upstreamMsg, respBody) && !isOpenAIRequestBodyTooLargeError(resp.StatusCode, upstreamMsg, respBody) {
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			return nil, poolModeStatusFailover(resp, account)
		}
		if s.shouldFailoverOpenAIUpstreamResponse(ctx, resp.StatusCode, upstreamMsg, respBody) {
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
			})
			shouldDisable := s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, upstreamModel)
			retryableOnSameAccount := !shouldDisable && account.IsPoolMode() && (account.IsPoolModeRetryableStatus(resp.StatusCode) || isOpenAITransientProcessingError(resp.StatusCode, upstreamMsg, respBody))
			return nil, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, shouldDisable, retryableOnSameAccount)
		}
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
		return s.handleAnthropicErrorResponse(resp, c, account, normalizedModel)
	}
	var result *OpenAIForwardResult
	if chatReq.Stream {
		result, err = s.handleAnthropicFromRawChatCompletionsStream(resp, c, originalModel, billingModel, upstreamModel, startTime)
	} else {
		result, err = s.handleAnthropicFromRawChatCompletionsJSON(resp, c, originalModel, billingModel, upstreamModel, startTime)
	}
	if result != nil {
		if reasoningEffort != nil {
			result.ReasoningEffort = reasoningEffort
		} else if effort := normalizeOpenAIReasoningEffortForModel(chatReq.ReasoningEffort, upstreamModel); effort != "" {
			result.ReasoningEffort = &effort
		}
	}
	return result, err
}

func (s *OpenAIGatewayService) handleAnthropicFromRawChatCompletionsJSON(resp *http.Response, c *gin.Context, originalModel, billingModel, upstreamModel string, startTime time.Time) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, fmt.Errorf("read chat completions response: %w", err)
	}
	var chatResp apicompat.ChatCompletionsResponse
	if err := json.Unmarshal(body, &chatResp); err != nil {
		return nil, fmt.Errorf("parse chat completions response: %w", err)
	}
	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.JSON(http.StatusOK, apicompat.ChatCompletionsResponseToAnthropic(&chatResp, originalModel))
	return &OpenAIForwardResult{
		RequestID: requestID, ResponseID: chatResp.ID,
		Usage: openAIUsageFromChatUsage(chatResp.Usage),
		Model: originalModel, BillingModel: billingModel, UpstreamModel: upstreamModel,
		UpstreamEndpoint: messagesRawChatEndpoint,
		Duration:         time.Since(startTime),
	}, nil
}

// MessagesChatStreamIncompleteError ends a Chat-backed Messages attempt without
// replay. ObservedUsage means the accompanying result holds metered tokens;
// ClientDisconnected means the handler must not attempt another write or flush.
type MessagesChatStreamIncompleteError struct {
	ObservedUsage      bool
	ClientDisconnected bool
	cause              error
}

func (e *MessagesChatStreamIncompleteError) Error() string {
	return "stream usage incomplete: " + e.cause.Error()
}

func (e *MessagesChatStreamIncompleteError) Unwrap() error { return e.cause }

func (s *OpenAIGatewayService) handleAnthropicFromRawChatCompletionsStream(resp *http.Response, c *gin.Context, originalModel, billingModel, upstreamModel string, startTime time.Time) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")
	state := apicompat.NewChatCompletionsToAnthropicStreamState(originalModel)
	stream := newAnthropicCompatStream(s.cfg, c, resp, "openai messages chat fallback", requestID)
	defer stream.stop()
	// Bound the whole offline drain, not just the gap between upstream lines.
	stream.maxDisconnectDrain = anthropicNativeStreamInterval(s.cfg)
	if stream.maxDisconnectDrain <= 0 {
		stream.maxDisconnectDrain = anthropicCompatDisconnectDrainInterval
	}
	var usage OpenAIUsage
	var firstTokenMs *int
	finishReason := ""
	sawInvalidOrError := false
	sawClosedUsage := false
	pendingUsageInEvent := false
	unclosedEvent := false
	startSize := c.Writer.Size()
	resultWithUsage := func() *OpenAIForwardResult {
		terminalEvent := ""
		if !sawInvalidOrError {
			if stream.sawTerminal {
				terminalEvent = "[DONE]"
			} else if finishReason != "" {
				terminalEvent = finishReason
			}
		}
		return &OpenAIForwardResult{
			RequestID:             requestID,
			ResponseID:            state.ResponseID,
			Usage:                 usage,
			Model:                 originalModel,
			BillingModel:          billingModel,
			UpstreamModel:         upstreamModel,
			UpstreamEndpoint:      messagesRawChatEndpoint,
			Stream:                true,
			ClientDisconnect:      stream.clientDisconnected,
			UpstreamTerminalEvent: terminalEvent,
			Duration:              time.Since(startTime),
			FirstTokenMs:          firstTokenMs,
		}
	}
	clientConnected := func() bool {
		select {
		case <-stream.clientGone:
			stream.markClientDisconnected()
		default:
		}
		return !stream.clientDisconnected
	}
	incomplete := func(err error) (*OpenAIForwardResult, error) {
		disconnected := !clientConnected()
		committed := c.Writer.Size() != startSize
		if !committed && !disconnected {
			return nil, err
		}
		failure := &MessagesChatStreamIncompleteError{
			ObservedUsage: usage.hasObservedTokens(), ClientDisconnected: disconnected, cause: err,
		}
		if committed || failure.ObservedUsage {
			return resultWithUsage(), failure
		}
		return nil, failure
	}
	streamHeadersWritten := false
	writeEvents := func(events []apicompat.AnthropicStreamEvent) error {
		if len(events) == 0 || !clientConnected() {
			return nil
		}
		encoded := make([]string, 0, len(events))
		for _, event := range events {
			sse, err := apicompat.ResponsesAnthropicEventToSSE(event)
			if err != nil {
				return fmt.Errorf("marshal anthropic stream event: %w", err)
			}
			encoded = append(encoded, sse)
		}
		for _, sse := range encoded {
			if !clientConnected() {
				return nil
			}
			// Stage SSE headers with the first encoded frame so pre-output
			// failures can still use the handler's normal JSON error response.
			if !streamHeadersWritten {
				h := c.Writer.Header()
				if s.responseHeaderFilter != nil {
					responseheaders.WriteFilteredHeaders(h, resp.Header, s.responseHeaderFilter)
				}
				h.Set("Content-Type", "text/event-stream")
				h.Set("Cache-Control", "no-cache")
				h.Set("Connection", "keep-alive")
				streamHeadersWritten = true
			}
			if n, err := c.Writer.WriteString(sse); err != nil || n != len(sse) {
				stream.markClientDisconnected()
				return nil
			}
		}
		if clientConnected() {
			c.Writer.Flush()
		}
		return nil
	}
	for {
		clientConnected()
		line, ok := stream.nextLine()
		if !ok {
			break
		}
		if strings.TrimRight(line, "\r\n") == "" {
			if pendingUsageInEvent && !sawInvalidOrError {
				sawClosedUsage = true
			}
			pendingUsageInEvent = false
			unclosedEvent = false
			continue
		}
		unclosedEvent = true
		trimmedLine := strings.TrimSpace(line)
		payload, ok := extractOpenAISSEDataLine(trimmedLine)
		if !ok {
			if isOpenAIChatSSEErrorEventLine(trimmedLine) {
				sawInvalidOrError = true
			}
			continue
		}
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			stream.sawTerminal = true
			unclosedEvent = false
			break
		}
		if isOpenAIChatSSEErrorPayload(payload) {
			sawInvalidOrError = true
		}
		var chunk apicompat.ChatCompletionsChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return incomplete(fmt.Errorf("parse chat completions stream event: %w", err))
		}
		if firstTokenMs == nil && chatChunkStartsResponsesOutput(&chunk) {
			value := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &value
		}
		chunkHasFinishReason := false
		for _, choice := range chunk.Choices {
			if choice.FinishReason != nil && strings.TrimSpace(*choice.FinishReason) != "" {
				chunkHasFinishReason = true
				if valid, ok := isValidOpenAIChatCompletionFinishReason(*choice.FinishReason); ok {
					finishReason = valid
				} else {
					sawInvalidOrError = true
				}
			}
		}
		if chunk.Usage != nil {
			next := openAIUsageFromChatUsage(chunk.Usage)
			if !next.hasObservedTokens() && usage.hasObservedTokens() {
				// Do not let an empty late snapshot erase billing or downstream terminal usage.
				chunk.Usage = nil
			} else {
				usage = next
			}
		}
		if len(chunk.Choices) > 0 {
			if !chunkHasFinishReason {
				// Any in-progress generation delta invalidates earlier usage-only
				// snapshots as a clean-EOF terminal marker, even when the delta
				// itself carries an empty or cumulative running usage object.
				sawClosedUsage = false
				pendingUsageInEvent = false
			}
		} else if chunk.Usage != nil && usage.hasObservedTokens() {
			pendingUsageInEvent = true
		}
		if stream.clientDisconnected {
			// Keep billing metadata, but do not accumulate text or tool arguments
			// during a drain when they can no longer be delivered.
			if chunk.ID != "" {
				state.ResponseID = chunk.ID
			}
			continue
		}
		if err := writeEvents(apicompat.ChatCompletionsChunkToAnthropicEvents(&chunk, state)); err != nil {
			return incomplete(err)
		}
	}
	if err := stream.readErr; err != nil && !errors.Is(err, io.EOF) {
		return incomplete(fmt.Errorf("read chat completions stream: %w", err))
	}
	hasClosedUsageTerminal := sawClosedUsage && !unclosedEvent && !sawInvalidOrError
	if !stream.clientDisconnected && !stream.sawTerminal && finishReason == "" && !hasClosedUsageTerminal {
		return incomplete(errors.New("missing terminal event"))
	}
	if !stream.sawTerminal {
		logger.L().Debug("openai messages chat fallback: upstream stream ended without done sentinel", zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)))
	}
	if !stream.clientDisconnected {
		if err := writeEvents(apicompat.FinalizeChatCompletionsAnthropicStream(state)); err != nil {
			return incomplete(err)
		}
	}
	return resultWithUsage(), nil
}

func openAIUsageFromChatUsage(usage *apicompat.ChatUsage) OpenAIUsage {
	if usage == nil {
		return OpenAIUsage{}
	}
	result := OpenAIUsage{InputTokens: usage.PromptTokens, OutputTokens: usage.CompletionTokens}
	if details := usage.CompletionTokensDetails; details != nil {
		result.OutputTokens = int(xai.IncludeIndependentReasoningTokens(int64(usage.PromptTokens), int64(usage.CompletionTokens), int64(usage.TotalTokens), int64(details.ReasoningTokens)))
	}
	if usage.PromptTokensDetails != nil {
		result.CacheReadInputTokens = usage.PromptTokensDetails.CachedTokens
	}
	return result
}

func ensureCodexOAuthInstructionsField(reqBody map[string]any) {
	if reqBody == nil {
		return
	}
	if value, ok := reqBody["instructions"]; !ok || value == nil {
		reqBody["instructions"] = ""
		return
	}
	if _, ok := reqBody["instructions"].(string); !ok {
		reqBody["instructions"] = ""
	}
}

// handleAnthropicErrorResponse reads an upstream error and returns it in
// Anthropic error format.
func (s *OpenAIGatewayService) handleAnthropicErrorResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	requestedModel ...string,
) (*OpenAIForwardResult, error) {
	return s.handleCompatErrorResponse(resp, c, account, writeAnthropicError, requestedModel...)
}

// handleAnthropicBufferedStreamingResponse reads all Responses SSE events from
// the upstream streaming response, finds the terminal event (response.completed
// / response.incomplete / response.failed), converts the complete response to
// Anthropic Messages JSON format, and writes it to the client.
// This is used when the client requested stream=false but the upstream is always
// streaming.
func (s *OpenAIGatewayService) handleAnthropicBufferedStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	billingModel string,
	upstreamModel string,
	startTime time.Time,
	accounts ...*Account,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")
	account := firstOpenAIResponseAccount(accounts)

	terminal, usage, acc, err := s.readOpenAICompatBufferedTerminal(resp, c, account, "openai messages buffered", requestID, func(payload []byte) error {
		if err := writeOpenAIResponseFailedRule(c, account, false, requestID, payload, writeAnthropicError); err != nil {
			return err
		}
		if msg, ok := anthropicContextWindowRejectionMessage(payload); ok {
			setOpsUpstreamError(c, http.StatusBadRequest, msg, "")
			writeAnthropicContextWindowRejection(c, msg)
			return wrapOpenAIContextWindowError(fmt.Errorf("upstream context window exceeded (request_id=%s): %s", requestID, msg))
		}
		// No custom rule matched: an ordinary failed terminal must not become an Anthropic success.
		return s.chatTerminalFailedFailover(c, account, requestID, payload, resp.Header)
	})
	if err != nil {
		var readErr *openAICompatBufferedReadError
		if errors.As(err, &readErr) && readErr != nil {
			return nil, readErr.cause
		}
		return nil, err
	}

	if terminal == nil {
		wasWritten := c.Writer.Written()
		writeAnthropicError(c, http.StatusBadGateway, "api_error", "Upstream stream ended without a terminal response event")
		if !wasWritten {
			MarkResponseCommitted(c)
		}
		return nil, fmt.Errorf("upstream stream ended without terminal event")
	}
	finalResponse := terminal.Response

	// When the terminal event has an empty output array, reconstruct from
	// accumulated delta events so the client receives the full content.
	acc.SupplementResponseOutput(finalResponse)

	anthropicResp := apicompat.ResponsesToAnthropic(finalResponse, originalModel)
	// ResponsesToAnthropic reads only response.usage. When the terminal event
	// carried usage at the top level, the wire usage comes from the same chosen
	// usage that feeds accounting.
	if finalResponse.Usage == nil {
		anthropicResp.Usage = anthropicWireUsageFromOpenAIUsage(usage)
	}

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	// The upstream response is SSE, but this branch converts it into a buffered
	// Anthropic Messages JSON response. Override the copied upstream content type.
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.JSON(http.StatusOK, anthropicResp)

	result := &OpenAIForwardResult{
		RequestID:                   requestID,
		ResponseID:                  finalResponse.ID,
		Usage:                       usage,
		Model:                       originalModel,
		BillingModel:                billingModel,
		UpstreamModel:               upstreamModel,
		UpstreamResponseModel:       ObservedUpstreamResponseModel(c),
		UpstreamResponseServiceTier: usage.ResponseServiceTier,
		Stream:                      false,
		Duration:                    time.Since(startTime),
	}
	if counter := grokSearchCounterFromContext(c); counter != nil {
		result.GrokNativeSearchCount = counter.count
	}
	return result, nil
}

func isOpenAICompatResponsesTerminalEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.completed", "response.done", "response.incomplete", "response.failed", "response.cancelled", "response.canceled", "error":
		return true
	default:
		return false
	}
}

// openAICompatTerminalServiceTier returns the processing tier declared by a
// terminal Responses API event (V03-T13, upstream 75faedda9).
func openAICompatTerminalServiceTier(payload string, eventType string) string {
	var observer openAIResponseServiceTierObserver
	observer.ObservePayload([]byte(payload), eventType)
	return observer.ServiceTier()
}

func isOpenAICompatDoneSentinelLine(line string) bool {
	payload, ok := extractOpenAISSEDataLine(line)
	return ok && strings.TrimSpace(payload) == "[DONE]"
}

// openAICompatBufferedReadError 只标记错误发生在上游响应体读取阶段；
// 具体端点自行决定是否允许重放请求，避免共享读取器扩大重试范围。
type openAICompatBufferedReadError struct {
	cause error
}

func (e *openAICompatBufferedReadError) Error() string { return e.cause.Error() }
func (e *openAICompatBufferedReadError) Unwrap() error { return e.cause }

func (s *OpenAIGatewayService) readOpenAICompatBufferedTerminal(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	logPrefix string,
	requestID string,
	onFailed func([]byte) error,
) (*apicompat.ResponsesStreamEvent, OpenAIUsage, *apicompat.BufferedResponseAccumulator, error) {
	acc := apicompat.NewBufferedResponseAccumulator()
	var usage OpenAIUsage
	if resp == nil || resp.Body == nil {
		return nil, usage, acc, errors.New("upstream response body is nil")
	}

	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, nil))

	streamInterval := s.openAICompatStreamIdleTimeout(account)
	var timeoutCh <-chan time.Time
	var timeoutTimer *time.Timer
	resetTimeout := func() {
		if streamInterval <= 0 {
			return
		}
		if timeoutTimer == nil {
			timeoutTimer = time.NewTimer(streamInterval)
			timeoutCh = timeoutTimer.C
			return
		}
		if !timeoutTimer.Stop() {
			select {
			case <-timeoutTimer.C:
			default:
			}
		}
		timeoutTimer.Reset(streamInterval)
	}
	stopTimeout := func() {
		if timeoutTimer == nil {
			return
		}
		if !timeoutTimer.Stop() {
			select {
			case <-timeoutTimer.C:
			default:
			}
		}
	}
	resetTimeout()
	defer stopTimeout()

	type scanEvent struct {
		line string
		err  error
	}
	events := make(chan scanEvent, 16)
	done := make(chan struct{})
	queueBudget := newSSEQueueBudget(s.cfg)
	go func() {
		defer close(events)
		for scanner.Scan() {
			if !queueBudget.acquire(len(scanner.Bytes()), done) {
				return
			}
			select {
			case events <- scanEvent{line: scanner.Text()}:
			case <-done:
				queueBudget.release(len(scanner.Bytes()))
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case events <- scanEvent{err: err}:
			case <-done:
			}
		}
	}()
	defer close(done)

	var parser openAICompatSSEFrameParser
	searchCounter := grokSearchCounterFromContext(c)
	for {
		select {
		case ev, ok := <-events:
			if ok {
				queueBudget.release(len(ev.line))
			}
			if !ok {
				if frame, ok := parser.Finish(); ok {
					payload := openAICompatPayloadWithEventType(frame.Data, frame.EventType)
					var event apicompat.ResponsesStreamEvent
					if err := json.Unmarshal([]byte(payload), &event); err == nil {
						searchCounter.observeEvent(payload, event.Type)
						if event.Type == "response.failed" || isOpenAICompatContextWindowBareError(event.Type, frame.EventType, []byte(payload)) {
							if err := onFailed([]byte(payload)); err != nil {
								return nil, usage, acc, err
							}
						}
						acc.ProcessEvent(&event)
						// V06-T16：缓冲聚合读取也按事件顺序观测上游响应模型，
						// 终止帧无 model 时保留首个声明（与原生 Responses 一致）。
						observeOpenAIResponseModel(c, []byte(payload), event.Type)
						if isOpenAICompatResponsesTerminalEvent(event.Type) && event.Response != nil {
							if terminalUsage := openAICompatTerminalUsage(&event); terminalUsage != nil {
								usage = copyOpenAIUsageFromResponsesUsage(terminalUsage)
							}
							usage.ResponseServiceTier = openAICompatTerminalServiceTier(payload, event.Type)
							return &event, usage, acc, nil
						}
					}
				}
				return nil, usage, acc, nil
			}
			resetTimeout()
			if ev.err != nil {
				if !errors.Is(ev.err, context.Canceled) && !errors.Is(ev.err, context.DeadlineExceeded) {
					logger.L().Warn(logPrefix+": read error",
						zap.Error(ev.err),
						zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
					)
				}
				return nil, usage, acc, &openAICompatBufferedReadError{cause: ev.err}
			}

			if isOpenAICompatDoneSentinelLine(ev.line) {
				return nil, usage, acc, nil
			}
			frame, ok := parser.AddLine(ev.line)
			if !ok {
				continue
			}
			payload := openAICompatPayloadWithEventType(frame.Data, frame.EventType)

			var event apicompat.ResponsesStreamEvent
			if err := json.Unmarshal([]byte(payload), &event); err != nil {
				logger.L().Warn(logPrefix+": failed to parse event",
					zap.Error(err),
					zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				)
				continue
			}

			// The decoded compatibility response omits fields such as execution.
			searchCounter.observeEvent(payload, event.Type)
			if event.Type == "response.failed" || isOpenAICompatContextWindowBareError(event.Type, frame.EventType, []byte(payload)) {
				if err := onFailed([]byte(payload)); err != nil {
					return nil, usage, acc, err
				}
			}
			acc.ProcessEvent(&event)
			// V06-T16：同上，主循环逐事件观测上游响应模型。
			observeOpenAIResponseModel(c, []byte(payload), event.Type)

			if isOpenAICompatResponsesTerminalEvent(event.Type) && event.Response != nil {
				if terminalUsage := openAICompatTerminalUsage(&event); terminalUsage != nil {
					usage = copyOpenAIUsageFromResponsesUsage(terminalUsage)
				}
				usage.ResponseServiceTier = openAICompatTerminalServiceTier(payload, event.Type)
				return &event, usage, acc, nil
			}

		case <-timeoutCh:
			_ = resp.Body.Close()
			logger.L().Warn(logPrefix+": data interval timeout",
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				zap.Duration("interval", streamInterval),
			)
			// Buffered reads write nothing to the client before the terminal, so a
			// Grok idle here is always pre-output and fails over with a typed error.
			if account.IsGrok() {
				if failure := s.grokPreOutputIdleFailover(c, account, requestID, streamInterval, false); failure != nil {
					return nil, usage, acc, failure
				}
			}
			return nil, usage, acc, fmt.Errorf("stream data interval timeout")
		}
	}
}

// handleAnthropicStreamingResponse reads Responses SSE events from upstream,
// converts each to Anthropic SSE events, and writes them to the client.
// When StreamKeepaliveInterval is configured, it uses a goroutine + channel
// pattern to send Anthropic ping events during periods of upstream silence,
// preventing proxy/client timeout disconnections.
func (s *OpenAIGatewayService) handleAnthropicStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	billingModel string,
	upstreamModel string,
	startTime time.Time,
	accounts ...*Account,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")
	account := firstOpenAIResponseAccount(accounts)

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

	state := apicompat.NewResponsesEventToAnthropicState()
	state.Model = originalModel
	var usage OpenAIUsage
	var tierObserver openAIResponseServiceTierObserver
	responseID := ""
	var firstTokenMs *int
	firstChunk := true
	clientDisconnected := false
	clientOutputStarted := false
	upstreamTerminalEvent := ""
	pendingSSE := make([]string, 0, 2)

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

	searchCounter := grokSearchCounterFromContext(c)

	// resultWithUsage builds the final result snapshot.
	resultWithUsage := func() *OpenAIForwardResult {
		var reqCtxErr error
		if c != nil && c.Request != nil {
			reqCtxErr = c.Request.Context().Err()
		}
		out := &OpenAIForwardResult{
			RequestID:                   requestID,
			ResponseID:                  responseID,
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
		}
		if searchCounter != nil && searchCounter.count > 0 {
			out.GrokNativeSearchCount = searchCounter.count
		}
		return out
	}

	var matchedFailure error
	var contextWindowRejectedBeforeCommit bool
	// processDataLine handles a single "data: ..." SSE line from upstream.
	processDataLine := func(payload, frameEventType string) bool {
		if firstChunk {
			firstChunk = false
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}

		var event apicompat.ResponsesStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			logger.L().Warn("openai messages stream: failed to parse event",
				zap.Error(err),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
			)
			return false
		}

		// 仅按兼容转换器支持的终止事件提取 usage，避免无意扩大事件语义。
		isTerminalEvent := isOpenAICompatResponsesTerminalEvent(event.Type)
		if isTerminalEvent {
			upstreamTerminalEvent = strings.TrimSpace(event.Type)
		}
		isContextWindowBareError := isOpenAICompatContextWindowBareError(event.Type, frameEventType, []byte(payload))
		// V06-T16：转换后的 Messages SSE 同样观测上游响应模型（只读审计）。
		observeOpenAIResponseModel(c, []byte(payload), event.Type)
		if isTerminalEvent || isContextWindowBareError {
			if event.Response != nil {
				if id := strings.TrimSpace(event.Response.ID); id != "" {
					responseID = id
				}
			}
			if terminalUsage := openAICompatTerminalUsage(&event); terminalUsage != nil {
				usage = copyOpenAIUsageFromResponsesUsage(terminalUsage)
			}
		}
		tierObserver.ObservePayload([]byte(payload), event.Type)
		searchCounter.observeEvent(payload, event.Type)

		if (event.Type == "response.failed" || isContextWindowBareError) && !clientDisconnected {
			matchedFailure = writeOpenAICompatResponseFailedRule(c, account, requestID, []byte(payload), true, writeAnthropicError)
			if matchedFailure != nil {
				return true
			}
			// Context window rejections are deterministic client errors, never failed over.
			if msg, ok := anthropicContextWindowRejectionMessage([]byte(payload)); ok {
				setOpsUpstreamError(c, http.StatusBadRequest, msg, "")
				contextWindowRejectedBeforeCommit = c == nil || c.Writer == nil || !c.Writer.Written()
				writeAnthropicContextWindowRejection(c, msg)
				matchedFailure = wrapOpenAIContextWindowError(fmt.Errorf("upstream context window exceeded (request_id=%s): %s", requestID, msg))
				return true
			}
			// No custom rule matched: stop before converting the failed terminal
			// into Anthropic events, so it can never be emitted as a Messages success.
			matchedFailure = s.chatTerminalFailedFailover(c, account, requestID, []byte(payload), resp.Header)
			return true
		}

		if clientDisconnected {
			return isTerminalEvent
		}
		// Convert to Anthropic events
		events := apicompat.ResponsesEventToAnthropicEvents(&event, state)
		for _, evt := range events {
			sse, err := apicompat.ResponsesAnthropicEventToSSE(evt)
			if err != nil {
				logger.L().Warn("openai messages stream: failed to marshal event",
					zap.Error(err),
					zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				)
				continue
			}
			// Hold the initial message_start prelude until actual content or a
			// normal terminal arrives so pre-output response.failed can fail over.
			if !clientOutputStarted && evt.Type == "message_start" {
				pendingSSE = append(pendingSSE, sse)
				continue
			}
			if !clientOutputStarted {
				writeStreamHeaders()
				for _, pending := range pendingSSE {
					if _, err := fmt.Fprint(c.Writer, pending); err != nil {
						clientDisconnected = true
						logger.L().Info("openai messages stream: client disconnected while flushing pending events",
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
				logger.L().Info("openai messages stream: client disconnected, continuing to drain upstream for billing",
					zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				)
				break
			}
		}
		if len(events) > 0 && !clientDisconnected && clientOutputStarted {
			c.Writer.Flush()
		}
		return isTerminalEvent
	}

	// finalizeStream sends any remaining Anthropic events and returns the result.
	finalizeStream := func() (*OpenAIForwardResult, error) {
		if matchedFailure != nil {
			if !c.Writer.Written() || contextWindowRejectedBeforeCommit {
				return nil, matchedFailure
			}
			return resultWithUsage(), matchedFailure
		}
		if finalEvents := apicompat.FinalizeResponsesAnthropicStream(state); len(finalEvents) > 0 && !clientDisconnected {
			for _, evt := range finalEvents {
				sse, err := apicompat.ResponsesAnthropicEventToSSE(evt)
				if err != nil {
					continue
				}
				if !clientOutputStarted {
					writeStreamHeaders()
					for _, pending := range pendingSSE {
						if _, err := fmt.Fprint(c.Writer, pending); err != nil {
							clientDisconnected = true
							logger.L().Info("openai messages stream: client disconnected during pending final flush",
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
					logger.L().Info("openai messages stream: client disconnected during final flush",
						zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
					)
					break
				}
			}
		}
		if !clientDisconnected && !clientOutputStarted && len(pendingSSE) > 0 {
			writeStreamHeaders()
			for _, pending := range pendingSSE {
				if _, err := fmt.Fprint(c.Writer, pending); err != nil {
					clientDisconnected = true
					logger.L().Info("openai messages stream: client disconnected during final pending flush",
						zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
					)
					break
				}
			}
			pendingSSE = pendingSSE[:0]
			clientOutputStarted = !clientDisconnected
		}
		if !clientDisconnected && clientOutputStarted {
			c.Writer.Flush()
		}
		return resultWithUsage(), nil
	}

	// handleScanErr logs scanner errors if meaningful.
	handleScanErr := func(err error) {
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			logger.L().Warn("openai messages stream: read error",
				zap.Error(err),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
			)
		}
	}
	missingTerminalErr := func() (*OpenAIForwardResult, error) {
		return resultWithUsage(), fmt.Errorf("stream usage incomplete: missing terminal event")
	}
	processFrame := func(frame openAICompatSSEFrame) bool {
		payload := openAICompatPayloadWithEventType(frame.Data, frame.EventType)
		return processDataLine(payload, frame.EventType)
	}

	// ── Determine keepalive interval ──
	keepaliveInterval := time.Duration(0)
	if s.cfg != nil && s.cfg.Gateway.StreamKeepaliveInterval > 0 {
		keepaliveInterval = time.Duration(s.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}

	// ── No keepalive: fast synchronous path (no goroutine overhead) ──
	if streamInterval <= 0 && keepaliveInterval <= 0 {
		var parser openAICompatSSEFrameParser
		for scanner.Scan() {
			line := scanner.Text()
			if isOpenAICompatDoneSentinelLine(line) {
				return missingTerminalErr()
			}
			frame, ok := parser.AddLine(line)
			if !ok {
				continue
			}
			if processFrame(frame) {
				return finalizeStream()
			}
		}
		if err := scanner.Err(); err != nil {
			handleScanErr(err)
			return resultWithUsage(), fmt.Errorf("stream usage incomplete: %w", err)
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

	// ── With keepalive: goroutine + channel + select ──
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
				// Upstream closed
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
				return resultWithUsage(), fmt.Errorf("stream usage incomplete: %w", ev.err)
			}
			lastDataAt = time.Now()
			line := ev.line
			if isOpenAICompatDoneSentinelLine(line) {
				return missingTerminalErr()
			}
			frame, ok := parser.AddLine(line)
			if !ok {
				continue
			}
			if processFrame(frame) {
				return finalizeStream()
			}

		case <-intervalCh:
			lastRead := time.Unix(0, atomic.LoadInt64(&lastReadAt))
			if time.Since(lastRead) < streamInterval {
				continue
			}
			if clientDisconnected {
				return resultWithUsage(), fmt.Errorf("stream usage incomplete after timeout")
			}
			logger.L().Warn("openai messages stream: data interval timeout",
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				zap.String("model", originalModel),
				zap.Duration("interval", streamInterval),
			)
			if account.IsGrok() {
				_ = resp.Body.Close()
				if failure := s.grokPreOutputIdleFailover(c, account, requestID, streamInterval, clientOutputStarted); failure != nil {
					return nil, failure
				}
			}
			return resultWithUsage(), fmt.Errorf("stream data interval timeout")

		case <-keepaliveCh:
			if clientDisconnected {
				continue
			}
			if time.Since(lastDataAt) < keepaliveInterval {
				continue
			}
			// Send Anthropic-format ping event
			writeStreamHeaders()
			if _, err := fmt.Fprint(c.Writer, "event: ping\ndata: {\"type\":\"ping\"}\n\n"); err != nil {
				// Client disconnected
				logger.L().Info("openai messages stream: client disconnected during keepalive",
					zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				)
				clientDisconnected = true
				continue
			}
			c.Writer.Flush()
		}
	}
}

// writeAnthropicError writes an error response in Anthropic Messages API format.
func writeAnthropicError(c *gin.Context, statusCode int, errType, message string) {
	// A complete JSON error is the whole HTTP response when nothing was written
	// before it. Mark it committed so the handler's SSE fallback cannot append an
	// event after it. If an SSE stream already started, keep the fallback.
	wasWritten := c.Writer.Written()
	c.JSON(statusCode, gin.H{
		"type": "error",
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
	if !wasWritten {
		MarkResponseCommitted(c)
	}
}

func isOpenAICompatContextWindowBareError(eventType, frameEventType string, payload []byte) bool {
	if strings.TrimSpace(eventType) != "error" && strings.TrimSpace(frameEventType) != "error" {
		return false
	}
	_, ok := anthropicContextWindowRejectionMessage(payload)
	return ok
}

func anthropicContextWindowRejectionMessage(payload []byte) (string, bool) {
	msg := extractOpenAISSEErrorMessage(payload)
	if !isOpenAIContextWindowError(msg, payload) {
		return "", false
	}
	if msg == "" {
		msg = "The input exceeds the context window"
	}
	return msg, true
}

// writeAnthropicContextWindowRejection writes a deterministic context-window
// error in Anthropic format and marks the response committed. Before any byte
// is written it returns HTTP 400 JSON; after SSE headers/output have started
// it emits a single protocol-correct Anthropic SSE error event.
func writeAnthropicContextWindowRejection(c *gin.Context, message string) {
	if c == nil || c.Writer == nil {
		return
	}
	MarkResponseCommitted(c)
	if !c.Writer.Written() {
		c.JSON(http.StatusBadRequest, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    "invalid_request_error",
				"message": message,
			},
		})
		return
	}
	encoded, _ := json.Marshal(gin.H{
		"type": "error",
		"error": gin.H{
			"type":    "invalid_request_error",
			"message": message,
		},
	})
	if _, err := fmt.Fprintf(c.Writer, "event: error\ndata: %s\n\n", encoded); err == nil {
		c.Writer.Flush()
	}
}

// openAICompatTerminalUsage returns the usage carried by a terminal Responses
// event. An explicit response.usage object wins, even when its counts are zero.
// Top-level usage is used only when response.usage is absent.
func openAICompatTerminalUsage(event *apicompat.ResponsesStreamEvent) *apicompat.ResponsesUsage {
	if event.Response != nil && event.Response.Usage != nil {
		return event.Response.Usage
	}
	return event.Usage
}

// anthropicWireUsageFromOpenAIUsage maps the chosen terminal usage to the
// Anthropic Messages wire shape. Input excludes cache read and creation tokens,
// matching apicompat.anthropicUsageFromResponsesUsage.
func anthropicWireUsageFromOpenAIUsage(usage OpenAIUsage) apicompat.AnthropicUsage {
	inputTokens := usage.InputTokens - usage.CacheReadInputTokens - usage.CacheCreationInputTokens
	if inputTokens < 0 {
		inputTokens = 0
	}
	return apicompat.AnthropicUsage{
		InputTokens:              inputTokens,
		OutputTokens:             usage.OutputTokens,
		CacheReadInputTokens:     usage.CacheReadInputTokens,
		CacheCreationInputTokens: usage.CacheCreationInputTokens,
	}
}

func copyOpenAIUsageFromResponsesUsage(usage *apicompat.ResponsesUsage) OpenAIUsage {
	if usage == nil {
		return OpenAIUsage{}
	}
	result := OpenAIUsage{
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
	}
	if details := usage.OutputTokensDetails; details != nil {
		result.OutputTokens = int(xai.IncludeIndependentReasoningTokens(int64(usage.InputTokens), int64(usage.OutputTokens), int64(usage.TotalTokens), int64(details.ReasoningTokens)))
	}
	if usage.InputTokensDetails != nil {
		result.CacheReadInputTokens = usage.InputTokensDetails.CachedTokens
	}
	return result
}
