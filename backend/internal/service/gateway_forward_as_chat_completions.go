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
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// ForwardAsChatCompletions accepts an OpenAI Chat Completions API request body,
// converts it to Anthropic Messages format (chained via Responses format),
// forwards to the Anthropic upstream, and converts the response back to Chat
// Completions format. This enables Chat Completions clients to access Anthropic
// models through Anthropic platform groups.
func (s *GatewayService) ForwardAsChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	parsed *ParsedRequest,
) (*ForwardResult, error) {
	beginUpstreamResponseModelObservation(c) // V03-R11：每次转发尝试重置上游响应模型观测（本路径未接观测时保持为空，避免沿用上次尝试的值）
	startTime := time.Now()

	// 1. Parse Chat Completions request
	var ccReq apicompat.ChatCompletionsRequest
	if err := json.Unmarshal(body, &ccReq); err != nil {
		return nil, fmt.Errorf("parse chat completions request: %w", err)
	}
	originalModel := ccReq.Model
	clientStream := ccReq.Stream
	includeUsage := ccReq.StreamOptions != nil && ccReq.StreamOptions.IncludeUsage

	// 2. Convert CC → Responses → Anthropic (chained conversion)
	responsesReq, err := chatCompletionsToResponses(s.cfg, &ccReq)
	if err != nil {
		return nil, fmt.Errorf("convert chat completions to responses: %w", err)
	}

	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(responsesReq)
	if err != nil {
		return nil, fmt.Errorf("convert responses to anthropic: %w", err)
	}

	// 3. Force upstream streaming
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
	anthropicReq.Model = mappedModel

	logger.L().Debug("gateway forward_as_chat_completions: model mapping applied",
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

	// 6. Apply Claude Code mimicry for OAuth accounts.
	// Chat Completions 协议进来的请求永远不是 Claude Code 客户端，所以对 OAuth 账号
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
		if shouldDisable || (s.shouldFailoverUpstreamError(ctx, resp.StatusCode) && !isUserContentRejectionBody(respBody)) {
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

		statusCode := mapUpstreamStatusCode(resp.StatusCode)
		if s.shouldRetryUpstreamError(account, resp.StatusCode) && !isUserContentRejectionBody(respBody) {
			statusCode = http.StatusBadGateway
		}
		writeGatewayCCError(c, statusCode, "server_error", upstreamMsg)
		return nil, fmt.Errorf("upstream error: %d %s", resp.StatusCode, upstreamMsg)
	}

	// 13. Extract reasoning effort from CC request body
	reasoningEffort := extractCCReasoningEffortFromBody(body, mappedModel, originalModel)

	// 14. Handle normal response
	// Read Anthropic SSE → convert to Responses events → convert to CC format
	var result *ForwardResult
	var handleErr error
	if clientStream {
		result, handleErr = s.handleCCStreamingFromAnthropic(resp, c, originalModel, mappedModel, reasoningEffort, startTime, includeUsage)
	} else {
		result, handleErr = s.handleCCBufferedFromAnthropic(resp, c, originalModel, mappedModel, reasoningEffort, startTime)
	}

	return result, handleErr
}

// extractCCReasoningEffortFromBody reads reasoning effort from a Chat Completions
// request body. It checks both nested (reasoning.effort) and flat (reasoning_effort)
// formats used by OpenAI-compatible clients.
func extractCCReasoningEffortFromBody(body []byte, modelCandidates ...string) *string {
	raw := strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String())
	if raw == "" {
		raw = strings.TrimSpace(gjson.GetBytes(body, "reasoning_effort").String())
	}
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

// handleCCBufferedFromAnthropic reads Anthropic SSE events, assembles the full
// response, then converts Anthropic → Responses → Chat Completions.
func (s *GatewayService) handleCCBufferedFromAnthropic(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	mappedModel string,
	reasoningEffort *string,
	startTime time.Time,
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

	var finalResp *apicompat.AnthropicResponse
	var usage ClaudeUsage
	toolInputs := make(bufferedAnthropicToolInputs)
	streamStatus := &anthropicCompatStream{pump: scanner, body: resp.Body, maxLineSize: maxLineSize}
	var frameAcc anthropicSSEFrameAccumulator
	defer frameAcc.reset()

	handleBufferedFrame := func(eventType, payload string) bool {
		var event apicompat.AnthropicStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return false
		}
		if event.Type == "" {
			event.Type = eventType
		}

		streamStatus.observe(&event, payload)
		if streamStatus.upstreamErrType != "" {
			return true
		}

		// message_start carries the initial response structure and cache usage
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
			// The JSON error is the whole response when nothing was written before it.
			// Commit it so the handler's SSE fallback cannot append an error event after it.
			wasWritten := c.Writer.Written()
			writeGatewayCCError(c, http.StatusBadGateway, "server_error", "Upstream stream data interval timeout")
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
			logger.L().Warn("forward_as_cc buffered: read error",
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
		writeGatewayCCError(c, http.StatusBadGateway, "server_error", failure.message)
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
		writeGatewayCCError(c, http.StatusBadGateway, "server_error", "Upstream stream ended without a response")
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

	// Chain: Anthropic → Responses → Chat Completions
	responsesResp := apicompat.AnthropicToResponsesResponseAliased(finalResp, true)
	ccResp := apicompat.ResponsesToChatCompletionsAliased(responsesResp, originalModel, true)

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	// Marshal then bytes-replace so tool name mapping is reversed at byte level
	// (parity with Parrot non-stream flow that marshals → restore → emit).
	if respBytes, err := json.Marshal(ccResp); err == nil {
		respBytes = reverseToolNamesIfPresent(c, respBytes)
		c.Data(http.StatusOK, "application/json; charset=utf-8", respBytes)
	} else {
		c.JSON(http.StatusOK, ccResp)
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

// handleCCStreamingFromAnthropic reads Anthropic SSE events, converts each
// to Responses events, then to Chat Completions chunks, and writes them.
func (s *GatewayService) handleCCStreamingFromAnthropic(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	mappedModel string,
	reasoningEffort *string,
	startTime time.Time,
	includeUsage bool,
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

	// Use Anthropic→Responses state machine, then convert Responses→CC
	anthState := apicompat.NewAnthropicEventToResponsesState()
	anthState.AliasUsage = true
	anthState.Model = originalModel
	ccState := apicompat.NewResponsesEventToChatState()
	ccState.Model = originalModel
	ccState.IncludeUsage = includeUsage
	ccState.AliasUsage = true

	var usage ClaudeUsage
	var firstTokenMs *int
	firstChunk := true
	writerSizeBeforeStream := c.Writer.Size()

	stream := newAnthropicCompatStream(s.cfg, c, resp, "forward_as_cc", requestID)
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

	writeChunk := func(chunk apicompat.ChatCompletionsChunk) bool {
		sse, err := apicompat.ChatChunkToSSE(chunk)
		if err != nil {
			return false
		}
		// Reverse tool name mapping: fake → real, per-chunk bytes.Replace.
		// c 可能持有请求侧注入的 ToolNameRewrite；无则仅做静态前缀还原。
		out := string(reverseToolNamesIfPresent(c, []byte(sse)))
		if _, err := fmt.Fprint(c.Writer, out); err != nil {
			return true // client disconnected
		}
		return false
	}

	processAnthropicEvent := func(event *apicompat.AnthropicStreamEvent) {
		if event == nil {
			return
		}
		if event.Type == "ping" {
			if stream.clientDisconnected {
				return
			}
			if _, err := fmt.Fprint(c.Writer, ": ping\n\n"); err != nil {
				stream.markClientDisconnected()
				return
			}
			c.Writer.Flush()
			return
		}
		if firstChunk {
			firstChunk = false
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}

		// Extract usage from message_delta
		if event.Type == "message_delta" && event.Usage != nil {
			mergeAnthropicUsage(&usage, *event.Usage)
		}
		// Also capture usage from message_start (carries cache fields)
		if event.Type == "message_start" && event.Message != nil {
			mergeAnthropicUsage(&usage, event.Message.Usage)
		}
		if stream.clientDisconnected {
			return
		}

		// Chain: Anthropic event → Responses events → CC chunks
		responsesEvents := apicompat.AnthropicEventToResponsesEvents(event, anthState)
		wroteChunk := false
		for _, resEvt := range responsesEvents {
			ccChunks := apicompat.ResponsesEventToChatChunks(&resEvt, ccState)
			for _, chunk := range ccChunks {
				if disconnected := writeChunk(chunk); disconnected {
					stream.markClientDisconnected()
					return
				}
				wroteChunk = true
			}
		}
		// Flush only after a chunk was written. Flush commits the 200 header, so a
		// usage-only event (no chunk) must leave the writer uncommitted for a pre-frame
		// failover or JSON 502, as the Responses path does.
		if wroteChunk {
			c.Writer.Flush()
		}
	}

	var frameAcc anthropicSSEFrameAccumulator
	defer frameAcc.reset()
	handleStreamFrame := func(eventType, payload string) bool {
		var event apicompat.AnthropicStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return false
		}
		if event.Type == "" {
			event.Type = eventType
		}

		// Forward received usage regardless of the client stream_options.
		// The intermediate Responses converter synthesizes usage even when absent.
		ccState.IncludeUsage = ccState.IncludeUsage || anthropicChatStreamHasUsage(&event, payload)

		stream.observe(&event, payload)
		if stream.upstreamErrType != "" {
			return true
		}
		processAnthropicEvent(&event)
		return false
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
		if handleStreamFrame(eventType, payload) {
			break
		}
	}
	if stream.upstreamErrType == "" {
		if errors.Is(stream.readErr, io.EOF) {
			if eventType, payload, ok := frameAcc.flushOnCleanEOF(); ok {
				handleStreamFrame(eventType, payload)
			}
		} else if eventType, payload, ok := frameAcc.flushNonTerminalOnReadError(stream.readErr); ok {
			handleStreamFrame(eventType, payload)
		}
	} else {
		frameAcc.reset()
	}

	if stream.emptyUpstreamEOF() {
		// Only heartbeats or nothing arrived before EOF: no [DONE] success and no billing.
		if failover := anthropicCompatPreFrameFailover(c, stream, &usage, "Upstream stream ended without events"); failover != nil {
			return nil, failover
		}
		if !c.Writer.Written() {
			commitUncommittedAnthropicCompatIdle(c, func() {
				writeGatewayCCError(c, http.StatusBadGateway, "server_error", "Upstream stream ended without events")
			})
		} else {
			// A forwarded ping already committed the 200 SSE response; end it with a Chat error frame.
			writeAnthropicCompatCCStreamFailure(c, newAnthropicCompatEmptyStreamFailure())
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
				writeGatewayCCError(c, http.StatusBadGateway, "server_error", "Upstream stream data interval timeout")
			})
			if !usage.hasObservedTokens() {
				return nil, stream.readErr
			}
		} else if !stream.clientDisconnected {
			// R73: the 200 SSE is already committed and the client is still online, so the
			// idle must end with one protocol error frame. stream.failure() returns nil
			// after a legitimate terminal, so no extra terminal is written then.
			if failure := stream.failure(); failure != nil {
				writeAnthropicCompatCCStreamFailure(c, failure)
			}
		}
		return resultWithUsage(), stream.readErr
	}
	if failure := stream.failure(); failure != nil {
		if failure.canRetryBeforeOutput() {
			if failover := anthropicCompatPreFrameFailover(c, stream, &usage, "Upstream stream ended before output"); failover != nil {
				return nil, failover
			}
		}
		return finishAnthropicCompatStreamFailure(c, writerSizeBeforeStream, failure, resultWithUsage(), func() {
			writeAnthropicCompatCCStreamFailure(c, failure)
		})
	}
	if stream.clientDisconnected {
		return resultWithUsage(), nil
	}

	// Finalize both state machines
	finalResEvents := apicompat.FinalizeAnthropicResponsesStream(anthState)
	for _, resEvt := range finalResEvents {
		ccChunks := apicompat.ResponsesEventToChatChunks(&resEvt, ccState)
		for _, chunk := range ccChunks {
			writeChunk(chunk) //nolint:errcheck
		}
	}
	finalCCChunks := apicompat.FinalizeResponsesChatStream(ccState)
	for _, chunk := range finalCCChunks {
		writeChunk(chunk) //nolint:errcheck
	}

	// Write [DONE] marker
	fmt.Fprint(c.Writer, "data: [DONE]\n\n") //nolint:errcheck
	c.Writer.Flush()

	return resultWithUsage(), nil
}

// writeGatewayCCError writes an error in OpenAI Chat Completions format for
// the Anthropic-upstream CC forwarding path. When SSE admission heartbeats were
// already flushed, it emits a single SSE error frame instead of bare JSON.
func writeGatewayCCError(c *gin.Context, statusCode int, errType, message string) {
	if c == nil || c.Writer == nil || IsResponseCommitted(c) {
		return
	}
	if GatewayStreamHasOnlyHeartbeats(c) || (c.Writer.Written() && isSSEContentTypeHeader(c.Writer.Header().Get("Content-Type"))) {
		MarkOpsStreamError(c, errType, message, statusCode)
		payload, err := json.Marshal(map[string]any{
			"error": map[string]string{
				"type":    errType,
				"message": message,
			},
		})
		if err == nil {
			_, _ = c.Writer.Write([]byte("event: error\ndata: "))
			_, _ = c.Writer.Write(payload)
			_, _ = c.Writer.Write([]byte("\n\n"))
			c.Writer.Flush()
		}
		MarkResponseCommitted(c)
		return
	}
	MarkResponseCommitted(c)
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}

func anthropicChatStreamHasUsage(event *apicompat.AnthropicStreamEvent, payload string) bool {
	if event == nil {
		return false
	}
	switch event.Type {
	case "message_start":
		return event.Message != nil && gjson.Get(payload, "message.usage").IsObject()
	case "message_delta":
		return event.Usage != nil
	default:
		return false
	}
}
