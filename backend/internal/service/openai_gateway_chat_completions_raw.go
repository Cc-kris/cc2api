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
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// openaiCCRawAllowedHeaders 是 CC 直转路径专用的客户端 header 透传白名单。
//
// **关键**：不能复用 openaiAllowedHeaders——后者含 Codex 客户端专属 header
// （originator / session_id / x-codex-turn-state / x-codex-turn-metadata / conversation_id），
// 这些在 ChatGPT OAuth 上游是必需的，但透传给 DeepSeek/Kimi/GLM 等第三方
// OpenAI 兼容上游会造成：
//   - 完全忽略（多数友好厂商）——隐性污染上游统计
//   - 400 "unknown parameter"（严格上游）——可见错误
//
// 这里仅放行通用 HTTP header；content-type / authorization / accept 由上下文
// 显式设置，不依赖透传。
//
// 参见决策记录：
// pensieve/short-term/maxims/dont-reuse-shared-headers-whitelist-across-different-upstream-trust-domains
var openaiCCRawAllowedHeaders = map[string]bool{
	"accept-language": true,
	"user-agent":      true,
}

// forwardAsRawChatCompletions 直转客户端的 Chat Completions 请求到上游
// `{base_url}/v1/chat/completions`，**不**做 CC↔Responses 协议转换。
//
// 适用场景：account.platform=openai && account.type=apikey && 上游已被探测确认
// 不支持 /v1/responses 端点（如 DeepSeek/Kimi/GLM/Qwen 等第三方 OpenAI 兼容上游）。
//
// 与 ForwardAsChatCompletions 的关键差异：
//
//   - 不调用 apicompat.ChatCompletionsToResponses，body 仅做模型 ID 改写
//   - 上游 URL 拼到 /v1/chat/completions 而非 /v1/responses
//   - 流式响应 SSE 直接透传给客户端（上游 chunk 已是 CC 格式）
//   - 非流式响应 JSON 直接透传，仅按需提取 usage
//   - 不应用 codex OAuth transform（APIKey 路径无 OAuth）
//   - 不注入 prompt_cache_key（OAuth 专属机制）
//
// 调用入口：openai_gateway_chat_completions.go::ForwardAsChatCompletions
// 在函数顶部按 openai_compat.ShouldUseResponsesAPI 分流。
func (s *OpenAIGatewayService) forwardAsRawChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	startTime := time.Now()

	// 1. Parse minimal fields needed for routing/billing
	originalModel := gjson.GetBytes(body, "model").String()
	if originalModel == "" {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, fmt.Errorf("missing model in request")
	}
	ctx = upstreamErrorModelContext(ctx, []string{originalModel})
	clientStream := gjson.GetBytes(body, "stream").Bool()

	// 1b. Extract service tier from the raw body before any transformation.
	serviceTier := extractOpenAIServiceTierFromBody(body)

	// 2. Resolve model mapping (same as ForwardAsChatCompletions)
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
	if openai.IsGPT61SolModelSpelling(upstreamModel) && (len(gjson.GetBytes(body, "tools").Array()) > 0 || len(gjson.GetBytes(body, "functions").Array()) > 0) {
		err := fmt.Errorf("gpt-6.1-sol requires Responses for tool calls; this account only supports Chat Completions")
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	// GPT-5.6 的 max 需要按映射后的上游模型识别，才能与 xhigh 区分。
	reasoningEffort := extractOpenAIReasoningEffortFromBody(body, firstNonEmpty(upstreamModel, billingModel, originalModel))
	grokCacheIdentity := ""
	if account.Platform == PlatformGrok {
		grokCacheIdentity = resolveGrokCacheIdentity(c, body, "", upstreamModel)
	}

	// 3. Rewrite model in body (no protocol conversion)
	upstreamBody := body
	if upstreamModel != originalModel {
		upstreamBody = ReplaceModelInBody(body, upstreamModel)
	}
	upstreamBody = normalizeGLMChatRequestEffort(upstreamBody, upstreamModel)
	if ResolveThinkingProtocol(upstreamModel) == ThinkingProtocolPassbackRequired {
		if rewritten, applied := NormalizeChineseLLMThinking(upstreamBody, upstreamModel); applied {
			upstreamBody = rewritten
			logger.LegacyPrintf("service.openai_gateway", "Account %d: rewrote thinking.type for %s (Anthropic-SDK default 'enabled' -> vendor-specific)", account.ID, upstreamModel)
		}
	}
	if account.IsGrok() {
		var err error
		upstreamBody, err = normalizeGrokHighReasoningEffort(upstreamBody, upstreamModel, "reasoning_effort", "reasoningEffort")
		if err != nil {
			return nil, err
		}
		reasoningEffort = extractOpenAIReasoningEffortFromBody(upstreamBody, originalModel)
	}

	// 4. Apply OpenAI fast policy on the CC body
	updatedBody, policyErr := s.applyOpenAIFastPolicyToBody(ctx, account, upstreamModel, upstreamBody)
	if policyErr != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(policyErr, &blocked) {
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
			writeChatCompletionsError(c, http.StatusForbidden, "permission_error", blocked.Message)
		}
		return nil, policyErr
	}
	upstreamBody = updatedBody
	if account.Platform == PlatformGrok {
		// The raw Chat path bypasses the shared Responses sanitizer, so drop
		// the redundant automatic view_image tool here when the current turn
		// already carries an inline image.
		strippedBody, stripErr := stripRedundantGrokChatViewImageTool(upstreamBody)
		if stripErr != nil {
			return nil, fmt.Errorf("strip redundant Grok Chat view_image tool: %w", stripErr)
		}
		upstreamBody = strippedBody
	}
	token, tokenKind, err := s.getRequestCredential(ctx, c, account)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("account %d missing %s credential", account.ID, tokenKind)
	}
	var bridgeUsage OpenAIUsage
	if account.Platform == PlatformGrok {
		bridgedBody, usage, bridged, bridgeErr := s.bridgeGrokComposerImageInputs(ctx, c, account, upstreamBody, token)
		if bridgeErr != nil {
			var failoverErr *UpstreamFailoverError
			if !errors.As(bridgeErr, &failoverErr) && c != nil && c.Writer != nil && !c.Writer.Written() {
				writeChatCompletionsError(c, http.StatusBadGateway, "upstream_error", bridgeErr.Error())
			}
			return nil, bridgeErr
		}
		if bridged {
			upstreamBody = bridgedBody
			addOpenAIUsage(&bridgeUsage, usage)
		}
	}
	if clientStream {
		var usageErr error
		upstreamBody, usageErr = ensureOpenAIChatStreamUsage(upstreamBody)
		if usageErr != nil {
			return nil, fmt.Errorf("enable stream usage: %w", usageErr)
		}
	}
	if account.Platform == PlatformGrok {
		upstreamBody, err = stripGrokChatPromptCacheKey(upstreamBody)
		if err != nil {
			return nil, fmt.Errorf("remove Responses-only Grok prompt cache key: %w", err)
		}
		upstreamBody, err = sanitizeGrokResponsesUnsupportedFields(upstreamBody)
		if err != nil {
			return nil, fmt.Errorf("sanitize Grok Chat fields: %w", err)
		}
	}

	logger.L().Debug("openai chat_completions raw: forwarding without protocol conversion",
		zap.Int64("account_id", account.ID),
		zap.String("original_model", originalModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
		zap.Bool("stream", clientStream),
	)

	// 5. Build upstream request
	var targetURL string
	if account.Platform == PlatformGrok {
		targetURL, err = buildGrokChatCompletionsURL(account, s.cfg, s.settingService)
		if err != nil {
			return nil, fmt.Errorf("invalid grok base_url: %w", err)
		}
		SetActualOpenAIUpstreamEndpoint(c, grokChatRawEndpoint)
	} else {
		baseURL := account.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolChat)
		if baseURL == "" {
			baseURL = "https://api.openai.com"
		}
		var validatedURL string
		validatedURL, err = s.validateUpstreamBaseURL(baseURL)
		if err != nil {
			return nil, fmt.Errorf("invalid base_url: %w", err)
		}
		targetURL = buildOpenAIChatCompletionsURL(validatedURL)
	}

	upstreamBody, err = normalizeStrictChatDeveloperRoles(account, targetURL, upstreamBody)
	if err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	upstreamBody = ensureDeepSeekChatReasoningPlaceholders(account, upstreamBody)
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	upstreamReq, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, targetURL, bytes.NewReader(upstreamBody))
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}
	profile := HTTPUpstreamProfileOpenAI
	if account.IsGrok() {
		profile = HTTPUpstreamProfileGrok
	}
	upstreamReq = upstreamReq.WithContext(WithHTTPUpstreamProfile(upstreamReq.Context(), profile))
	upstreamReq.Header.Set("Content-Type", "application/json")
	upstreamReq.Header.Set("Authorization", "Bearer "+token)
	if clientStream {
		upstreamReq.Header.Set("Accept", "text/event-stream")
	} else {
		upstreamReq.Header.Set("Accept", "application/json")
	}

	// 透传白名单中的客户端 header。详见 openaiCCRawAllowedHeaders 的设计说明。
	for key, values := range c.Request.Header {
		lowerKey := strings.ToLower(key)
		if openaiCCRawAllowedHeaders[lowerKey] {
			for _, v := range values {
				upstreamReq.Header.Add(key, v)
			}
		}
	}
	if account.Platform == PlatformGrok {
		if account.IsGrokOAuth() && isGrokCLIProxyTarget(targetURL) {
			applyGrokCLIHeaders(upstreamReq.Header)
		}
		applyGrokCacheHeaders(upstreamReq.Header, grokCacheIdentity)
		account.ApplyHeaderOverrides(upstreamReq.Header)
	} else {
		if customUA := account.GetOpenAIUserAgent(); customUA != "" {
			upstreamReq.Header.Set("user-agent", customUA)
		}
		applyOpenCodeUpstreamUserAgent(account, targetURL, upstreamReq.Header)
		account.ApplyHeaderOverrides(upstreamReq.Header)
		applyOpenCodeSessionHeader(c, account, targetURL, upstreamReq.Header, upstreamBody)
	}

	// 6. Send request
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	// Record the endpoint only once this route is about to send. Grok sets its own
	// endpoint at build time above.
	if account.Platform != PlatformGrok {
		SetActualOpenAIUpstreamEndpoint(c, "/v1/chat/completions")
	}
	upstreamStart := time.Now()
	resp, err := s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	defer func() { _ = resp.Body.Close() }()

	// 7. Handle error response with failover
	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(respBody))

		upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
		upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
		if account.Platform == PlatformGrok {
			kind := "http_error"
			if s.shouldFailoverGrokUpstreamError(ctx, resp.StatusCode, respBody) {
				kind = "failover"
			}
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  firstNonEmpty(resp.Header.Get("x-request-id"), resp.Header.Get("xai-request-id")),
				Kind:               kind,
				Message:            upstreamMsg,
			})
			s.handleGrokAccountUpstreamError(withGrokTeamRateLimitModel(ctx, upstreamModel), account, resp.StatusCode, resp.Header, respBody)
			if s.shouldFailoverGrokUpstreamError(ctx, resp.StatusCode, respBody) {
				return nil, newGrokUpstreamFailoverError(account, resp.StatusCode, resp.Header, respBody)
			}
			return s.handleChatCompletionsErrorResponse(resp, c, account, originalModel)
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
	if account.Platform == PlatformGrok {
		s.updateGrokUsageFromResponse(withGrokTeamRateLimitModel(ctx, upstreamModel), account, resp.Header, resp.StatusCode)
	}

	// 8. Forward response
	var result *OpenAIForwardResult
	var forwardErr error
	if clientStream {
		result, forwardErr = s.streamRawChatCompletions(c, resp, account, originalModel, billingModel, upstreamModel, reasoningEffort, serviceTier, startTime)
	} else {
		result, forwardErr = s.bufferRawChatCompletions(c, resp, account, originalModel, billingModel, upstreamModel, reasoningEffort, serviceTier, startTime)
	}
	if result != nil && account.Platform == PlatformGrok {
		addOpenAIUsage(&result.Usage, bridgeUsage)
		if bridgeUsage.InputTokens > 0 || bridgeUsage.OutputTokens > 0 || bridgeUsage.CacheCreationInputTokens > 0 || bridgeUsage.CacheReadInputTokens > 0 {
			result.AuxiliaryUsages = append(result.AuxiliaryUsages, OpenAIAuxiliaryUsage{
				Model: grokComposerImageBridgeVisionModel,
				Usage: bridgeUsage,
			})
		}
		result.UpstreamEndpoint = grokChatRawEndpoint
	}
	return result, forwardErr
}

// streamRawChatCompletions 透传上游 CC SSE 流到客户端，并提取 usage（包括
// 末尾 [DONE] 之前的 chunk 中的 usage 字段，按 OpenAI CC 协议）。
//
// usage 字段仅在客户端请求 stream_options.include_usage=true 时出现于上游响应中。
// 网关会对上游强制打开 include_usage 以保证计费完整，并原样向下游透传 usage，
// 让级联代理或下游计费系统也能拿到完整用量。
func (s *OpenAIGatewayService) streamRawChatCompletions(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	reasoningEffort *string,
	serviceTier *string,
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

	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, scanSSELinesPreservingEndings))

	var usage OpenAIUsage
	var tierObserver openAIResponseServiceTierObserver
	var firstTokenMs *int
	clientDisconnected := false
	clientOutputStarted := false
	pendingLines := make([]string, 0, 8)
	eventLines := make([]string, 0, 8)
	refusalDetector := newOpenAIChatSilentRefusalDetector()
	requireUsage := requiresBillableGrokChatUsage(account, originalModel, billingModel, upstreamModel, channelRequestedModelFromGin(c))
	var terminal openAIRawStreamTerminalState
	mode := openAIRawStreamModeUndecided
	if isOpenAIRawSSEContentType(resp.Header.Get("Content-Type")) {
		mode = openAIRawStreamModeSSE
	}
	docRawBytes := int64(0)
	docMaxBytes := resolveUpstreamResponseReadLimit(s.cfg)
	docTooLarge := false
	unclosedSSEEvent := false

	writeLine := func(line string) {
		if clientDisconnected {
			return
		}
		if !clientOutputStarted && !canReleaseChatPrelude(refusalDetector, requireUsage, usage) {
			pendingLines = append(pendingLines, line)
			return
		}
		if !clientOutputStarted {
			writeStreamHeaders()
			for _, pending := range pendingLines {
				if _, werr := c.Writer.WriteString(pending + "\n"); werr != nil {
					clientDisconnected = true
					logger.L().Debug("openai chat_completions raw: client disconnected, continuing to drain upstream for billing",
						zap.Error(werr),
						zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
					)
					return
				}
			}
			pendingLines = pendingLines[:0]
			clientOutputStarted = true
		}
		if _, werr := c.Writer.WriteString(line + "\n"); werr != nil {
			clientDisconnected = true
			logger.L().Debug("openai chat_completions raw: client disconnected, continuing to drain upstream for billing",
				zap.Error(werr),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
			)
		}
	}

	missingUsage := func() error {
		return newGrokMissingUsageFailoverError(c, account, firstNonEmpty(requestID, resp.Header.Get("xai-request-id")))
	}
	lacksUsage := func() bool {
		return requireUsage && !refusalDetector.sawError && !hasBillableGrokChatUsage(usage)
	}
	commitEvent := func(lines []string, includeBlankLine bool, allowNonSSEContent bool) error {
		sawDoneInEvent := false
		for _, line := range lines {
			if payload, ok := extractOpenAISSEDataLine(line); ok {
				trimmedPayload := strings.TrimSpace(payload)
				terminal.ObserveDataLine(trimmedPayload)
				if trimmedPayload == "[DONE]" {
					sawDoneInEvent = true
				} else {
					requireUsage = requireUsage || requiresBillableGrokChatUsage(nil, gjson.Get(payload, "model").String())
					if u := extractCCStreamUsage(payload); u != nil {
						if requireUsage {
							u.CacheCreationInputTokens = int(gjson.Get(payload, "usage.cache_creation_input_tokens").Int())
						}
						// An empty trailing usage object cannot erase an already-observed snapshot.
						if (!usage.hasObservedTokens() || u.hasObservedTokens()) &&
							(!requireUsage || !hasBillableGrokChatUsage(usage) || hasBillableGrokChatUsage(*u)) {
							usage = *u
						}
					}
					eventType := gjson.Get(payload, "type").String()
					tierObserver.ObservePayload([]byte(payload), eventType)
					// V06-T16：审计观测不再依赖"客户端模型被映射改写"。
					// 未映射（原样透传）的 Grok 模型同样要记录上游实际返回的模型。
					if strings.Contains(payload, `"model"`) {
						observeOpenAIResponseModel(c, []byte(payload), eventType)
					}
					if firstTokenMs == nil && !isOpenAIChatUsageOnlyStreamChunk(payload) {
						elapsed := int(time.Since(startTime).Milliseconds())
						firstTokenMs = &elapsed
					}
				}
			} else if allowNonSSEContent {
				terminal.ObserveNonDataLine(line)
			} else if isOpenAIChatSSEErrorEventLine(line) {
				terminal.sawInvalidOrError = true
			}
			refusalDetector.ObserveSSELine(line)
		}
		if sawDoneInEvent && lacksUsage() {
			return missingUsage()
		}
		for _, line := range lines {
			writeLine(s.replaceModelInSSELine(line, upstreamModel, originalModel))
		}
		if includeBlankLine {
			writeLine("")
		}
		if !clientDisconnected && clientOutputStarted {
			c.Writer.Flush()
		}
		return nil
	}

	firstLine := true
	for scanner.Scan() {
		rawLine := scanner.Text()
		rawLineBytes := int64(len(rawLine))
		line := strings.TrimRight(rawLine, "\r\n")
		if firstLine {
			firstLine = false
			line = strings.TrimPrefix(line, "\xef\xbb\xbf")
		}
		switch mode {
		case openAIRawStreamModeUndecided:
			if strings.Trim(line, " \t\r\n") == "" {
				docRawBytes += rawLineBytes
				if docRawBytes > docMaxBytes {
					docTooLarge = true
					break
				}
				eventLines = append(eventLines, line)
				continue
			}
			if isOpenAIRawSSEFieldLine(line) {
				mode = openAIRawStreamModeSSE
				clear(eventLines)
				eventLines = eventLines[:0]
				eventLines = append(eventLines, line)
				continue
			}
			mode = openAIRawStreamModeBareJSON
			docRawBytes += rawLineBytes
			if docRawBytes > docMaxBytes {
				docTooLarge = true
				break
			}
			eventLines = append(eventLines, line)
			continue
		case openAIRawStreamModeBareJSON:
			docRawBytes += rawLineBytes
			if docRawBytes > docMaxBytes {
				docTooLarge = true
				break
			}
			eventLines = append(eventLines, line)
			continue
		case openAIRawStreamModeSSE:
			if line == "" {
				if err := commitEvent(eventLines, true, false); err != nil {
					clear(eventLines)
					return nil, err
				}
				clear(eventLines)
				eventLines = eventLines[:0]
				continue
			}
			eventLines = append(eventLines, line)
		}
		if docTooLarge {
			break
		}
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
			ReasoningEffort:             reasoningEffort,
			ServiceTier:                 serviceTier,
			Stream:                      true,
			ClientDisconnect:            clientDisconnected || reqCtxErr != nil,
			UpstreamTerminalEvent:       terminal.TerminalEvent(),
			Duration:                    time.Since(startTime),
			FirstTokenMs:                firstTokenMs,
		}
	}

	scanErr := scanner.Err()
	if docTooLarge && scanErr == nil {
		scanErr = ErrUpstreamResponseBodyTooLarge
	}
	if len(eventLines) > 0 {
		// Buffer trailing lines without a closing blank line (\n\n):
		// - In bare-JSON document mode (non-text/event-stream, non-SSE first
		//   non-whitespace line), validate the entire accumulated document on
		//   clean EOF before committing; any invalid/truncated JSON fragment is
		//   discarded and marked truncated.
		// - In SSE/undecided mode (or on any scan error), discard unclosed lines
		//   so neither partial/oversized frames nor unclosed `data: [DONE]` leak.
		if mode == openAIRawStreamModeBareJSON && scanErr == nil && isOpenAIRawValidJSONPayload(eventLines) {
			if err := commitEvent(eventLines, false, true); err != nil {
				clear(eventLines)
				return nil, err
			}
		} else if scanErr == nil {
			unclosedSSEEvent = true
		}
		clear(eventLines)
		eventLines = eventLines[:0]
	}

	var reqCtx context.Context
	if c != nil && c.Request != nil {
		reqCtx = c.Request.Context()
	}
	clientAborted := clientDisconnected || (reqCtx != nil && reqCtx.Err() != nil)

	if lacksUsage() && scanErr == nil && !unclosedSSEEvent {
		return nil, missingUsage()
	}
	if scanErr != nil && !clientAborted {
		logger.L().Warn("openai chat_completions raw: stream read error",
			zap.Error(scanErr),
			zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
		)
	}
	if scanErr == nil && !unclosedSSEEvent && !clientDisconnected && !clientOutputStarted && refusalDetector.IsSilentRefusal() {
		return nil, newOpenAISilentRefusalFailoverError(c, account, requestID)
	}

	if !clientAborted && (terminal.IsTruncated() || (!terminal.sawDone && (unclosedSSEEvent || scanErr != nil))) {
		cause := scanErr
		if cause == nil {
			cause = ErrOpenAIUpstreamStreamTruncated
		}
		accountID := int64(0)
		if account != nil {
			accountID = account.ID
		}
		logger.L().Warn("openai chat_completions raw: upstream stream truncated before terminal chunk",
			zap.Error(cause),
			zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
			zap.Int64("account_id", accountID),
			zap.String("upstream_model", upstreamModel),
			zap.Bool("saw_sse_data", terminal.sawDataLine),
			zap.Bool("saw_non_sse_content", terminal.sawNonSSEContent),
			zap.Bool("unclosed_sse_event", unclosedSSEEvent),
			zap.Bool("client_output_started", clientOutputStarted),
		)
		if !clientOutputStarted {
			return nil, newOpenAIRawStreamTruncatedFailoverError(c, account, requestID, cause)
		}
		classifiedErr := newOpenAIUpstreamStreamReadError(cause)
		recordOpenAIRawStreamTruncation(c, account, requestID, cause, "http_error")
		if c != nil {
			if code, message, ok := OpenAIUpstreamStreamReadErrorDetails(classifiedErr); ok {
				MarkOpsStreamFailure(c, "upstream_error", code, message, http.StatusBadGateway)
			}
		}
		return resultWithUsage(), classifiedErr
	}

	if scanErr == nil && !clientDisconnected && !clientOutputStarted {
		if len(pendingLines) > 0 {
			writeStreamHeaders()
			for _, pending := range pendingLines {
				if _, werr := c.Writer.WriteString(pending + "\n"); werr != nil {
					clientDisconnected = true
					logger.L().Debug("openai chat_completions raw: client disconnected during final flush",
						zap.Error(werr),
						zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
					)
					break
				}
			}
			if !clientDisconnected {
				c.Writer.Flush()
				clientOutputStarted = true
			}
		}
	}

	return resultWithUsage(), nil
}

type openAIRawStreamMode uint8

const (
	openAIRawStreamModeUndecided openAIRawStreamMode = iota
	openAIRawStreamModeSSE
	openAIRawStreamModeBareJSON
)

func isOpenAIRawSSEFieldLine(line string) bool {
	if _, ok := extractOpenAISSEDataLine(line); ok {
		return true
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, ":") {
		return true
	}
	lower := strings.ToLower(trimmed)
	return strings.HasPrefix(lower, "event:") ||
		strings.HasPrefix(lower, "id:") ||
		strings.HasPrefix(lower, "retry:")
}

func isOpenAIRawSSEContentType(contentType string) bool {
	mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	return mediaType == "text/event-stream"
}

func isOpenAIRawValidJSONPayload(lines []string) bool {
	joined := strings.Join(lines, "\n")
	trimmed := strings.Trim(joined, " \t\r\n")
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] != '{' && trimmed[0] != '[' {
		return false
	}
	return json.Valid([]byte(joined))
}

// ensureOpenAIChatStreamUsage 确保 raw Chat Completions 流式请求会让上游返回 usage。
// usage 也会继续向下游透传，支持级联代理和下游计费系统。
func ensureOpenAIChatStreamUsage(body []byte) ([]byte, error) {
	updated, err := sjson.SetBytes(body, "stream_options.include_usage", true)
	if err != nil {
		return body, err
	}
	return updated, nil
}

func isOpenAIChatUsageOnlyStreamChunk(payload string) bool {
	if strings.TrimSpace(payload) == "" {
		return false
	}
	if !gjson.Get(payload, "usage").Exists() {
		return false
	}
	choices := gjson.Get(payload, "choices")
	return choices.Exists() && choices.IsArray() && len(choices.Array()) == 0
}

// extractCCStreamUsage 从单个 CC 流式 chunk 的 payload 中提取 usage 字段。
// CC 协议中 usage 仅出现在末尾 chunk（且仅当 include_usage 生效时），
// 但上游可能在多个 chunk 中重复——总是用最新值。
func extractCCStreamUsage(payload string) *OpenAIUsage {
	usageResult := gjson.Get(payload, "usage")
	if !usageResult.Exists() || !usageResult.IsObject() {
		return nil
	}
	input := usageResult.Get("prompt_tokens").Int()
	output := usageResult.Get("completion_tokens").Int()
	output = xai.IncludeIndependentReasoningTokens(input, output, usageResult.Get("total_tokens").Int(), usageResult.Get("completion_tokens_details.reasoning_tokens").Int())
	u := OpenAIUsage{
		InputTokens:          int(input),
		OutputTokens:         int(output),
		CacheReadInputTokens: int(usageResult.Get("prompt_tokens_details.cached_tokens").Int()),
		// Raw Chat Completions can report image input tokens in the details.
		ImageInputTokens: max(int(usageResult.Get("prompt_tokens_details.image_tokens").Int()), 0),
	}
	return &u
}

// bufferRawChatCompletions 透传上游 CC 非流式 JSON 响应。
func (s *OpenAIGatewayService) bufferRawChatCompletions(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	reasoningEffort *string,
	serviceTier *string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		if !errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
			writeChatCompletionsError(c, http.StatusBadGateway, "api_error", "Failed to read upstream response")
		}
		return nil, fmt.Errorf("read upstream body: %w", err)
	}

	var ccResp apicompat.ChatCompletionsResponse
	var usage OpenAIUsage
	requireUsage := requiresBillableGrokChatUsage(account, originalModel, billingModel, upstreamModel, gjson.GetBytes(respBody, "model").String(), channelRequestedModelFromGin(c))
	if err := json.Unmarshal(respBody, &ccResp); err == nil {
		if !requireUsage && isOpenAIChatCompletionsSilentRefusal(&ccResp) {
			return nil, newOpenAISilentRefusalFailoverError(c, account, requestID)
		}
		if ccResp.Usage != nil {
			usage = openAIUsageFromChatUsage(ccResp.Usage)
			// ChatTokenDetails intentionally mirrors OpenAI's standard fields and
			// does not include the extended image_tokens field; parse it directly.
			usage.ImageInputTokens = max(int(gjson.GetBytes(respBody, "usage.prompt_tokens_details.image_tokens").Int()), 0)
		}
	}

	if requireUsage && !gjson.GetBytes(respBody, "error").IsObject() {
		if ccResp.Usage != nil {
			usage.CacheCreationInputTokens = int(gjson.GetBytes(respBody, "usage.cache_creation_input_tokens").Int())
		}
		if !hasBillableGrokChatUsage(usage) {
			return nil, newGrokMissingUsageFailoverError(c, account, firstNonEmpty(requestID, resp.Header.Get("xai-request-id")))
		}
	}
	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		c.Writer.Header().Set("Content-Type", ct)
	} else {
		c.Writer.Header().Set("Content-Type", "application/json")
	}
	// V06-T16：审计观测与是否发生模型映射无关。
	observeOpenAIResponseBody(c, respBody)
	clientBody := s.replaceModelInResponseBody(respBody, upstreamModel, originalModel)
	if len(clientBody) != len(respBody) {
		c.Writer.Header().Del("Content-Length")
	}
	c.Writer.WriteHeader(http.StatusOK)
	_, _ = c.Writer.Write(clientBody)

	var tierObserver openAIResponseServiceTierObserver
	tierObserver.ObservePayload(respBody, gjson.GetBytes(respBody, "type").String())
	return &OpenAIForwardResult{
		RequestID:                   requestID,
		Usage:                       usage,
		Model:                       originalModel,
		BillingModel:                billingModel,
		UpstreamModel:               upstreamModel,
		UpstreamResponseModel:       ObservedUpstreamResponseModel(c),
		UpstreamResponseServiceTier: tierObserver.ServiceTier(),
		ReasoningEffort:             reasoningEffort,
		ServiceTier:                 serviceTier,
		Stream:                      false,
		Duration:                    time.Since(startTime),
		UpstreamBillingPayload:      append([]byte(nil), respBody...),
	}, nil
}

// buildOpenAIChatCompletionsURL 拼接上游 Chat Completions 端点 URL。
//
//   - base 已是 /chat/completions：原样返回
//   - base 以 /v1 结尾：追加 /chat/completions
//   - base 以其他版本段结尾（如 /v4）：追加 /chat/completions
//   - 其他情况：追加 /v1/chat/completions
//
// 与 buildOpenAIResponsesURL 是姐妹函数。
func buildOpenAIChatCompletionsURL(base string) string {
	return buildOpenAIEndpointURL(base, "/v1/chat/completions")
}
