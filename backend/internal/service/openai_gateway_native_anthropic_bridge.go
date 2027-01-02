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
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const nativeAnthropicPreviousResponseIDMessage = "previous_response_id is not supported by this Anthropic compatibility route; send the complete conversation in input"

// anthropicUsageToOpenAIUsage 将 Anthropic 协议的 usage（input_tokens 已不含缓存读取
// 与缓存写入）转换为 OpenAIGatewayService.RecordUsage 约定的 OpenAIUsage 口径：
// RecordUsage 会计算 actualInputTokens = InputTokens - CacheReadInputTokens，
// 因此 InputTokens 必须为 non-cached input + cache_read，避免普通输入 token 被二次扣减。
func anthropicUsageToOpenAIUsage(u apicompat.AnthropicUsage) OpenAIUsage {
	reconciled := apicompat.ReconcileAnthropicUsage(apicompat.AnthropicUsage{}, u)
	input := max(reconciled.InputTokens, 0)
	cacheRead := max(reconciled.CacheReadInputTokens, 0)
	cacheCreation := max(reconciled.CacheCreationInputTokens, 0)
	output := max(reconciled.OutputTokens, 0)
	return OpenAIUsage{
		InputTokens:              input + cacheRead,
		OutputTokens:             output,
		CacheReadInputTokens:     cacheRead,
		CacheCreationInputTokens: cacheCreation,
	}
}

func writeNativeAnthropicResponsesSSEError(c *gin.Context, state *apicompat.AnthropicEventToResponsesState, errCode, errMsg string) {
	responseID := ""
	model := ""
	created := time.Now().Unix()
	seq := 0
	if state != nil {
		responseID = state.ResponseID
		model = state.Model
		if state.Created > 0 {
			created = state.Created
		}
		seq = state.SequenceNumber
		state.SequenceNumber++
	}
	if responseID == "" {
		responseID = "resp_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	if strings.TrimSpace(errCode) == "" {
		errCode = "server_error"
	}
	if strings.TrimSpace(errMsg) == "" {
		errMsg = "Upstream stream failed"
	}
	evt := apicompat.ResponsesStreamEvent{
		Type:           "response.failed",
		SequenceNumber: seq,
		Response: &apicompat.ResponsesResponse{
			ID:        responseID,
			Object:    "response",
			CreatedAt: created,
			Model:     model,
			Status:    "failed",
			Output:    []apicompat.ResponsesOutput{},
			Error:     &apicompat.ResponsesError{Code: errCode, Message: errMsg},
		},
	}
	payload, err := json.Marshal(evt)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(c.Writer, "event: response.failed\ndata: %s\n\n", payload)
	c.Writer.Flush()
	MarkResponseCommitted(c)
}

func writeNativeAnthropicChatSSEError(c *gin.Context, errType, errMsg string) {
	if strings.TrimSpace(errType) == "" {
		errType = "server_error"
	}
	if strings.TrimSpace(errMsg) == "" {
		errMsg = "Upstream stream failed"
	}
	payload, err := json.Marshal(map[string]any{
		"error": map[string]string{
			"type":    errType,
			"message": errMsg,
		},
	})
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(c.Writer, "data: %s\n\n", payload)
	c.Writer.Flush()
	MarkResponseCommitted(c)
}

// writeNativeAnthropicOpenAIErrorResponse 将原生 Anthropic 上游的非 failover HTTP 错误
// 转换为 OpenAI 错误信封 {"error":{"type":...,"message":...}} 写给 Responses/Chat 客户端，
// 避免泄漏 Anthropic 顶层 "type":"error" 字段；若 SSE 已提前提交（例如排队心跳），改写协议级 SSE 错误事件。
func writeNativeAnthropicOpenAIErrorResponse(c *gin.Context, statusCode int, respBody []byte, isResponses bool) error {
	errMsg := sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(respBody))
	if errMsg == "" {
		errMsg = "Upstream request failed"
	}
	errType := strings.TrimSpace(gjson.GetBytes(respBody, "error.type").String())
	if errType == "" {
		switch {
		case statusCode == http.StatusUnauthorized:
			errType = "authentication_error"
		case statusCode == http.StatusForbidden:
			errType = "permission_error"
		case statusCode == http.StatusTooManyRequests:
			errType = "rate_limit_error"
		case statusCode >= http.StatusInternalServerError:
			errType = "server_error"
		default:
			errType = "invalid_request_error"
		}
	}
	if c != nil {
		if c.Writer.Written() {
			if isResponses {
				writeNativeAnthropicResponsesSSEError(c, nil, errType, errMsg)
			} else {
				writeNativeAnthropicChatSSEError(c, errType, errMsg)
			}
		} else {
			errObj := gin.H{
				"type":    errType,
				"message": errMsg,
			}
			if errCode := strings.TrimSpace(gjson.GetBytes(respBody, "error.code").String()); errCode != "" {
				errObj["code"] = errCode
			}
			c.JSON(statusCode, gin.H{"error": errObj})
		}
	}
	return fmt.Errorf("upstream native Anthropic returned HTTP %d: %s", statusCode, errMsg)
}

func (s *OpenAIGatewayService) nativeAnthropicTargetURL(account *Account) (string, error) {
	baseURL := strings.TrimSpace(account.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolAnthropic))
	if baseURL == "" {
		return "", errors.New("anthropic base_url is not configured")
	}
	validatedURL := strings.TrimRight(baseURL, "/")
	if s != nil && s.cfg != nil {
		var err error
		validatedURL, err = s.validateUpstreamBaseURL(baseURL)
		if err != nil {
			return "", fmt.Errorf("invalid anthropic base_url: %w", err)
		}
	}
	return nativeAnthropicMessagesURL(account, validatedURL), nil
}

// nativeAnthropicMessagesURL 由已校验的 Anthropic 协议基址拼出 messages 端点，转发与
// 连接测试共用版本感知拼接，避免基址带 /v1 时出现 /v1/v1/messages。
func nativeAnthropicMessagesURL(_ *Account, validatedBaseURL string) string {
	return buildOpenAIEndpointURL(validatedBaseURL, "/v1/messages")
}

func (s *OpenAIGatewayService) sendNativeAnthropicUpstreamRequest(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	payload []byte,
	stream bool,
	isResponses bool,
) (*http.Response, error) {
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
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	applyOpenCodeUpstreamUserAgent(account, targetURL, req.Header)
	account.ApplyHeaderOverrides(req.Header)
	applyOpenCodeSessionHeader(c, account, targetURL, req.Header, payload)
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, max(account.Concurrency, 1))
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer func() { _ = resp.Body.Close() }()
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		upstreamMsg := sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(respBody))
		if account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode) && !isUserContentRejectionBody(respBody) && !isOpenAIDeterministicRequestError(resp.StatusCode, respBody) {
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			return nil, poolModeStatusFailover(resp, account)
		}
		if s.shouldFailoverOpenAIUpstreamResponse(ctx, resp.StatusCode, upstreamMsg, respBody) {
			canonicalModel := canonicalOpenAIAccountSchedulingModel(account, strings.TrimSpace(gjson.GetBytes(payload, "model").String()))
			s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, canonicalModel)
			return nil, &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBody, ResponseHeaders: resp.Header.Clone()}
		}
		return nil, writeNativeAnthropicOpenAIErrorResponse(c, resp.StatusCode, respBody, isResponses)
	}
	return resp, nil
}

// forwardResponsesViaNativeAnthropic converts an inbound OpenAI Responses
// request to Anthropic Messages and forwards it to the account's native
// Anthropic endpoint, converting the response back to Responses wire format.
func (s *OpenAIGatewayService) forwardResponsesViaNativeAnthropic(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	startTime := time.Now()
	SetActualOpenAIUpstreamEndpoint(c, "/v1/messages")

	var responsesReq apicompat.ResponsesRequest
	if err := json.Unmarshal(body, &responsesReq); err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return nil, fmt.Errorf("parse responses request: %w", err)
	}
	originalModel := strings.TrimSpace(responsesReq.Model)
	if originalModel == "" {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, errors.New("model is required")
	}
	ctx = upstreamErrorModelContext(ctx, []string{originalModel})
	if strings.TrimSpace(responsesReq.PreviousResponseID) != "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": gin.H{
				"type":    "invalid_request_error",
				"message": nativeAnthropicPreviousResponseIDMessage,
			},
		})
		return nil, errors.New(nativeAnthropicPreviousResponseIDMessage)
	}
	clientStream := responsesReq.Stream
	billingModel := resolveOpenAIForwardModel(account, originalModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	responsesReq.Model = upstreamModel

	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(&responsesReq)
	if err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, fmt.Errorf("convert responses to anthropic: %w", err)
	}
	normalizeGLM53AnthropicRequest(anthropicReq, upstreamModel)
	anthropicReq.Stream = clientStream
	payload, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}
	if ResolveThinkingProtocol(upstreamModel) == ThinkingProtocolPassbackRequired {
		if rewritten, applied := NormalizeChineseLLMThinking(payload, upstreamModel); applied {
			payload = rewritten
			logger.LegacyPrintf("service.openai_gateway", "Account %d: rewrote thinking.type for %s (Anthropic-SDK default 'enabled' -> vendor-specific)", account.ID, upstreamModel)
		}
	}

	resp, err := s.sendNativeAnthropicUpstreamRequest(ctx, c, account, payload, clientStream, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if !clientStream {
		respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
		if err != nil {
			return nil, fmt.Errorf("read native Anthropic response: %w", err)
		}
		var message apicompat.AnthropicResponse
		if err := json.Unmarshal(respBody, &message); err != nil {
			return nil, fmt.Errorf("parse native Anthropic response: %w", err)
		}
		responsesResp := apicompat.AnthropicToResponsesResponse(&message)
		if responsesResp != nil {
			responsesResp.Model = originalModel
		}
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
		}
		c.JSON(http.StatusOK, responsesResp)
		return &OpenAIForwardResult{
			RequestID:              resp.Header.Get("x-request-id"),
			ResponseID:             message.ID,
			Usage:                  anthropicUsageToOpenAIUsage(message.Usage),
			Model:                  originalModel,
			BillingModel:           billingModel,
			UpstreamModel:          upstreamModel,
			Stream:                 false,
			Duration:               time.Since(startTime),
			UpstreamBillingPayload: append([]byte(nil), respBody...),
		}, nil
	}

	return s.streamNativeAnthropicToResponses(ctx, c, resp, originalModel, billingModel, upstreamModel, startTime)
}

func (s *OpenAIGatewayService) streamNativeAnthropicToResponses(
	ctx context.Context,
	c *gin.Context,
	resp *http.Response,
	originalModel, billingModel, upstreamModel string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	state := apicompat.NewAnthropicEventToResponsesState()
	state.Model = originalModel
	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, nil))

	var (
		rawUsage          apicompat.AnthropicUsage
		responseID        string
		firstTokenMs      *int
		sseCommitted      = c != nil && c.Writer.Written()
		receivedDataEvent bool
		sawMessageStart   bool
		sawMessageStop    bool
		streamErr         error
		streamErrCode     string
		streamErrMsg      string
	)

	ensureSSEHeaders := func() {
		if sseCommitted {
			return
		}
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
		}
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		c.Writer.Header().Set("Connection", "keep-alive")
		sseCommitted = true
	}

	writeResponsesEvent := func(evt apicompat.ResponsesStreamEvent) error {
		ensureSSEHeaders()
		data, err := json.Marshal(evt)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", evt.Type, data)
		return err
	}

	var pendingDataLines []string
	defer func() {
		clear(pendingDataLines)
		pendingDataLines = nil
	}()
	flushFrame := func() (bool, error) {
		if len(pendingDataLines) == 0 {
			return false, nil
		}
		raw := strings.TrimSpace(strings.Join(pendingDataLines, "\n"))
		clear(pendingDataLines)
		pendingDataLines = pendingDataLines[:0]
		if raw == "" || raw == "[DONE]" {
			return false, nil
		}
		var event apicompat.AnthropicStreamEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			streamErr = fmt.Errorf("parse native Anthropic stream event: %w", err)
			streamErrCode = "stream_malformed_event"
			streamErrMsg = "Upstream stream sent malformed event"
			return true, nil
		}
		if event.Type == "ping" {
			return false, nil
		}
		if event.Type == "error" {
			errType := strings.TrimSpace(gjson.Get(raw, "error.type").String())
			if errType == "" {
				errType = "upstream_error"
			}
			errMsg := strings.TrimSpace(gjson.Get(raw, "error.message").String())
			if errMsg == "" {
				errMsg = "Upstream stream returned an error event"
			}
			streamErr = fmt.Errorf("upstream Anthropic stream error (%s): %s", errType, errMsg)
			streamErrCode = errType
			streamErrMsg = errMsg
			return true, nil
		}
		receivedDataEvent = true
		if event.Type == "message_start" {
			sawMessageStart = true
		}
		if event.Message != nil {
			responseID = event.Message.ID
			rawUsage = apicompat.ReconcileAnthropicUsage(rawUsage, event.Message.Usage)
		}
		if event.Usage != nil {
			rawUsage = apicompat.ReconcileAnthropicUsage(rawUsage, *event.Usage)
		}
		if event.Type == "message_stop" {
			if !sawMessageStart {
				streamErr = errors.New("upstream native Anthropic stream sent message_stop without message_start")
				streamErrCode = "stream_incomplete"
				streamErrMsg = "Upstream stream sent message_stop without message_start"
				return true, nil
			}
			sawMessageStop = true
		}
		events := apicompat.AnthropicEventToResponsesEvents(&event, state)
		for _, evt := range events {
			if firstTokenMs == nil {
				ms := int(time.Since(startTime).Milliseconds())
				firstTokenMs = &ms
			}
			if err := writeResponsesEvent(evt); err != nil {
				return true, fmt.Errorf("write Responses stream event: %w", err)
			}
		}
		if len(events) > 0 {
			c.Writer.Flush()
		}
		// 仅在完整闭合的 SSE 帧（空行分隔后）收到合法终态 message_stop 才退出循环，
		// 既避免未闭合/超限帧误判为成功，也避免读取后续拖尾脏数据触发双终态。
		return sawMessageStop, nil
	}

	for scanner.Scan() {
		if ctx != nil && ctx.Err() != nil {
			streamErr = ctx.Err()
			streamErrCode = "request_cancelled"
			streamErrMsg = "Request cancelled before stream completed"
			break
		}
		trimmed := strings.TrimSpace(scanner.Text())
		if trimmed == "" {
			stopLoop, writeErr := flushFrame()
			if writeErr != nil {
				return nil, writeErr
			}
			if stopLoop {
				break
			}
			continue
		}
		if data, ok := extractOpenAISSEDataLine(trimmed); ok {
			pendingDataLines = append(pendingDataLines, data)
		}
	}

	if streamErr == nil && !sawMessageStop {
		if err := scanner.Err(); err != nil {
			streamErr = fmt.Errorf("read native Anthropic stream: %w", err)
			if errors.Is(err, bufio.ErrTooLong) {
				streamErrCode = "response_too_large"
				streamErrMsg = "Upstream response exceeded the size limit"
			} else {
				streamErrCode = "stream_read_error"
				streamErrMsg = "Upstream stream read failed"
			}
		} else if ctx != nil && ctx.Err() != nil {
			streamErr = ctx.Err()
			streamErrCode = "request_cancelled"
			streamErrMsg = "Request cancelled before stream completed"
		} else if !receivedDataEvent {
			streamErr = errors.New("upstream native Anthropic stream ended without events")
			streamErrCode = "server_error"
			streamErrMsg = "Upstream stream ended without events"
		} else {
			streamErr = errors.New("upstream native Anthropic stream ended before message_stop")
			streamErrCode = "stream_incomplete"
			streamErrMsg = "Upstream stream ended unexpectedly before completion"
		}
	}

	if streamErr != nil {
		if sseCommitted {
			writeNativeAnthropicResponsesSSEError(c, state, streamErrCode, streamErrMsg)
		} else {
			writeResponsesError(c, http.StatusBadGateway, streamErrCode, streamErrMsg)
		}
		return nil, streamErr
	}

	for _, evt := range apicompat.FinalizeAnthropicResponsesStream(state) {
		if err := writeResponsesEvent(evt); err != nil {
			return nil, fmt.Errorf("write final Responses stream event: %w", err)
		}
	}
	c.Writer.Flush()
	return &OpenAIForwardResult{
		RequestID:             resp.Header.Get("x-request-id"),
		ResponseID:            responseID,
		Usage:                 anthropicUsageToOpenAIUsage(rawUsage),
		Model:                 originalModel,
		BillingModel:          billingModel,
		UpstreamModel:         upstreamModel,
		Stream:                true,
		ClientDisconnect:      ctx != nil && ctx.Err() != nil,
		UpstreamTerminalEvent: "message_stop",
		Duration:              time.Since(startTime),
		FirstTokenMs:          firstTokenMs,
	}, nil
}

// forwardChatCompletionsViaNativeAnthropic handles /v1/chat/completions traffic
// routed to a native Anthropic upstream. Both standard Chat Completions bodies
// and Cursor-style Responses-shaped bodies (`input` without `messages`) are
// accepted and preserved when converting to Anthropic Messages, while the
// downstream response is ALWAYS emitted in Chat Completions wire format.
func (s *OpenAIGatewayService) forwardChatCompletionsViaNativeAnthropic(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	startTime := time.Now()
	SetActualOpenAIUpstreamEndpoint(c, "/v1/messages")

	if strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) != "" {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", nativeAnthropicPreviousResponseIDMessage)
		return nil, errors.New(nativeAnthropicPreviousResponseIDMessage)
	}

	isResponsesShape := !gjson.GetBytes(body, "messages").Exists() && gjson.GetBytes(body, "input").Exists()

	var (
		originalModel string
		clientStream  bool
		responsesReq  *apicompat.ResponsesRequest
		err           error
	)
	if isResponsesShape {
		var parsed apicompat.ResponsesRequest
		if err := json.Unmarshal(body, &parsed); err != nil {
			writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
			return nil, fmt.Errorf("parse responses-shaped chat completions request: %w", err)
		}
		originalModel = strings.TrimSpace(parsed.Model)
		if originalModel == "" {
			writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
			return nil, errors.New("model is required")
		}
		if strings.TrimSpace(parsed.PreviousResponseID) != "" {
			writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", nativeAnthropicPreviousResponseIDMessage)
			return nil, errors.New(nativeAnthropicPreviousResponseIDMessage)
		}
		clientStream = parsed.Stream
		responsesReq = &parsed
	} else {
		var chatReq apicompat.ChatCompletionsRequest
		if err := json.Unmarshal(body, &chatReq); err != nil {
			writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
			return nil, fmt.Errorf("parse chat completions request: %w", err)
		}
		originalModel = strings.TrimSpace(chatReq.Model)
		if originalModel == "" {
			writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
			return nil, errors.New("model is required")
		}
		clientStream = chatReq.Stream
		responsesReq, err = chatCompletionsToResponses(s.cfg, &chatReq)
		if err != nil {
			writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "Failed to convert request")
			return nil, fmt.Errorf("convert chat completions to responses: %w", err)
		}
	}

	ctx = upstreamErrorModelContext(ctx, []string{originalModel})
	billingModel := resolveOpenAIForwardModel(account, originalModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	responsesReq.Model = upstreamModel

	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(responsesReq)
	if err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, fmt.Errorf("convert responses to anthropic: %w", err)
	}
	normalizeGLM53AnthropicRequest(anthropicReq, upstreamModel)
	anthropicReq.Stream = clientStream
	payload, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}
	if ResolveThinkingProtocol(upstreamModel) == ThinkingProtocolPassbackRequired {
		if rewritten, applied := NormalizeChineseLLMThinking(payload, upstreamModel); applied {
			payload = rewritten
			logger.LegacyPrintf("service.openai_gateway", "Account %d: rewrote thinking.type for %s (Anthropic-SDK default 'enabled' -> vendor-specific)", account.ID, upstreamModel)
		}
	}

	resp, err := s.sendNativeAnthropicUpstreamRequest(ctx, c, account, payload, clientStream, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if !clientStream {
		respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
		if err != nil {
			return nil, fmt.Errorf("read native Anthropic response: %w", err)
		}
		var message apicompat.AnthropicResponse
		if err := json.Unmarshal(respBody, &message); err != nil {
			return nil, fmt.Errorf("parse native Anthropic response: %w", err)
		}
		responsesResp := apicompat.AnthropicToResponsesResponse(&message)
		chatResp := apicompat.ResponsesToChatCompletions(responsesResp, originalModel)
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
		}
		c.JSON(http.StatusOK, chatResp)
		return &OpenAIForwardResult{
			RequestID:              resp.Header.Get("x-request-id"),
			ResponseID:             message.ID,
			Usage:                  anthropicUsageToOpenAIUsage(message.Usage),
			Model:                  originalModel,
			BillingModel:           billingModel,
			UpstreamModel:          upstreamModel,
			Stream:                 false,
			Duration:               time.Since(startTime),
			UpstreamBillingPayload: append([]byte(nil), respBody...),
		}, nil
	}

	return s.streamNativeAnthropicToChat(ctx, c, resp, originalModel, billingModel, upstreamModel, startTime)
}

func (s *OpenAIGatewayService) streamNativeAnthropicToChat(
	ctx context.Context,
	c *gin.Context,
	resp *http.Response,
	originalModel, billingModel, upstreamModel string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	anthState := apicompat.NewAnthropicEventToResponsesState()
	anthState.Model = originalModel
	ccState := apicompat.NewResponsesEventToChatState()
	ccState.Model = originalModel
	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, nil))

	var (
		rawUsage          apicompat.AnthropicUsage
		responseID        string
		firstTokenMs      *int
		sseCommitted      = c != nil && c.Writer.Written()
		receivedDataEvent bool
		sawMessageStart   bool
		sawMessageStop    bool
		streamErr         error
		streamErrType     string
		streamErrMsg      string
	)

	ensureSSEHeaders := func() {
		if sseCommitted {
			return
		}
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
		}
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		c.Writer.Header().Set("Connection", "keep-alive")
		sseCommitted = true
	}

	writeChunk := func(chunk apicompat.ChatCompletionsChunk) error {
		ensureSSEHeaders()
		sse, err := apicompat.ChatChunkToSSE(chunk)
		if err != nil {
			return err
		}
		_, err = fmt.Fprint(c.Writer, sse)
		return err
	}

	var pendingDataLines []string
	defer func() {
		clear(pendingDataLines)
		pendingDataLines = nil
	}()
	flushFrame := func() (bool, error) {
		if len(pendingDataLines) == 0 {
			return false, nil
		}
		raw := strings.TrimSpace(strings.Join(pendingDataLines, "\n"))
		clear(pendingDataLines)
		pendingDataLines = pendingDataLines[:0]
		if raw == "" || raw == "[DONE]" {
			return false, nil
		}
		var event apicompat.AnthropicStreamEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			streamErr = fmt.Errorf("parse native Anthropic stream event: %w", err)
			streamErrType = "stream_malformed_event"
			streamErrMsg = "Upstream stream sent malformed event"
			return true, nil
		}
		if event.Type == "ping" {
			return false, nil
		}
		if event.Type == "error" {
			errType := strings.TrimSpace(gjson.Get(raw, "error.type").String())
			if errType == "" {
				errType = "upstream_error"
			}
			errMsg := strings.TrimSpace(gjson.Get(raw, "error.message").String())
			if errMsg == "" {
				errMsg = "Upstream stream returned an error event"
			}
			streamErr = fmt.Errorf("upstream Anthropic stream error (%s): %s", errType, errMsg)
			streamErrType = errType
			streamErrMsg = errMsg
			return true, nil
		}
		receivedDataEvent = true
		if event.Type == "message_start" {
			sawMessageStart = true
		}
		if event.Message != nil {
			responseID = event.Message.ID
			rawUsage = apicompat.ReconcileAnthropicUsage(rawUsage, event.Message.Usage)
		}
		if event.Usage != nil {
			rawUsage = apicompat.ReconcileAnthropicUsage(rawUsage, *event.Usage)
		}
		if event.Type == "message_stop" {
			if !sawMessageStart {
				streamErr = errors.New("upstream native Anthropic stream sent message_stop without message_start")
				streamErrType = "stream_incomplete"
				streamErrMsg = "Upstream stream sent message_stop without message_start"
				return true, nil
			}
			sawMessageStop = true
		}
		wrote := false
		for _, resEvt := range apicompat.AnthropicEventToResponsesEvents(&event, anthState) {
			for _, chunk := range apicompat.ResponsesEventToChatChunks(&resEvt, ccState) {
				if firstTokenMs == nil {
					ms := int(time.Since(startTime).Milliseconds())
					firstTokenMs = &ms
				}
				if err := writeChunk(chunk); err != nil {
					return true, fmt.Errorf("write Chat Completions stream chunk: %w", err)
				}
				wrote = true
			}
		}
		if wrote {
			c.Writer.Flush()
		}
		// 仅在完整闭合的 SSE 帧（空行分隔后）收到合法终态 message_stop 才退出循环，
		// 既避免未闭合/超限帧误判为成功，也避免读取后续拖尾脏数据触发双终态。
		return sawMessageStop, nil
	}

	for scanner.Scan() {
		if ctx != nil && ctx.Err() != nil {
			streamErr = ctx.Err()
			streamErrType = "request_cancelled"
			streamErrMsg = "Request cancelled before stream completed"
			break
		}
		trimmed := strings.TrimSpace(scanner.Text())
		if trimmed == "" {
			stopLoop, writeErr := flushFrame()
			if writeErr != nil {
				return nil, writeErr
			}
			if stopLoop {
				break
			}
			continue
		}
		if data, ok := extractOpenAISSEDataLine(trimmed); ok {
			pendingDataLines = append(pendingDataLines, data)
		}
	}

	if streamErr == nil && !sawMessageStop {
		if err := scanner.Err(); err != nil {
			streamErr = fmt.Errorf("read native Anthropic stream: %w", err)
			if errors.Is(err, bufio.ErrTooLong) {
				streamErrType = "response_too_large"
				streamErrMsg = "Upstream response exceeded the size limit"
			} else {
				streamErrType = "stream_read_error"
				streamErrMsg = "Upstream stream read failed"
			}
		} else if ctx != nil && ctx.Err() != nil {
			streamErr = ctx.Err()
			streamErrType = "request_cancelled"
			streamErrMsg = "Request cancelled before stream completed"
		} else if !receivedDataEvent {
			streamErr = errors.New("upstream native Anthropic stream ended without events")
			streamErrType = "server_error"
			streamErrMsg = "Upstream stream ended without events"
		} else {
			streamErr = errors.New("upstream native Anthropic stream ended before message_stop")
			streamErrType = "stream_incomplete"
			streamErrMsg = "Upstream stream ended unexpectedly before completion"
		}
	}

	if streamErr != nil {
		if sseCommitted {
			writeNativeAnthropicChatSSEError(c, streamErrType, streamErrMsg)
		} else {
			writeChatCompletionsError(c, http.StatusBadGateway, streamErrType, streamErrMsg)
		}
		return nil, streamErr
	}

	for _, resEvt := range apicompat.FinalizeAnthropicResponsesStream(anthState) {
		for _, chunk := range apicompat.ResponsesEventToChatChunks(&resEvt, ccState) {
			if err := writeChunk(chunk); err != nil {
				return nil, fmt.Errorf("write final Chat Completions stream chunk: %w", err)
			}
		}
	}
	for _, chunk := range apicompat.FinalizeResponsesChatStream(ccState) {
		if err := writeChunk(chunk); err != nil {
			return nil, fmt.Errorf("write final Chat Completions stream chunk: %w", err)
		}
	}
	ensureSSEHeaders()
	var doneWriteErr error
	if _, err := fmt.Fprint(c.Writer, "data: [DONE]\n\n"); err != nil {
		doneWriteErr = err
	} else {
		c.Writer.Flush()
	}
	var reqCtxErr error
	if c != nil && c.Request != nil {
		reqCtxErr = c.Request.Context().Err()
	}
	return &OpenAIForwardResult{
		RequestID:             resp.Header.Get("x-request-id"),
		ResponseID:            responseID,
		Usage:                 anthropicUsageToOpenAIUsage(rawUsage),
		Model:                 originalModel,
		BillingModel:          billingModel,
		UpstreamModel:         upstreamModel,
		Stream:                true,
		ClientDisconnect:      doneWriteErr != nil || (ctx != nil && ctx.Err() != nil) || reqCtxErr != nil,
		UpstreamTerminalEvent: "message_stop",
		Duration:              time.Since(startTime),
		FirstTokenMs:          firstTokenMs,
	}, nil
}
