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
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// ForwardAsResponses accepts an OpenAI Responses API request body, converts it
// to Anthropic Messages format, forwards to the Anthropic upstream, and converts
// the response back to Responses format. This enables OpenAI Responses API
// clients to access Anthropic models through Anthropic platform groups.
//
// The method follows the same pattern as OpenAIGatewayService.ForwardAsAnthropic
// but in reverse direction: Responses → Anthropic upstream → Responses.
func (s *GatewayService) ForwardAsResponses(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	parsed *ParsedRequest,
) (*ForwardResult, error) {
	beginUpstreamResponseModelObservation(c) // V03-R11：每次转发尝试重置上游响应模型观测（本路径未接观测时保持为空，避免沿用上次尝试的值）
	startTime := time.Now()

	// 1. Lower Codex client-side tools to function tools understood by Anthropic.
	adaptedBody, clientToolMapping, err := adaptResponsesClientToolsForAnthropic(body)
	if err != nil {
		return nil, fmt.Errorf("adapt responses client tools: %w", err)
	}

	// 2. Parse Responses request
	var responsesReq apicompat.ResponsesRequest
	if err := json.Unmarshal(adaptedBody, &responsesReq); err != nil {
		return nil, fmt.Errorf("parse responses request: %w", err)
	}
	originalModel := responsesReq.Model
	clientStream := responsesReq.Stream

	// 3. Convert Responses → Anthropic
	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(&responsesReq)
	if err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request", err.Error())
		return nil, fmt.Errorf("convert responses to anthropic: %w", err)
	}

	// 3. Force upstream streaming (Anthropic works best with streaming)
	anthropicReq.Stream = true
	reqStream := true

	// 4. Model mapping
	mappedModel := originalModel
	if account.Type == AccountTypeAPIKey || account.Type == AccountTypeServiceAccount {
		mappedModel = account.GetMappedModel(originalModel)
	}
	if mappedModel == originalModel && account.Platform == PlatformAnthropic && account.Type == AccountTypeServiceAccount {
		normalized := normalizeVertexAnthropicModelID(claude.NormalizeModelID(originalModel))
		if normalized != originalModel {
			mappedModel = normalized
		}
	} else if mappedModel == originalModel && account.Platform == PlatformAnthropic && account.Type != AccountTypeAPIKey {
		normalized := claude.NormalizeModelID(originalModel)
		if normalized != originalModel {
			mappedModel = normalized
		}
	}
	reasoningEffort := ExtractResponsesReasoningEffortFromBody(body, mappedModel, originalModel)
	anthropicReq.Model = mappedModel

	logger.L().Debug("gateway forward_as_responses: model mapping applied",
		zap.Int64("account_id", account.ID),
		zap.String("original_model", originalModel),
		zap.String("mapped_model", mappedModel),
		zap.Bool("client_stream", clientStream),
	)

	// 5. Marshal Anthropic request body
	anthropicBody, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}
	if sc := StreamContinuationFromContext(c); sc.Active() {
		anthropicBody = sc.BuildAnthropicContinuationBody(anthropicBody)
	}

	// 6. Apply Claude Code mimicry for OAuth accounts (non-Claude-Code endpoints).
	// OpenAI Responses 协议进来的请求永远不是 Claude Code 客户端，所以对 OAuth 账号
	// 必须完整执行 /v1/messages 主路径上的伪装链路（system 重写 + normalize + metadata 注入），
	// 否则会被 Anthropic 判为第三方应用并扣 extra usage。
	// 见 applyClaudeCodeOAuthMimicryToBody 的 godoc。
	isClaudeCode := false
	shouldMimicClaudeCode := account.IsOAuth() && !isClaudeCode

	if shouldMimicClaudeCode {
		anthropicBody = s.applyClaudeCodeOAuthMimicryToBody(ctx, c, account, anthropicBody, anthropicReq.System, mappedModel)
	}

	// 6.5 OpenAI 协议没有 cache_control 表达能力，转换层不写断点；
	// 对所有账号类型补断点，否则上游 prompt cache 恒为 0（#93）。
	if s.openAICompatPromptCacheEnabled(ctx) {
		anthropicBody = applyOpenAICompatPromptCacheBreakpoints(anthropicBody)
	}

	// 7. Enforce cache_control block limit
	anthropicBody = enforceCacheControlLimit(anthropicBody)

	// 8. Get access token
	token, tokenType, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}

	// 9. Get proxy URL
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	// 10–11. Rebuild each attempt with its own upstream context and the native
	// Messages same-account retry budget; pool retries remain handler-owned.
	var lastUpstreamURL string
	var buildRequestFailed bool
	upstreamStart := time.Now()
	resp, err := s.doAnthropicCompatUpstream(ctx, c, account, func() (*http.Response, error) {
		upstreamCtx, releaseUpstreamCtx := detachStreamUpstreamContext(ctx, reqStream)
		upstreamReq, buildErr := s.buildUpstreamRequest(upstreamCtx, c, account, anthropicBody, token, tokenType, mappedModel, reqStream, shouldMimicClaudeCode)
		releaseUpstreamCtx()
		if buildErr != nil {
			buildRequestFailed = true
			return nil, fmt.Errorf("build upstream request: %w", buildErr)
		}
		lastUpstreamURL = safeUpstreamURL(upstreamReq.URL.String())
		return s.httpUpstream.DoWithTLS(upstreamReq, proxyURL, account.ID, account.Concurrency, s.tlsFPProfileService.ResolveTLSProfile(account))
	})
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if buildRequestFailed {
			return nil, err
		}
		return nil, s.handleUpstreamTransportError(ctx, c, account, err, OpsUpstreamErrorEvent{
			UpstreamURL: lastUpstreamURL,
		})
	}
	defer func() { _ = resp.Body.Close() }()

	// Only configured pool retry statuses bypass service retries, as in /messages.
	if resp.StatusCode >= 400 && account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode) && !peekUserContentRejection(resp) {
		return nil, poolModeStatusFailover(resp, account)
	}

	// 12. Handle error response with failover
	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(respBody))

		upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
		upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)

		// 与原生 Messages 路径共用账号错误策略；即非默认 failover 状态码也执行一次。
		shouldDisable := false
		if s.rateLimitService != nil {
			shouldDisable = s.rateLimitService.HandleUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, mappedModel)
		}
		contentRejected := isUserContentRejectionBody(respBody)
		if shouldDisable || (s.shouldFailoverUpstreamError(ctx, resp.StatusCode) && !contentRejected) {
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
			return nil, &UpstreamFailoverError{
				StatusCode:             resp.StatusCode,
				ResponseBody:           respBody,
				RetryableOnSameAccount: false,
			}
		}

		if contentRejected && clientStream && c.Writer.Written() {
			if continuation := StreamContinuationFromContext(c); continuation.Active() {
				if !IsResponseCommitted(c) {
					continuation.WriteResponsesExhaustedFailure(c, "Upstream rejected the continuation")
					MarkResponseCommitted(c) // Also suppress fallback writes after cancellation.
				}
				return nil, fmt.Errorf("upstream error: %d %s", resp.StatusCode, upstreamMsg)
			}
		}

		// Native Messages uses 502 for a retry-exhausted, non-failover error.
		statusCode := mapUpstreamStatusCode(resp.StatusCode)
		if s.shouldRetryUpstreamError(account, resp.StatusCode) && !contentRejected {
			statusCode = http.StatusBadGateway
		}
		writeResponsesError(c, statusCode, "server_error", upstreamMsg)
		if contentRejected {
			MarkResponseCommitted(c)
		}
		return nil, fmt.Errorf("upstream error: %d %s", resp.StatusCode, upstreamMsg)
	}

	// 13. Handle normal response (convert Anthropic → Responses)
	var result *ForwardResult
	var handleErr error
	if clientStream {
		result, handleErr = s.handleResponsesStreamingResponse(resp, c, originalModel, mappedModel, reasoningEffort, startTime, clientToolMapping)
	} else {
		result, handleErr = s.handleResponsesBufferedStreamingResponse(resp, c, originalModel, mappedModel, reasoningEffort, startTime, clientToolMapping)
	}

	return result, handleErr
}

func adaptResponsesClientToolsForAnthropic(body []byte) ([]byte, apicompat.ResponsesClientToolMapping, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var requestBody map[string]any
	if err := decoder.Decode(&requestBody); err != nil {
		return body, apicompat.ResponsesClientToolMapping{}, err
	}
	additionalToolsChanged, err := liftResponsesAdditionalTools(requestBody)
	if err != nil {
		return body, apicompat.ResponsesClientToolMapping{}, err
	}

	mapping, changed, err := apicompat.AdaptResponsesClientTools(requestBody)
	if err != nil {
		return body, apicompat.ResponsesClientToolMapping{}, err
	}
	changed = changed || additionalToolsChanged
	if !changed {
		return body, mapping, nil
	}
	rebuilt, err := json.Marshal(requestBody)
	if err != nil {
		return body, apicompat.ResponsesClientToolMapping{}, err
	}
	return rebuilt, mapping, nil
}

func liftResponsesAdditionalTools(requestBody map[string]any) (bool, error) {
	input, ok := requestBody["input"].([]any)
	if !ok {
		return false, nil
	}

	tools, _ := requestBody["tools"].([]any)
	kept := make([]any, 0, len(input))
	changed := false
	for _, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok || strings.TrimSpace(fmt.Sprint(item["type"])) != "additional_tools" {
			kept = append(kept, raw)
			continue
		}
		additional, ok := item["tools"].([]any)
		if !ok {
			return false, fmt.Errorf("additional_tools.tools must be an array")
		}
		tools = append(tools, additional...)
		changed = true
	}
	if !changed {
		return false, nil
	}
	requestBody["tools"] = tools
	requestBody["input"] = kept
	return true, nil
}

// ExtractResponsesReasoningEffortFromBody reads Responses API reasoning.effort
// and normalizes it for usage logging.
func ExtractResponsesReasoningEffortFromBody(body []byte, modelCandidates ...string) *string {
	raw := strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String())
	if raw == "" {
		return nil
	}
	model := firstNonEmpty(modelCandidates...)
	if model == "" {
		model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	}
	normalized := normalizeOpenAIReasoningEffortForModel(raw, model)
	if normalized == "" {
		return nil
	}
	return &normalized
}

// mergeAnthropicUsage folds one Anthropic usage patch into dst. The presence
// rules live in apicompat.ReconcileAnthropicUsage, shared with the wire usage
// so billing and the client-visible usage agree.
func mergeAnthropicUsage(dst *ClaudeUsage, src apicompat.AnthropicUsage) {
	if dst == nil {
		return
	}
	merged := apicompat.ReconcileAnthropicUsage(apicompat.AnthropicUsage{
		InputTokens:              dst.InputTokens,
		OutputTokens:             dst.OutputTokens,
		CacheReadInputTokens:     dst.CacheReadInputTokens,
		CacheCreationInputTokens: dst.CacheCreationInputTokens,
	}, src)
	dst.InputTokens = merged.InputTokens
	dst.OutputTokens = merged.OutputTokens
	dst.CacheReadInputTokens = merged.CacheReadInputTokens
	dst.CacheCreationInputTokens = merged.CacheCreationInputTokens
}

// mergeAnthropicUsageLegacy is the pre-alias merge. It only takes positive
// Anthropic fields and ignores OpenAI-style aliases. Antigravity keeps it so
// that its usage accounting does not change with the shared merger.
func mergeAnthropicUsageLegacy(dst *ClaudeUsage, src apicompat.AnthropicUsage) {
	if dst == nil {
		return
	}
	if src.InputTokens > 0 {
		dst.InputTokens = src.InputTokens
	}
	if src.OutputTokens > 0 {
		dst.OutputTokens = src.OutputTokens
	}
	if src.CacheReadInputTokens > 0 {
		dst.CacheReadInputTokens = src.CacheReadInputTokens
	}
	if src.CacheCreationInputTokens > 0 {
		dst.CacheCreationInputTokens = src.CacheCreationInputTokens
	}
}

// handleResponsesBufferedStreamingResponse reads all Anthropic SSE events from
// the upstream streaming response, assembles them into a complete Anthropic
// response, converts to Responses API JSON format, and writes it to the client.
func (s *GatewayService) handleResponsesBufferedStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	mappedModel string,
	reasoningEffort *string,
	startTime time.Time,
	clientToolMapping apicompat.ResponsesClientToolMapping,
) (*ForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	rawScanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	rawScanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	rawScanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, scanSSELinesPreservingEndings))
	scanner := newAnthropicNativeLinePump(rawScanner, resp.Body, s.anthropicNativeStreamInterval(), s.cfg)
	defer scanner.stop()

	// Accumulate the final Anthropic response from streaming events
	var finalResp *apicompat.AnthropicResponse
	var usage ClaudeUsage
	toolInputs := make(bufferedAnthropicToolInputs)
	streamStatus := &anthropicCompatStream{pump: scanner, body: resp.Body, maxLineSize: maxLineSize}
	var frameAcc anthropicSSEFrameAccumulator
	defer frameAcc.reset()

	handleBufferedFrame := func(eventType, payload string) bool {
		var event apicompat.AnthropicStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			logger.L().Warn("forward_as_responses buffered: failed to parse event",
				zap.Error(err),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				zap.String("event_type", eventType),
			)
			return false
		}
		if event.Type == "" {
			event.Type = eventType
		}

		streamStatus.observe(&event, payload)
		if streamStatus.upstreamErrType != "" {
			return true
		}

		// message_start carries the initial response structure
		if event.Type == "message_start" && event.Message != nil {
			finalResp = event.Message
			clear(toolInputs)
			mergeAnthropicUsage(&usage, event.Message.Usage)
		}

		// message_delta carries final usage and stop_reason
		if event.Type == "message_delta" {
			if event.Usage != nil {
				mergeAnthropicUsage(&usage, *event.Usage)
			}
			if event.Delta != nil && event.Delta.StopReason != "" && finalResp != nil {
				finalResp.StopReason = apicompat.AnthropicStopReasonPtr(event.Delta.StopReason)
			}
		}

		// Accumulate content blocks
		if event.Type == "content_block_start" && event.ContentBlock != nil && finalResp != nil {
			finalResp.Content = append(finalResp.Content, *event.ContentBlock)
		}
		if event.Type == "content_block_delta" && event.Delta != nil && finalResp != nil && event.Index != nil {
			idx := *event.Index
			if idx >= 0 && idx < len(finalResp.Content) {
				switch event.Delta.Type {
				case "text_delta":
					finalResp.Content[idx].Text += event.Delta.Text
				case "thinking_delta":
					finalResp.Content[idx].Thinking += event.Delta.Thinking
				case "input_json_delta":
					toolInputs.add(idx, &finalResp.Content[idx].Input, event.Delta.PartialJSON)
				}
			}
		}
		return false
	}

	for scanner.Scan() {
		eventType, payload, ready := frameAcc.addLine(scanner.Text())
		if !ready {
			continue
		}
		if handleBufferedFrame(eventType, payload) {
			break
		}
	}

	if err := scanner.Err(); err != nil {
		frameAcc.reset()
		if errors.Is(err, ErrAnthropicNativeStreamIdle) {
			wasWritten := c.Writer.Written()
			writeResponsesError(c, http.StatusBadGateway, "server_error", "Upstream stream data interval timeout")
			if !wasWritten {
				MarkResponseCommitted(c)
			}
			// Observed usage is billable even though the buffered response failed.
			// Without observed tokens, return nil so no zero-usage record is created.
			if !usage.hasObservedTokens() {
				return nil, err
			}
			return &ForwardResult{
				RequestID:       requestID,
				Usage:           usage,
				Model:           originalModel,
				UpstreamModel:   mappedModel,
				ReasoningEffort: reasoningEffort,
				Stream:          false,
				Duration:        time.Since(startTime),
			}, err
		}
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			logger.L().Warn("forward_as_responses buffered: read error",
				zap.Error(err),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
			)
		}
	} else if streamStatus.upstreamErrType == "" {
		if eventType, payload, ok := frameAcc.flushOnCleanEOF(); ok {
			handleBufferedFrame(eventType, payload)
		}
	}

	streamStatus.readErr = scanner.Err()
	if streamStatus.readErr == nil {
		streamStatus.readErr = io.EOF
	}
	if failure := streamStatus.failure(); failure != nil {
		_ = resp.Body.Close()
		wasWritten := c.Writer.Written()
		writeResponsesError(c, http.StatusBadGateway, "server_error", failure.message)
		if !wasWritten {
			MarkResponseCommitted(c)
		}
		if !usage.hasObservedTokens() {
			return nil, failure.err
		}
		return &ForwardResult{
			RequestID:       requestID,
			UpstreamHeaders: resp.Header,
			Usage:           usage,
			Model:           originalModel,
			UpstreamModel:   mappedModel,
			ReasoningEffort: reasoningEffort,
			Stream:          false,
			Duration:        time.Since(startTime),
		}, failure.err
	}

	if finalResp == nil {
		wasWritten := c.Writer.Written()
		writeResponsesError(c, http.StatusBadGateway, "server_error", "Upstream stream ended without a response")
		if !wasWritten {
			MarkResponseCommitted(c)
		}
		return nil, fmt.Errorf("upstream stream ended without response")
	}

	// Use the reconciled buckets even for cache-only or authoritative zero usage.
	finalResp.Usage = apicompat.AnthropicUsage{
		InputTokens:              usage.InputTokens,
		OutputTokens:             usage.OutputTokens,
		CacheCreationInputTokens: usage.CacheCreationInputTokens,
		CacheReadInputTokens:     usage.CacheReadInputTokens,
	}

	// Convert to Responses format
	responsesResp := apicompat.AnthropicToResponsesResponseAliased(finalResp, true)
	responsesResp.Model = originalModel // Use original model name

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	if respBytes, err := json.Marshal(responsesResp); err == nil {
		respBytes = reverseToolNamesIfPresent(c, respBytes)
		respBytes, _, err = apicompat.RestoreResponsesClientToolPayload(respBytes, clientToolMapping)
		if err != nil {
			return nil, fmt.Errorf("restore responses client tools: %w", err)
		}
		c.Data(http.StatusOK, "application/json; charset=utf-8", respBytes)
	} else {
		c.JSON(http.StatusOK, responsesResp)
	}

	return &ForwardResult{
		RequestID:       requestID,
		Usage:           usage,
		Model:           originalModel,
		UpstreamModel:   mappedModel,
		ReasoningEffort: reasoningEffort,
		Stream:          false,
		Duration:        time.Since(startTime),
	}, nil
}

// handleResponsesStreamingResponse reads Anthropic SSE events from upstream,
// converts each to Responses SSE events, and writes them to the client.
func (s *GatewayService) handleResponsesStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	mappedModel string,
	reasoningEffort *string,
	startTime time.Time,
	clientToolMapping apicompat.ResponsesClientToolMapping,
) (*ForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)

	state := apicompat.NewAnthropicEventToResponsesState()
	state.AliasUsage = true
	state.Model = originalModel
	clientToolRestorer := apicompat.NewResponsesClientToolStreamRestorer(clientToolMapping)
	var usage ClaudeUsage
	var firstTokenMs *int
	firstChunk := true
	writerSizeBeforeStream := c.Writer.Size()
	streamCont := StreamContinuationFromContext(c)
	streamCont.BeginAttempt()

	stream := newAnthropicCompatStream(s.cfg, c, resp, "forward_as_responses", requestID)
	defer stream.stop()

	resultWithUsage := func() *ForwardResult {
		return &ForwardResult{
			RequestID:        requestID,
			UpstreamHeaders:  resp.Header,
			Usage:            usage,
			Model:            originalModel,
			UpstreamModel:    mappedModel,
			ReasoningEffort:  reasoningEffort,
			Stream:           true,
			Duration:         time.Since(startTime),
			FirstTokenMs:     firstTokenMs,
			ClientDisconnect: stream.clientDisconnected,
		}
	}

	writeEvent := func(evt apicompat.ResponsesStreamEvent) bool {
		payload, err := json.Marshal(evt)
		if err != nil {
			logger.L().Warn("forward_as_responses stream: failed to marshal event",
				zap.Error(err),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
			)
			return true
		}
		payload = reverseToolNamesIfPresent(c, payload)
		payloads, _, err := clientToolRestorer.RestoreEvent(payload)
		if err != nil {
			logger.L().Warn("forward_as_responses stream: failed to restore client tools",
				zap.Error(err),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
			)
			return true
		}
		for _, restored := range payloads {
			eventType := gjson.GetBytes(restored, "type").String()
			if streamCont != nil {
				startsOutput := eventType != "response.created" && eventType != "response.in_progress"
				rewritten, keep := streamCont.RewriteResponsesData(string(restored), startsOutput)
				if !keep {
					continue
				}
				restored = []byte(rewritten)
			}
			if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", eventType, restored); err != nil {
				stream.markClientDisconnected()
				return false
			}
		}
		return true
	}

	// processEvent handles a single parsed Anthropic SSE event.
	processEvent := func(event *apicompat.AnthropicStreamEvent) {
		if firstChunk {
			firstChunk = false
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}

		// Extract usage from message_delta
		if event.Type == "message_delta" && event.Usage != nil {
			mergeAnthropicUsage(&usage, *event.Usage)
		}
		// Also capture usage from message_start
		if event.Type == "message_start" && event.Message != nil {
			mergeAnthropicUsage(&usage, event.Message.Usage)
		}
		if stream.clientDisconnected {
			return
		}

		// Convert to Responses events
		events := apicompat.AnthropicEventToResponsesEvents(event, state)
		for _, evt := range events {
			if !writeEvent(evt) {
				return
			}
		}
		if len(events) > 0 {
			c.Writer.Flush()
		}
	}

	finalizeStream := func() (*ForwardResult, error) {
		if failure := stream.failure(); failure != nil {
			if failure.canRetryBeforeOutput() {
				if failover := anthropicCompatPreFrameFailover(c, stream, &usage, "Upstream stream ended before output"); failover != nil {
					return nil, failover
				}
			}
			return finishAnthropicCompatStreamFailure(c, writerSizeBeforeStream, failure, resultWithUsage(), func() {
				writeAnthropicCompatResponsesStreamFailure(c, state, clientToolRestorer, streamCont, failure)
			})
		}
		if stream.clientDisconnected {
			return resultWithUsage(), nil
		}
		if finalEvents := apicompat.FinalizeAnthropicResponsesStream(state); len(finalEvents) > 0 {
			for _, evt := range finalEvents {
				if !writeEvent(evt) {
					return resultWithUsage(), nil
				}
			}
			c.Writer.Flush()
		}
		return resultWithUsage(), nil
	}

	// Read Anthropic SSE events
	interruptForContinuation := func(message string) *UpstreamFailoverError {
		if streamCont == nil || stream.clientDisconnected || !streamCont.Active() || !streamCont.Recoverable() {
			return nil
		}
		foErr := streamCont.NewStreamInterruptedFailover(message)
		attachObservedClaudeUsage(foErr, &usage, originalModel, mappedModel)
		return foErr
	}
	sawMessageStop := false
	var frameAcc anthropicSSEFrameAccumulator
	defer frameAcc.reset()
	handleStreamFrame := func(eventType, payload string) (bool, *ForwardResult, error) {
		var event apicompat.AnthropicStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			logger.L().Warn("forward_as_responses stream: failed to parse event",
				zap.Error(err),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(requestID)),
				zap.String("event_type", eventType),
			)
			return false, nil, nil
		}
		if event.Type == "" {
			event.Type = eventType
		}
		if event.Type == "content_block_delta" && event.Index != nil && *event.Index < 0 {
			return false, nil, nil
		}
		if eventType == "error" || event.Type == "error" {
			if !state.CompletedSent && streamCont.Active() && s.shouldFailoverUpstreamError(c.Request.Context(), http.StatusBadGateway) {
				if continuationErr := interruptForContinuation("upstream sent error event mid-stream"); continuationErr != nil {
					return true, nil, continuationErr
				}
			}
			if !c.Writer.Written() {
				return true, nil, &UpstreamFailoverError{
					StatusCode:   http.StatusBadGateway,
					ResponseBody: []byte(payload),
				}
			}
			// Ordinary failover cannot recover a committed stream. Emit its own
			// terminal failure rather than leaving the client at EOF. A stop_reason
			// patch alone has not sent a Responses terminal event.
			event.Type = "error"
			stream.observe(&event, payload)
			failure := stream.explicitErrorFailure()
			if !stream.clientDisconnected && !state.CompletedSent {
				writeAnthropicCompatResponsesStreamFailure(c, state, clientToolRestorer, streamCont, failure)
			} else {
				MarkResponseCommitted(c) // do not append another terminal or write on a closed stream
			}
			return true, nil, failure.err // an explicit event:error is not billable EOF
		}
		if event.Type == "message_stop" {
			sawMessageStop = true
		}

		stream.observe(&event, payload)
		if stream.upstreamErrType != "" {
			return true, nil, nil
		}
		processEvent(&event)
		return false, nil, nil
	}

	for {
		line, ok := stream.nextLine()
		if !ok {
			break
		}
		eventType, payload, ready := frameAcc.addLine(line)
		if !ready {
			continue
		}
		stopLoop, res, err := handleStreamFrame(eventType, payload)
		if err != nil {
			return res, err
		}
		if stopLoop {
			break
		}
	}
	if stream.upstreamErrType == "" {
		if errors.Is(stream.readErr, io.EOF) {
			if eventType, payload, ok := frameAcc.flushOnCleanEOF(); ok {
				_, res, err := handleStreamFrame(eventType, payload)
				if err != nil {
					return res, err
				}
			}
		} else if eventType, payload, ok := frameAcc.flushNonTerminalOnReadError(stream.readErr); ok {
			_, res, err := handleStreamFrame(eventType, payload)
			if err != nil {
				return res, err
			}
		}
	} else {
		frameAcc.reset()
	}

	if !sawMessageStop {
		message := "upstream stream ended without message_stop"
		if err := stream.readErr; err != nil && !errors.Is(err, io.EOF) {
			message = "upstream stream disconnected: " + sanitizeStreamError(err)
		}
		if foErr := interruptForContinuation(message); foErr != nil {
			return nil, foErr
		}
	}
	if stream.emptyUpstreamEOF() {
		// Only heartbeats or nothing arrived before EOF: no response.completed success and no billing.
		if failover := anthropicCompatPreFrameFailover(c, stream, &usage, "Upstream stream ended without events"); failover != nil {
			return nil, failover
		}
		if !c.Writer.Written() {
			commitUncommittedAnthropicCompatIdle(c, func() {
				writeResponsesError(c, http.StatusBadGateway, "server_error", "Upstream stream ended without events")
			})
		} else {
			writeAnthropicCompatResponsesStreamFailure(c, state, clientToolRestorer, nil, newAnthropicCompatEmptyStreamFailure())
		}
		return nil, errAnthropicCompatEmptyStream
	}
	if errors.Is(stream.readErr, ErrAnthropicNativeStreamIdle) {
		if failover := anthropicCompatPreFrameFailover(c, stream, &usage, "Upstream stream data interval timeout"); failover != nil {
			return nil, failover
		}
		if !c.Writer.Written() && !stream.clientDisconnected {
			// Nothing reached the client yet: commit one JSON 502 instead of an empty 200.
			commitUncommittedAnthropicCompatIdle(c, func() {
				writeResponsesError(c, http.StatusBadGateway, "server_error", "Upstream stream data interval timeout")
			})
			if !usage.hasObservedTokens() {
				return nil, stream.readErr
			}
		} else if !stream.clientDisconnected {
			// R73: the 200 SSE is already committed and the client is still online, so the
			// idle must end with one response.failed that reuses the stream's response id
			// and sequence. stream.failure() returns nil after a legitimate terminal.
			if failure := stream.failure(); failure != nil {
				writeAnthropicCompatResponsesStreamFailure(c, state, clientToolRestorer, streamCont, failure)
			}
		}
		return resultWithUsage(), stream.readErr
	}
	return finalizeStream()
}

// bufferedAnthropicToolInputs tracks which content blocks have started
// receiving streamed tool input instead of using the input from block start.
type bufferedAnthropicToolInputs map[int]struct{}

func (inputs bufferedAnthropicToolInputs) add(index int, input *json.RawMessage, fragment string) {
	if fragment == "" {
		return
	}
	if _, started := inputs[index]; !started {
		// As in the streaming converter, the first non-empty delta replaces
		// the initial input (normally {}). Without any such delta, keep it.
		*input = nil
		inputs[index] = struct{}{}
	}
	*input = append(*input, fragment...)
}

// writeResponsesError writes an error response in OpenAI Responses API format.
// When SSE admission heartbeats were already flushed (without a semantic
// response), it emits one protocol-compliant response.failed SSE frame instead
// of appending bare JSON onto the event stream.
func writeResponsesError(c *gin.Context, statusCode int, code, message string) {
	if c == nil || c.Writer == nil || IsResponseCommitted(c) {
		return
	}
	if GatewayStreamHasOnlyHeartbeats(c) {
		MarkOpsStreamError(c, code, message, statusCode)
		writeResponsesHeartbeatSSEFailed(c, code, message)
		return
	}
	if c.Writer.Written() && isSSEContentTypeHeader(c.Writer.Header().Get("Content-Type")) {
		if continuation := StreamContinuationFromContext(c); continuation != nil && continuation.Active() {
			continuation.WriteResponsesExhaustedFailure(c, message)
			return
		}
		MarkOpsStreamError(c, code, message, statusCode)
		writeResponsesHeartbeatSSEFailed(c, code, message)
		return
	}
	MarkResponseCommitted(c)
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"code":    code,
			"message": message,
		},
	})
}

func isSSEContentTypeHeader(contentType string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(contentType)), "text/event-stream")
}

func writeResponsesHeartbeatSSEFailed(c *gin.Context, code, message string) {
	if c == nil || c.Writer == nil || ResponsesTerminalEventWritten(c) || IsResponseCommitted(c) {
		return
	}
	errorCode := mapCompactResponsesErrorCode(code, "")
	payload, err := json.Marshal(map[string]any{
		"type":            "response.failed",
		"sequence_number": 0,
		"response": map[string]any{
			"id":         "resp_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
			"object":     "response",
			"created_at": time.Now().Unix(),
			"status":     "failed",
			"output":     []any{},
			"error": map[string]any{
				"code":    errorCode,
				"message": message,
			},
		},
	})
	if err != nil {
		return
	}
	_, _ = c.Writer.Write([]byte("event: response.failed\ndata: "))
	_, _ = c.Writer.Write(payload)
	_, _ = c.Writer.Write([]byte("\n\n"))
	c.Writer.Flush()
	c.Set(openAIResponsesTerminalWrittenKey, true)
	MarkResponseCommitted(c)
}

// mapUpstreamStatusCode maps upstream HTTP status codes to appropriate client-facing codes.
func mapUpstreamStatusCode(code int) int {
	if code >= 500 {
		return http.StatusBadGateway
	}
	return code
}
